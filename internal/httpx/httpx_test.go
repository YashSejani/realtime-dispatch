package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/reqid"
)

type sample struct {
	Name string `json:"name" validate:"required,max=5"`
	Near *struct {
		Lat *float64 `json:"lat" validate:"required,gte=-90,lte=90"`
	} `json:"near" validate:"required"`
}

func decode(body string) (sample, error) {
	req := httptest.NewRequest("POST", "/", strings.NewReader(body))
	req.Body = http.MaxBytesReader(httptest.NewRecorder(), req.Body, 200)
	return Decode[sample](req)
}

func TestDecodeErrors(t *testing.T) {
	cases := []struct {
		name, body, code string
		details          map[string]any
	}{
		{"broken json", `{"name":`, "MALFORMED_JSON", nil},
		{"empty body", ``, "MALFORMED_JSON", nil},
		{"two objects", `{"name":"a","near":{"lat":1}} {}`, "MALFORMED_JSON", nil},
		{"not an object", `[1]`, "MALFORMED_JSON", nil},
		{"wrong type", `{"name":"a","near":{"lat":"x"}}`, "VALIDATION_FAILED", map[string]any{"near.lat": "must be a number"}},
		{"missing fields", `{}`, "VALIDATION_FAILED", map[string]any{"name": "is required", "near": "is required"}},
		{"out of range", `{"name":"toolong","near":{"lat":91}}`, "VALIDATION_FAILED",
			map[string]any{"name": "must be at most 5 characters", "near.lat": "must be at most 90"}},
		{"too large", `{"name":"` + strings.Repeat("a", 300) + `"}`, "BODY_TOO_LARGE", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := decode(c.body)
			var e *apierr.Error
			if !errors.As(err, &e) || e.Code != c.code {
				t.Fatalf("got %v, want %s", err, c.code)
			}
			if !reflect.DeepEqual(e.Details, c.details) {
				t.Fatalf("details %v, want %v", e.Details, c.details)
			}
		})
	}
}

func TestDecodeAcceptsZeroAndUnknownFields(t *testing.T) {
	v, err := decode(`{"name":"a","near":{"lat":0},"extra":true}`)
	if err != nil || *v.Near.Lat != 0 {
		t.Fatalf("got %+v, %v", v, err)
	}
}

// errorBody runs a handler behind the real middleware and returns the parsed error.
func errorBody(t *testing.T, h http.Handler) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	reqid.Middleware(Logger(Recoverer(h))).ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	var body map[string]map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	return rec, body["error"]
}

func TestErrorFormat(t *testing.T) {
	fails := func(err error) http.Handler {
		return Handle(func(http.ResponseWriter, *http.Request) error { return err })
	}
	cases := []struct {
		name    string
		handler http.Handler
		status  int
		code    string
	}{
		{"api error", fails(apierr.ErrNotFound), 404, "NOT_FOUND"},
		{"wrapped api error", fails(fmt.Errorf("load: %w", apierr.ErrForbidden)), 403, "FORBIDDEN"},
		{"unexpected error", fails(errors.New("password=hunter2")), 500, "INTERNAL"},
		{"panic", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("hunter2") }), 500, "INTERNAL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec, e := errorBody(t, c.handler)
			if rec.Code != c.status || e["code"] != c.code {
				t.Fatalf("got %d %v", rec.Code, e)
			}
			if e["request_id"] == "" || e["request_id"] != rec.Header().Get(reqid.Header) {
				t.Errorf("request_id %v does not match the header", e["request_id"])
			}
			if _, isObject := e["details"].(map[string]any); !isObject {
				t.Errorf("details must be an object, got %v", e["details"])
			}
			if strings.Contains(rec.Body.String(), "hunter2") {
				t.Error("internal cause leaked to the client")
			}
		})
	}
}

func TestWithDetailsDoesNotChangeTheSharedError(t *testing.T) {
	_ = apierr.ErrNotFound.WithDetails(map[string]any{"a": 1})
	if apierr.ErrNotFound.Details != nil {
		t.Fatal("shared error was modified")
	}
}

func TestLogQueryHidesToken(t *testing.T) {
	q := redactQuery(url.Values{"token": {"secret-jwt"}, "a": {"1"}})
	if strings.Contains(q, "secret-jwt") || !strings.Contains(q, "a=1") {
		t.Fatalf("got %q", q)
	}
}
