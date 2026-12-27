package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"gopkg.in/yaml.v3"

	"github.com/YashSejani/realtime-dispatch/api"
	"github.com/YashSejani/realtime-dispatch/internal/admin"
	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/dispatch"
	"github.com/YashSejani/realtime-dispatch/internal/eval"
	"github.com/YashSejani/realtime-dispatch/internal/orders"
	"github.com/YashSejani/realtime-dispatch/internal/payments"
	"github.com/YashSejani/realtime-dispatch/internal/restaurants"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/support"
	"github.com/YashSejani/realtime-dispatch/internal/surge"
	"github.com/YashSejani/realtime-dispatch/internal/tracking"
)

func testDeps() Deps {
	return Deps{Tokens: auth.NewTokens("test-secret-that-is-32-chars-long"), Auth: &auth.Service{}, Eval: &eval.Handler{},
		Orders: &orders.Service{}, Restaurants: &restaurants.Handler{}, Riders: &riders.Service{}, Dispatch: &dispatch.Service{}, Webhook: &payments.Webhook{}, Admin: &admin.Handler{}, Support: &support.Service{}, Surge: &surge.Service{}, Tracking: &tracking.Handler{}}
}

func do(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

// Every route must be documented, and every documented path must exist.
func TestOpenAPIMatchesRoutes(t *testing.T) {
	var doc struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(api.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for path, methods := range doc.Paths {
		for method := range methods {
			documented[strings.ToUpper(method)+" "+path] = true
		}
	}
	skip := regexp.MustCompile(`^GET (/|/docs|/demo|/openapi\.yaml)$`)
	err := chi.Walk(NewRouter(testDeps()), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		key := method + " " + route
		if !documented[key] && !skip.MatchString(key) {
			t.Errorf("%s is missing from openapi.yaml", key)
		}
		delete(documented, key)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key := range documented {
		t.Errorf("%s is documented but not routed", key)
	}
}

// Every API route must refuse a request without a token, unless it's on this list. A new
// route that forgets its role check fails here.
func TestNoRouteIsOpenByAccident(t *testing.T) {
	open := map[string]bool{"POST /api/auth/register": true, "POST /api/auth/login": true,
		"POST /api/payments/webhook": true, "POST /api/eval/actors": true}
	router := NewRouter(testDeps())
	checked := 0
	_ = chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, "/api/") || open[method+" "+route] {
			return nil
		}
		checked++
		path := regexp.MustCompile(`\{\w+\}`).ReplaceAllString(route, "00000000-0000-4000-8000-000000000000")
		if rec := do(router, method, path); rec.Code != 401 {
			t.Errorf("%s %s answered %d without a token", method, route, rec.Code)
		}
		return nil
	})
	if checked < 15 {
		t.Errorf("only %d routes checked", checked)
	}
}

func TestEvalHookIsOffByDefault(t *testing.T) {
	deps := testDeps()
	deps.Eval = nil
	rec := do(NewRouter(deps), "POST", "/api/eval/actors")
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "NOT_FOUND") {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}

func TestReadyzReportsTheBrokenDependency(t *testing.T) {
	deps := testDeps()
	deps.Checks = map[string]func(context.Context) error{
		"postgres": func(context.Context) error { return nil },
		"redis":    func(context.Context) error { return errors.New("down") },
	}
	rec := do(NewRouter(deps), "GET", "/readyz")
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"redis":"unavailable"`) {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if rec := do(NewRouter(deps), "GET", "/healthz"); rec.Code != 200 {
		t.Fatalf("healthz must not depend on Redis or Postgres, got %d", rec.Code)
	}
}

func TestWrongMethodUsesErrorFormat(t *testing.T) {
	rec := do(NewRouter(testDeps()), "DELETE", "/api/me")
	if rec.Code != 405 || !strings.Contains(rec.Body.String(), "METHOD_NOT_ALLOWED") {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}
