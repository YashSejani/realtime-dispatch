package dispatch

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Run works until ctx is cancelled, then finishes the jobs in progress and returns.
func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { every(ctx, time.Second, "offer timers", s.tick) })
	wg.Go(func() { every(ctx, 10*time.Second, "reconciler", s.Reconcile) })

	// One reader hands jobs to all workers, so waiting for work takes one Redis
	// connection and not one per worker.
	jobs := make(chan redis.XMessage)
	for range s.workers {
		wg.Go(func() {
			for m := range jobs {
				s.handle(ctx, m)
			}
		})
	}
	s.read(ctx, jobs)
	close(jobs)
	wg.Wait()
}

func every(ctx context.Context, d time.Duration, name string, fn func(context.Context) error) {
	tick := time.NewTicker(d)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := fn(ctx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, name+" failed", "err", err)
			}
		}
	}
}

func (s *Service) read(ctx context.Context, jobs chan<- redis.XMessage) {
	var lastClaim time.Time
	for ctx.Err() == nil {
		fetch := s.queue.next
		if time.Since(lastClaim) > 10*time.Second {
			fetch, lastClaim = s.queue.abandoned, time.Now()
		}
		msgs, err := fetch(ctx)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "reading the dispatch queue failed", "err", err)
			select { // don't hammer a Redis that is down
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
		for _, m := range msgs {
			select {
			case jobs <- m:
			case <-ctx.Done():
				return // not marked done, so it is picked up again after the restart
			}
		}
	}
}

func (s *Service) handle(ctx context.Context, m redis.XMessage) {
	// Detached, so a shutdown lets the current job finish.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	text, _ := m.Values["order_id"].(string)
	orderID, err := uuid.Parse(text)
	if err != nil {
		slog.ErrorContext(ctx, "dropped a broken dispatch job", "message", m.ID)
	} else if err := s.Dispatch(ctx, orderID); err != nil {
		// Not marked done: it's tried again after 30 seconds.
		slog.ErrorContext(ctx, "dispatch failed", "order_id", orderID, "err", err)
		return
	}
	if err := s.queue.done(ctx, m.ID); err != nil {
		slog.WarnContext(ctx, "dispatch job not removed", "message", m.ID, "err", err)
	}
}
