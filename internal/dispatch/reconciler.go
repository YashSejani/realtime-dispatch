package dispatch

import (
	"context"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/events"
)

// aliveKey is set once Redis has been filled from Postgres. If it's missing, Redis
// was wiped.
const aliveKey = "bg:alive"

// Reconcile repairs what a crash or a Redis failure left behind: queue jobs and offer
// timers that were never written. It asks Postgres only if there was recent activity
// or something went wrong.
func (s *Service) Reconcile(ctx context.Context) error {
	flags, err := s.rdb.MGet(ctx, aliveKey, events.DirtyKey).Result()
	if err != nil {
		return err
	}
	if flags[0] == nil {
		return s.Rebuild(ctx)
	}
	missed := s.queue.missed.Swap(false)
	if flags[1] == nil && !missed {
		return nil
	}
	if err := s.repair(ctx); err != nil {
		s.queue.missed.Store(true) // try again next time
		return err
	}
	return nil
}

// Rebuild fills Redis from Postgres. It runs on boot and after Redis was wiped.
func (s *Service) Rebuild(ctx context.Context) error {
	if err := s.riders.Rebuild(ctx); err != nil {
		return err
	}
	if err := s.queue.createGroup(ctx); err != nil {
		return err
	}
	if err := s.repair(ctx); err != nil {
		return err
	}
	return s.rdb.Set(ctx, aliveKey, 1, 0).Err()
}

func (s *Service) repair(ctx context.Context) error {
	offers, err := s.store.ListPendingDeadlines(ctx)
	if err != nil {
		return err
	}
	if len(offers) > 0 {
		timers := make([]redis.Z, len(offers))
		for i, o := range offers {
			timers[i] = redis.Z{Score: float64(o.ExpiresAt.UnixMilli()), Member: o.ID.String()}
		}
		if err := s.rdb.ZAdd(ctx, deadlinesKey, timers...).Err(); err != nil {
			return err
		}
	}

	// Finished jobs are deleted, so anything in the stream is still being worked on.
	// Wait until it's empty; otherwise we'd queue the same orders again and again.
	if n, err := s.rdb.XLen(ctx, streamKey).Result(); err != nil || n > 0 {
		return err
	}
	ids, err := s.store.ListForgottenOrders(ctx, maxWait)
	if err != nil || len(ids) == 0 {
		return err
	}
	return s.enqueueUnlessDelayed(ctx, ids)
}

// enqueueUnlessDelayed skips orders that already have a retry scheduled.
func (s *Service) enqueueUnlessDelayed(ctx context.Context, ids []uuid.UUID) error {
	members := make([]string, len(ids))
	for i, id := range ids {
		members[i] = id.String()
	}
	due, err := s.rdb.ZMScore(ctx, delayedKey, members...).Result()
	if err != nil {
		return err
	}
	for i, id := range ids {
		if due[i] == 0 { // not in the set
			s.queue.Enqueue(ctx, id)
		}
	}
	return nil
}
