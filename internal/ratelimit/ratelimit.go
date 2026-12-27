// Package ratelimit stops one client from using up the server for everyone else.
package ratelimit

import (
	"context"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
)

// Limit is a token bucket: it holds up to Burst tokens and refills with PerSecond.
// Each request takes one. So short bursts are fine, but not a constant flood.
type Limit struct {
	Name      string
	PerSecond float64
	Burst     int
}

// The limits are far above normal use, so a load test with many users never hits
// them. A rider sends one ping every 5 seconds.
var (
	Pings  = Limit{"pings", 5, 20}
	Writes = Limit{"writes", 50, 300}
	Reads  = Limit{"reads", 100, 500}
	Logins = Limit{"logins", 0.5, 30} // 30 a minute: password guessing must stay slow
)

// limitFor picks the limit of a request. ok is false for calls without one: webhooks
// come from the payment provider and are signed, and the eval hook is for load tests.
func limitFor(r *http.Request) (l Limit, ok bool) {
	path := r.URL.Path
	switch {
	case path == "/api/payments/webhook" || path == "/api/eval/actors":
		return l, false
	case strings.HasPrefix(path, "/api/auth/"):
		return Logins, true
	case strings.HasPrefix(path, "/api/riders/") && strings.HasSuffix(path, "/location"):
		return Pings, true
	case r.Method == http.MethodGet:
		return Reads, true
	default:
		return Writes, true
	}
}

// take runs as one step inside Redis, so parallel requests, even on different servers,
// can't use the same token twice. It uses the clock of Redis, the only one that all
// servers share. It returns 0 if allowed, or else the seconds until the next token.
var take = redis.NewScript(`
local rate, burst = tonumber(ARGV[1]), tonumber(ARGV[2])
local t = redis.call('TIME')
local now = tonumber(t[1]) + tonumber(t[2]) / 1000000
local saved = redis.call('HMGET', KEYS[1], 'tokens', 'at')
local tokens, at = tonumber(saved[1]) or burst, tonumber(saved[2]) or now
tokens = math.min(burst, tokens + math.max(0, now - at) * rate)
local wait = 0
if tokens >= 1 then tokens = tokens - 1 else wait = (1 - tokens) / rate end
redis.call('HSET', KEYS[1], 'tokens', tostring(tokens), 'at', tostring(now))
redis.call('EXPIRE', KEYS[1], math.ceil(burst / rate) + 1)
return tostring(wait)`)

type Limiter struct{ rdb *redis.Client }

func New(rdb *redis.Client) *Limiter { return &Limiter{rdb: rdb} }

// Middleware answers 429 with Retry-After when a client is over its limit. It must come
// after authentication. A nil Limiter lets everything through.
func (l *Limiter) Middleware(next http.Handler) http.Handler {
	if l == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit, limited := limitFor(r)
		if !limited {
			next.ServeHTTP(w, r)
			return
		}
		wait, err := l.Take(r.Context(), limit, clientOf(r, limit))
		if err != nil {
			// Without Redis we can't count. Serving everyone is better than no one.
			slog.WarnContext(r.Context(), "rate limiter not available", "err", err)
		} else if wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			apierr.Write(w, r, apierr.ErrRateLimited)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Take uses one token. It returns 0 if there was one, or how long until the next.
func (l *Limiter) Take(ctx context.Context, limit Limit, client string) (time.Duration, error) {
	text, err := take.Run(ctx, l.rdb, []string{"rl:" + limit.Name + ":" + client}, limit.PerSecond, limit.Burst).Text()
	if err != nil {
		return 0, err
	}
	seconds, err := strconv.ParseFloat(text, 64)
	return time.Duration(seconds * float64(time.Second)), err
}

// clientOf is the signed-in user, or the address for everyone else. Logins always count
// by address: whoever guesses passwords isn't signed in.
func clientOf(r *http.Request, limit Limit) string {
	if p, ok := auth.From(r.Context()); ok && limit != Logins {
		return p.ID.String()
	}
	return address(r)
}

// address finds the caller behind Render's proxies. Cloudflare, the outermost one, sets
// CF-Connecting-IP itself, so a client can't fake it there.
func address(r *http.Request) string {
	if ip := r.Header.Get("CF-Connecting-IP"); ip != "" {
		return ip
	}
	if first, _, _ := strings.Cut(r.Header.Get("X-Forwarded-For"), ","); first != "" {
		return strings.TrimSpace(first)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
