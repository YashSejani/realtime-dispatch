package auth

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
)

type ctxKey struct{}

// Authenticate attaches the caller to the request if the bearer token is valid.
// It never rejects: public routes must work even with an old token attached, so
// RequireRole decides.
func (t *Tokens) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if strings.EqualFold(scheme, "Bearer") {
			if p, err := t.Verify(strings.TrimSpace(token)); err == nil {
				r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, p))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// TokenInQuery also accepts ?token=, for browsers: EventSource can't send headers. Use
// it only where needed, because addresses end up in logs and in the history.
func (t *Tokens) TokenInQuery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := From(r.Context()); !ok {
			if p, err := t.Verify(r.URL.Query().Get("token")); err == nil {
				r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, p))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func From(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}

// RequireRole answers 401 without a valid token and 403 for the wrong role.
// With no roles listed, any signed-in user is allowed.
func RequireRole(roles ...Role) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := From(r.Context())
			switch {
			case !ok:
				apierr.Write(w, r, apierr.ErrUnauthenticated)
			case len(roles) > 0 && !slices.Contains(roles, p.Role):
				apierr.Write(w, r, apierr.ErrForbidden)
			default:
				next.ServeHTTP(w, r)
			}
		})
	}
}
