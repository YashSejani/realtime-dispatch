//go:build integration

// Package integration runs the real server against real Postgres and Redis in
// Docker. Races can't be proven with mocks: the database's locks and indexes are
// what is being tested.
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/YashSejani/realtime-dispatch/internal/config"
	"github.com/YashSejani/realtime-dispatch/internal/payments"
	"github.com/YashSejani/realtime-dispatch/internal/server"
	"github.com/YashSejani/realtime-dispatch/internal/store"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

const webhookSecret = "whsec_integration"

var jwtSecret = strings.Repeat("test", 8)

var (
	baseURL string
	pool    *pgxpool.Pool // for checking what was really stored
	rdb     *goredis.Client
	st      *store.Store // for running modules directly, with their own clock
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	code, err := run(m)
	if err != nil {
		// Not log.Fatal: with the logger above, its message would be dropped.
		fmt.Fprintln(os.Stderr, "test setup failed:", err)
		code = 1
	}
	os.Exit(code)
}

func run(m *testing.M) (int, error) {
	ctx := context.Background()
	var (
		wg           sync.WaitGroup
		pg           *postgres.PostgresContainer
		rd           *redis.RedisContainer
		pgErr, rdErr error
	)
	wg.Go(func() {
		pg, pgErr = postgres.Run(ctx, "postgres:16-alpine", postgres.WithDatabase("dispatch"), postgres.BasicWaitStrategies())
	})
	wg.Go(func() { rd, rdErr = redis.Run(ctx, "redis:7-alpine") })
	wg.Wait()
	defer func() {
		_ = testcontainers.TerminateContainer(pg)
		_ = testcontainers.TerminateContainer(rd)
	}()
	if pgErr != nil {
		return 0, pgErr
	}
	if rdErr != nil {
		return 0, rdErr
	}

	dbURL, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return 0, err
	}
	redisURL, err := rd.ConnectionString(ctx)
	if err != nil {
		return 0, err
	}
	handler, cleanup, err := server.Build(ctx, config.Config{
		DatabaseURL: dbURL, RedisURL: redisURL, WebhookSecret: webhookSecret, EvalEnabled: true,
		JWTSecret: jwtSecret, DispatchWorkers: 8,
		AdminEmail: adminEmail, AdminPassword: adminPassword,
	})
	if err != nil {
		return 0, err
	}
	defer cleanup()
	if pool, err = pgxpool.New(ctx, dbURL); err != nil {
		return 0, err
	}
	defer pool.Close()
	st = &store.Store{Queries: db.New(pool), Pool: pool}
	redisOpts, err := goredis.ParseURL(redisURL)
	if err != nil {
		return 0, err
	}
	rdb = goredis.NewClient(redisOpts)
	defer rdb.Close()
	srv := httptest.NewServer(handler)
	defer srv.Close()
	baseURL = srv.URL
	return m.Run(), nil
}

const (
	adminEmail    = "admin@example.com"
	adminPassword = "integration-admin"
)

type reply struct {
	status int
	header http.Header
	body   map[string]any
}

func (r reply) str(key string) string { s, _ := r.body[key].(string); return s }

func (r reply) errorCode() string {
	e, _ := r.body["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

// call is safe to use from many goroutines: it reports with t.Errorf, not t.Fatal.
func call(t *testing.T, method, path, token string, body any, headers ...string) reply {
	t.Helper()
	raw, isRaw := body.([]byte)
	if !isRaw && body != nil {
		raw, _ = json.Marshal(body)
	}
	req, err := http.NewRequest(method, baseURL+path, bytes.NewReader(raw))
	if err != nil {
		t.Errorf("%s %s: %v", method, path, err)
		return reply{}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Errorf("%s %s: %v", method, path, err)
		return reply{}
	}
	defer res.Body.Close()
	out := reply{status: res.StatusCode, header: res.Header}
	b, _ := io.ReadAll(res.Body)
	_ = json.Unmarshal(b, &out.body)
	return out
}

func (r reply) want(t *testing.T, status int, code string) reply {
	t.Helper()
	if r.status != status || r.errorCode() != code {
		t.Fatalf("got %d %q, want %d %q (%v)", r.status, r.errorCode(), status, code, r.body)
	}
	return r
}

type actor struct{ ID, Token string }

type point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

type world struct {
	At                             point
	Riders, Restaurants, Customers []actor
}

var worlds atomic.Int64

func newWorld(t *testing.T) world { t.Helper(); return newWorldWith(t, 2, 2) }

// newWorldWith creates a town of its own, over 40 km from the others, so that a
// test's orders never go to another test's riders.
func newWorldWith(t *testing.T, riders, capacity int) world {
	t.Helper()
	at := point{Lat: -40 + 0.4*float64(worlds.Add(1)), Lng: 77.59}
	b, _ := json.Marshal(call(t, "POST", "/api/eval/actors", "", map[string]any{
		"riders": riders, "restaurants": 2, "customers": 2, "near": at, "rider_capacity": capacity,
	}).want(t, 201, "").body)
	w := world{At: at}
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w world) newOrder(t *testing.T) reply {
	t.Helper()
	return call(t, "POST", "/api/orders", w.Customers[0].Token,
		map[string]any{"restaurant_id": w.Restaurants[0].ID}, "Idempotency-Key", uuid.NewString()).want(t, 201, "")
}

func (w world) paidOrder(t *testing.T) string {
	t.Helper()
	o := w.newOrder(t)
	pay(t, uuid.NewString(), o.str("id"), o.body["total"]).want(t, 200, "")
	return o.str("id")
}

func pay(t *testing.T, eventID, orderID string, amount any) reply {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"id": eventID, "type": "payment.succeeded", "data": map[string]any{"order_id": orderID, "amount": amount},
	})
	return call(t, "POST", "/api/payments/webhook", "", body, "X-Signature", payments.Sign(webhookSecret, time.Now(), body))
}

func setStatus(t *testing.T, orderID, token, status string) reply {
	t.Helper()
	return call(t, "POST", "/api/orders/"+orderID+"/status", token, map[string]string{"status": status})
}

// inParallel runs fn n times, all starting together, and returns every result.
func inParallel[T any](n int, fn func(i int) T) []T {
	out, start := make([]T, n), make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { <-start; out[i] = fn(i) })
	}
	close(start)
	wg.Wait()
	return out
}

func count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(fmt.Errorf("%s: %w", sql, err))
	}
	return n
}

func brokenStore(ctx context.Context) (*store.Store, error) {
	p, err := pgxpool.New(ctx, pool.Config().ConnString())
	if err != nil {
		return nil, err
	}
	p.Close()
	return &store.Store{Queries: db.New(p), Pool: p}, nil
}
