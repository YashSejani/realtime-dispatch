package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/config"
	"github.com/YashSejani/realtime-dispatch/internal/eval"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/server"
	"github.com/YashSejani/realtime-dispatch/internal/store"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	// .env is for local development only. Real environment variables win, and on
	// Render the file doesn't exist, so the error is ignored.
	_ = godotenv.Load()
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	handler, cleanup, err := build(ctx, cfg)
	if err != nil {
		return err
	}
	defer cleanup()

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	slog.Info("listening", "port", cfg.Port, "eval_enabled", cfg.EvalEnabled)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

// build connects to Postgres and Redis, prepares the database and wires the modules.
func build(ctx context.Context, cfg config.Config) (http.Handler, func(), error) {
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
	rdb := redis.NewClient(redisOpts)
	cleanup := func() {
		_ = rdb.Close()
		st.Pool.Close()
	}

	tokens := auth.NewTokens(cfg.JWTSecret)
	authSvc, err := auth.NewService(st, tokens)
	if err == nil {
		err = prepare(bootCtx, cfg, st, rdb, authSvc)
	}
	if err != nil {
		cleanup()
		return nil, nil, err
	}

	deps := server.Deps{
		Tokens: tokens,
		Auth:   authSvc,
		Checks: map[string]func(context.Context) error{
			"postgres": st.Pool.Ping,
			"redis":    func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
		},
	}
	if cfg.EvalEnabled {
		deps.Eval = eval.NewHandler(st, tokens, riders.NewPresence(rdb))
	}
	return server.NewRouter(deps), cleanup, nil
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
