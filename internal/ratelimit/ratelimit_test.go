package ratelimit

import (
	"net/http/httptest"
	"testing"
)

func TestLimitFor(t *testing.T) {
	for _, c := range []struct{ method, path, want string }{
		{"POST", "/api/riders/1/location", "pings"},
		{"GET", "/api/riders/1/offers", "reads"},
		{"POST", "/api/riders/1/offers/2/accept", "writes"},
		{"POST", "/api/orders", "writes"},
		{"GET", "/api/orders", "reads"},
		{"POST", "/api/auth/login", "logins"},
		{"POST", "/api/payments/webhook", ""},
		{"POST", "/api/eval/actors", ""},
	} {
		if l, _ := limitFor(httptest.NewRequest(c.method, c.path, nil)); l.Name != c.want {
			t.Errorf("%s %s: %q, want %q", c.method, c.path, l.Name, c.want)
		}
	}
}

func TestAddress(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	if got := address(r); got != "10.0.0.1" {
		t.Error(got)
	}
	r.Header.Set("X-Forwarded-For", "1.2.3.4, 10.0.0.9")
	if got := address(r); got != "1.2.3.4" {
		t.Error(got)
	}
	r.Header.Set("CF-Connecting-IP", "5.6.7.8")
	if got := address(r); got != "5.6.7.8" {
		t.Error(got)
	}
}
