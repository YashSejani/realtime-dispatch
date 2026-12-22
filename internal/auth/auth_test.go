package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const secret = "test-secret-that-is-32-chars-long"

func sign(t *testing.T, method jwt.SigningMethod, key any, c claims) string {
	t.Helper()
	s, err := jwt.NewWithClaims(method, c).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestIssueThenVerify(t *testing.T) {
	tokens, id := NewTokens(secret), uuid.New()
	token, err := tokens.Issue(id, Rider)
	if err != nil {
		t.Fatal(err)
	}
	p, err := tokens.Verify(token)
	if err != nil || p.ID != id || p.Role != Rider {
		t.Fatalf("got %+v, %v", p, err)
	}
}

func TestVerifyRejects(t *testing.T) {
	good := func() claims {
		return claims{Role: Admin, RegisteredClaims: jwt.RegisteredClaims{
			Subject: uuid.NewString(), ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		}}
	}
	expired, noExpiry, badRole, badSubject := good(), good(), good(), good()
	expired.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Minute))
	noExpiry.ExpiresAt = nil
	badRole.Role = "superuser"
	badSubject.Subject = "42"
	hs, key := jwt.SigningMethodHS256, []byte(secret)

	cases := map[string]string{
		"garbage":           "not.a.token",
		"wrong secret":      sign(t, hs, []byte("another-secret-that-is-32-chars!!"), good()),
		"alg none":          sign(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, good()),
		"another algorithm": sign(t, jwt.SigningMethodHS512, key, good()),
		"expired":           sign(t, hs, key, expired),
		"no expiry":         sign(t, hs, key, noExpiry),
		"unknown role":      sign(t, hs, key, badRole),
		"subject not uuid":  sign(t, hs, key, badSubject),
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			if p, err := NewTokens(secret).Verify(token); err == nil {
				t.Fatalf("accepted as %+v", p)
			}
		})
	}
}

func TestRequireRole(t *testing.T) {
	tokens := NewTokens(secret)
	rider, err := tokens.Issue(uuid.New(), Rider)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, header string
		roles        []Role
		want         int
	}{
		{"no token", "", []Role{Rider}, 401},
		{"invalid token", "Bearer nope", []Role{Rider}, 401},
		{"wrong scheme", "Basic " + rider, []Role{Rider}, 401},
		{"wrong role", "Bearer " + rider, []Role{Admin, Customer}, 403},
		{"right role", "Bearer " + rider, []Role{Admin, Rider}, 200},
		{"scheme is case-insensitive", "bearer " + rider, []Role{Rider}, 200},
		{"any role", "Bearer " + rider, nil, 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("Authorization", c.header)
			rec := httptest.NewRecorder()
			tokens.Authenticate(RequireRole(c.roles...)(ok)).ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("status %d, want %d", rec.Code, c.want)
			}
		})
	}
}
