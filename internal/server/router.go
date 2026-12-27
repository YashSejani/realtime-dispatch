// Package server wires the modules into one HTTP router.
package server

import (
	"context"
	_ "embed"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/YashSejani/realtime-dispatch/api"
	"github.com/YashSejani/realtime-dispatch/internal/admin"
	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/dispatch"
	"github.com/YashSejani/realtime-dispatch/internal/eval"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/reqid"
	"github.com/YashSejani/realtime-dispatch/internal/orders"
	"github.com/YashSejani/realtime-dispatch/internal/payments"
	"github.com/YashSejani/realtime-dispatch/internal/ratelimit"
	"github.com/YashSejani/realtime-dispatch/internal/restaurants"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/support"
	"github.com/YashSejani/realtime-dispatch/internal/surge"
	"github.com/YashSejani/realtime-dispatch/internal/tracking"
)

//go:embed docs.html
var docsHTML []byte

//go:embed demo.html
var demoHTML []byte

type Deps struct {
	Tokens      *auth.Tokens
	Auth        *auth.Service
	Orders      *orders.Service
	Restaurants *restaurants.Handler
	Riders      *riders.Service
	Dispatch    *dispatch.Service
	Tracking    *tracking.Handler
	Webhook     *payments.Webhook
	Admin       *admin.Handler
	Support     *support.Service
	Surge       *surge.Service
	Limiter     *ratelimit.Limiter // nil when RATE_LIMIT_ENABLED is off
	Eval        *eval.Handler      // nil when EVAL_ENABLED is off
	// Checks are run by /readyz: name → ping.
	Checks map[string]func(context.Context) error
}

func NewRouter(d Deps) *chi.Mux {
	r := chi.NewRouter()
	// Logger is outside Recoverer so a recovered panic is logged with its 500 status.
	r.Use(reqid.Middleware, httpx.Logger, httpx.Recoverer, httpx.CORS, httpx.BodyLimit, d.Tokens.Authenticate)
	r.NotFound(func(w http.ResponseWriter, r *http.Request) { apierr.Write(w, r, apierr.ErrNotFound) })
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) { apierr.Write(w, r, apierr.ErrMethodNotAllowed) })

	// Not a redirect: uptime monitors count that as a failure.
	r.Get("/", serve("text/html; charset=utf-8", docsHTML))
	r.Get("/docs", serve("text/html; charset=utf-8", docsHTML))
	r.Get("/demo", demo)
	r.Get("/openapi.yaml", serve("application/yaml", api.OpenAPI))
	r.Get("/healthz", httpx.Handle(healthz))
	r.Get("/readyz", httpx.Handle(readyz(d.Checks)))

	r.Route("/api", func(r chi.Router) {
		r.Use(d.Limiter.Middleware)
		r.Post("/auth/register", httpx.Handle(d.Auth.Register))
		r.Post("/auth/login", httpx.Handle(d.Auth.Login))
		r.With(auth.RequireRole()).Get("/me", httpx.Handle(d.Auth.Me))

		// Which role may set which status is decided by the state machine, not here.
		r.With(auth.RequireRole(auth.Customer)).Post("/orders", httpx.Handle(d.Orders.Create))
		r.With(auth.RequireRole()).Get("/orders", httpx.Handle(d.Orders.List))
		r.With(auth.RequireRole()).Get("/orders/{id}", httpx.Handle(d.Orders.Get))
		r.With(auth.RequireRole()).Post("/orders/{id}/status", httpx.Handle(d.Orders.SetStatus))
		r.With(d.Tokens.TokenInQuery, auth.RequireRole(auth.Customer, auth.Admin)).
			Get("/orders/{id}/track", httpx.Handle(d.Tracking.Track))
		r.With(auth.RequireRole()).Get("/restaurants", httpx.Handle(d.Restaurants.List))

		r.With(auth.RequireRole(auth.Rider)).Post("/riders/{id}/location", httpx.Handle(d.Riders.UpdateLocation))
		r.With(auth.RequireRole(auth.Rider, auth.Admin)).Get("/riders/{id}/offers", httpx.Handle(d.Dispatch.ListOffers))
		r.With(auth.RequireRole(auth.Rider)).Post("/riders/{id}/offers/{offerId}/accept", httpx.Handle(d.Dispatch.Accept))
		r.With(auth.RequireRole(auth.Rider)).Post("/riders/{id}/offers/{offerId}/reject", httpx.Handle(d.Dispatch.Reject))

		r.With(auth.RequireRole(auth.Admin)).Get("/admin/invariants", httpx.Handle(d.Admin.Invariants))
		r.With(auth.RequireRole(auth.Admin)).Get("/admin/delays", httpx.Handle(d.Orders.Delays))
		r.With(auth.RequireRole(auth.Admin)).Get("/admin/surge", httpx.Handle(d.Surge.List))
		r.With(auth.RequireRole(auth.Admin)).Post("/admin/restaurants", httpx.Handle(d.Admin.CreateRestaurant))
		r.With(auth.RequireRole(auth.Admin)).Post("/admin/riders", httpx.Handle(d.Admin.CreateRider))
		r.With(auth.RequireRole(auth.Admin)).Post("/admin/orders/{id}/reassign", httpx.Handle(d.Dispatch.Reassign))
		r.With(auth.RequireRole(auth.Customer, auth.Admin)).Post("/support/ask", httpx.Handle(d.Support.Ask))

		// No token: the signature proves who is calling.
		r.Post("/payments/webhook", httpx.Handle(d.Webhook.Handle))

		if d.Eval != nil {
			r.Post("/eval/actors", httpx.Handle(d.Eval.CreateActors))
		}
	})
	return r
}

// demo limits what the page may load, so that even a mistake in it can't run foreign code.
func demo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; script-src 'unsafe-inline' https://unpkg.com; "+
		"style-src 'unsafe-inline' https://unpkg.com; img-src data: https://tile.openstreetmap.org https://unpkg.com; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	serve("text/html; charset=utf-8", demoHTML)(w, r)
}

func serve(contentType string, body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(body)
	}
}

// healthz only says the process is up. The keep-alive cron calls it all day, so
// it must not touch Postgres, or the free Neon compute would never sleep.
func healthz(w http.ResponseWriter, _ *http.Request) error {
	return httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func readyz(checks map[string]func(context.Context) error) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		result, failed := map[string]any{}, false
		for name, ping := range checks {
			result[name] = "ok"
			if ping(ctx) != nil {
				result[name], failed = "unavailable", true
			}
		}
		if failed {
			return apierr.ErrNotReady.WithDetails(result)
		}
		return httpx.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "checks": result})
	}
}
