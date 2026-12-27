package dispatch

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/events"
)

const (
	streamKey  = "dispatch"         // STREAM: orders that need a rider now
	delayedKey = "dispatch:delayed" // ZSET: order id → unix ms when to try again
	readyKey   = "dispatch:ready"   // ZSET: the same orders → unix ms when the food was ready
	group      = "dispatchers"
	// All instances share one consumer name, so restarts don't leave dead consumers
	// behind. Redis still gives each message to only one reader.
	consumer = "worker"

	// The stream normally holds a few entries. The limit only protects the small free
	// Redis; the reconciler finds any order that gets cut off.
	maxStreamLen = 10_000
	// A job unfinished for this long belonged to a worker that died.
	reclaimAfter = 30 * time.Second
)

// Queue is the list of orders waiting for a rider. HTTP handlers only add to it;
// the workers do the searching.
type Queue struct {
	rdb *redis.Client
	// missed is set when Redis failed, so the reconciler looks for lost work.
	missed atomic.Bool
}

func NewQueue(rdb *redis.Client) *Queue { return &Queue{rdb: rdb} }

// Enqueue asks for a rider for this order. Call it after commit. It returns nothing:
// the order is already READY, and the reconciler finds it if this fails.
func (q *Queue) Enqueue(ctx context.Context, orderID uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_, err := q.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.XAdd(ctx, job(orderID.String()))
		events.MarkDirty(ctx, pipe)
		return nil
	})
	if err != nil {
		q.missed.Store(true)
		slog.WarnContext(ctx, "enqueue failed; the reconciler will retry", "order_id", orderID, "err", err)
	}
}

func job(orderID string) *redis.XAddArgs {
	return &redis.XAddArgs{Stream: streamKey, MaxLen: maxStreamLen, Approx: true, Values: []any{"order_id", orderID}}
}

// delay schedules another try.
func (q *Queue) delay(ctx context.Context, orderID uuid.UUID, readyAt time.Time, wait time.Duration) error {
	id := orderID.String()
	_, err := q.rdb.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.ZAdd(ctx, delayedKey, redis.Z{Score: float64(time.Now().Add(wait).UnixMilli()), Member: id})
		pipe.ZAdd(ctx, readyKey, redis.Z{Score: float64(readyAt.UnixMilli()), Member: id})
		return nil
	})
	return err
}

// moveDue puts orders whose wait is over back into the stream. Each move is one
// MULTI, so a crash can't lose an order in between. Two instances may both move the
// same order; a second job for it finds nothing to do.
func (q *Queue) moveDue(ctx context.Context) error {
	ids, err := q.rdb.ZRangeByScore(ctx, delayedKey, dueBy(time.Now())).Result()
	if err != nil || len(ids) == 0 {
		return err
	}
	// Oldest food first: in a rush there aren't enough riders for everyone.
	ready, err := q.rdb.ZMScore(ctx, readyKey, ids...).Result()
	if err != nil {
		return err
	}
	since := make(map[string]float64, len(ids))
	for i, id := range ids {
		since[id] = ready[i]
	}
	slices.SortFunc(ids, func(a, b string) int { return cmp.Compare(since[a], since[b]) })
	_, err = q.rdb.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		for _, id := range ids {
			pipe.XAdd(ctx, job(id))
			pipe.ZRem(ctx, delayedKey, id)
			pipe.ZRem(ctx, readyKey, id)
		}
		return nil
	})
	return err
}

func (q *Queue) createGroup(ctx context.Context) error {
	err := q.rdb.XGroupCreateMkStream(ctx, streamKey, group, "0").Err()
	if err != nil && strings.HasPrefix(err.Error(), "BUSYGROUP") {
		return nil // it already exists
	}
	return err
}

// next waits up to 2 seconds for jobs.
func (q *Queue) next(ctx context.Context) ([]redis.XMessage, error) {
	res, err := q.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group: group, Consumer: consumer, Streams: []string{streamKey, ">"}, Count: 10, Block: 2 * time.Second,
	}).Result()
	switch {
	case errors.Is(err, redis.Nil):
		return nil, nil // nothing to do
	case err != nil && strings.HasPrefix(err.Error(), "NOGROUP"):
		return nil, q.createGroup(ctx) // Redis was wiped
	case err != nil:
		return nil, err
	}
	return res[0].Messages, nil
}

// abandoned takes over jobs that were handed out but never finished.
func (q *Queue) abandoned(ctx context.Context) ([]redis.XMessage, error) {
	msgs, _, err := q.rdb.XAutoClaim(ctx, &redis.XAutoClaimArgs{
		Stream: streamKey, Group: group, Consumer: consumer, MinIdle: reclaimAfter, Start: "0-0", Count: 10,
	}).Result()
	if err != nil && strings.HasPrefix(err.Error(), "NOGROUP") {
		return nil, q.createGroup(ctx)
	}
	return msgs, err
}

// done removes a finished job. Without XDEL the stream would keep it.
func (q *Queue) done(ctx context.Context, messageID string) error {
	_, err := q.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.XAck(ctx, streamKey, group, messageID)
		pipe.XDel(ctx, streamKey, messageID)
		return nil
	})
	return err
}
