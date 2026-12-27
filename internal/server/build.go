package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/admin"
	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/config"
	"github.com/YashSejani/realtime-dispatch/internal/dispatch"
	"github.com/YashSejani/realtime-dispatch/internal/eval"
	"github.com/YashSejani/realtime-dispatch/internal/events"
	"github.com/YashSejani/realtime-dispatch/internal/orders"
	"github.com/YashSejani/realtime-dispatch/internal/payments"
	"github.com/YashSejani/realtime-dispatch/internal/ratelimit"
	"github.com/YashSejani/realtime-dispatch/internal/restaurants"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/store"
	"github.com/YashSejani/realtime-dispatch/internal/support"
	"github.com/YashSejani/realtime-dispatch/internal/surge"
	"github.com/YashSejani/realtime-dispatch/internal/tracking"
)

// Build connects to Postgres and Redis, prepares them, wires the modules and starts
// the background loops. The returned function stops the loops, waits for them and
// closes the connections.
func Build(ctx context.Context, cfg config.Config) (http.Handler, func(), error) {
	// Neon may be asleep on boot, so give the first connection time to wake it.
	bootCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, nil, err
	}
	redisOpts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		st.Pool.Close()
		return nil, nil, errors.New("REDIS_URL is not a valid Redis URL")
	}
	redisOpts.PoolSize = 20 // the free Redis allows 50 connections, and a deploy runs two servers
	rdb := redis.NewClient(redisOpts)
	loopCtx, stopLoops := context.WithCancel(ctx)
	var loops sync.WaitGroup
	cleanup := func() {
		stopLoops()
		loops.Wait() // they use the connections closed below
		_ = rdb.Close()
		st.Pool.Close()
	}

	tokens := auth.NewTokens(cfg.JWTSecret)
	publisher := events.NewPublisher(rdb)
	riderSvc := riders.NewService(st, rdb)
	surgeSvc := surge.NewService(st, rdb, riderSvc, publisher)
	queue := dispatch.NewQueue(rdb)
	dispatchSvc := dispatch.NewService(st, rdb, queue, riderSvc, publisher, surgeSvc, cfg.DispatchWorkers)
	authSvc, err := auth.NewService(st, tokens)
	if err == nil {
		err = prepare(bootCtx, cfg, st, rdb, authSvc)
	}
	if err == nil {
		err = dispatchSvc.Rebuild(bootCtx)
	}
	if err != nil {
		cleanup()
		return nil, nil, err
	}

	orderSvc := orders.NewService(st, publisher, riderSvc, queue, surgeSvc)
	hub := tracking.NewHub(rdb)
	var models []support.Model
	if cfg.LLMKey != "" {
		for _, name := range cfg.LLMModels {
			models = append(models, support.NewGemini(name, cfg.LLMKey))
		}
	}
	deps := Deps{
		Tokens:      tokens,
		Auth:        authSvc,
		Orders:      orderSvc,
		Tracking:    tracking.NewHandler(hub, orderSvc),
		Restaurants: restaurants.NewHandler(st),
		Riders:      riderSvc,
		Dispatch:    dispatchSvc,
		Webhook:     payments.NewWebhook(st, publisher, cfg.WebhookSecret),
		Admin:       admin.NewHandler(st, authSvc),
		Surge:       surgeSvc,
		Support:     support.NewService(st, orderSvc, support.NewChain(models...)),
		Checks: map[string]func(context.Context) error{
			"postgres": st.Pool.Ping,
			"redis":    func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
		},
	}
	if cfg.RateLimit {
		deps.Limiter = ratelimit.New(rdb)
	}
	if cfg.EvalEnabled {
		deps.Eval = eval.NewHandler(st, tokens, riderSvc)
	}
	loops.Go(func() { riderSvc.Run(loopCtx) })
	loops.Go(func() { dispatchSvc.Run(loopCtx) })
	loops.Go(func() { hub.Run(loopCtx) })
	loops.Go(func() { orderSvc.RunDelays(loopCtx) })
	loops.Go(func() { surgeSvc.Run(loopCtx) })
	return NewRouter(deps), cleanup, nil
}

func prepare(ctx context.Context, cfg config.Config, st *store.Store, rdb *redis.Client, authSvc *auth.Service) error {
	if err := st.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if err := rdb.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis: %w", err)
	}
	if cfg.AdminEmail == "" {
		return nil
	}
	if err := authSvc.SeedAdmin(ctx, cfg.AdminEmail, cfg.AdminPassword); err != nil {
		return fmt.Errorf("seed admin: %w", err)
	}
	return nil
}
