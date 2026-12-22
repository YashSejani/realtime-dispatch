// Package store owns the Postgres pool, migrations and transactions.
package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	migrations "github.com/YashSejani/realtime-dispatch/db"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

type Store struct {
	*db.Queries // queries outside a transaction
	Pool        *pgxpool.Pool
}

func Open(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		// The pgx error can contain the connection string, so it is not wrapped.
		return nil, errors.New("DATABASE_URL is not a valid Postgres URL")
	}
	cfg.MaxConns = 10 // the free Neon compute is small; more connections would only queue there
	cfg.MaxConnIdleTime = 5 * time.Minute
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Store{Queries: db.New(pool), Pool: pool}, nil
}

// Migrate applies the embedded migrations that haven't run yet.
func (s *Store) Migrate(ctx context.Context) error {
	dir, err := fs.Sub(migrations.Migrations, "migrations")
	if err != nil {
		return err
	}
	conn := stdlib.OpenDBFromPool(s.Pool)
	defer conn.Close() // closes the database/sql wrapper, not the pool
	provider, err := goose.NewProvider(goose.DialectPostgres, conn, dir)
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}

const maxTxAttempts = 3

// WithTx runs fn in one transaction and commits if it returns nil.
//
// fn may run more than once: Postgres aborts one side of a deadlock (40P01) or a
// serialization conflict (40001), and running it again is the correct response.
// So fn must only touch the database; Redis writes happen after WithTx returns.
func (s *Store) WithTx(ctx context.Context, fn func(q *db.Queries) error) error {
	var err error
	for attempt := 1; attempt <= maxTxAttempts; attempt++ {
		err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error { return fn(s.Queries.WithTx(tx)) })
		if !retryable(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * 10 * time.Millisecond):
		}
	}
	return fmt.Errorf("transaction failed after %d attempts: %w", maxTxAttempts, err)
}

func retryable(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "40P01" || pg.Code == "40001")
}

func IsUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}
