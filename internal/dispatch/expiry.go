package dispatch

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/orders"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

const deadlinesKey = "offers:deadlines" // ZSET: offer id → unix ms when it expires

func (s *Service) startTimer(ctx context.Context, offerID uuid.UUID, at time.Time) error {
	return s.rdb.ZAdd(ctx, deadlinesKey, redis.Z{Score: float64(at.UnixMilli()), Member: offerID.String()}).Err()
}

// due returns up to 100 members whose time has come.
func due(ctx context.Context, rdb *redis.Client, key string) ([]string, error) {
	return rdb.ZRangeArgs(ctx, redis.ZRangeArgs{Key: key, ByScore: true, Start: "-inf",
		Stop: strconv.FormatInt(time.Now().UnixMilli(), 10), Count: 100}).Result()
}

// tick runs every second. While nothing is due it asks only Redis, so Postgres can sleep.
func (s *Service) tick(ctx context.Context) error {
	ids, err := due(ctx, s.rdb, deadlinesKey)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		offerID, err := uuid.Parse(id)
		settled := err != nil // not an id: just remove it
		if err == nil {
			settled, err = s.ExpireOffer(ctx, offerID)
			errs = append(errs, err)
		}
		if settled {
			errs = append(errs, s.rdb.ZRem(ctx, deadlinesKey, id).Err())
		}
	}

	// With no rider online a retry can't succeed, so don't wake Postgres for it.
	// Waiting orders move as soon as someone comes online.
	online, err := s.riders.AnyOnline(ctx)
	if err == nil && online {
		err = s.queue.moveDue(ctx)
	}
	return errors.Join(append(errs, err)...)
}

// ExpireOffer ends an offer whose time is up, frees the rider's slot and looks for the
// next rider. settled is false if it's still open by the database's clock: ours only
// says when to look, never whether an offer is over.
func (s *Service) ExpireOffer(ctx context.Context, offerID uuid.UUID) (settled bool, err error) {
	var searchAgain bool
	var orderID uuid.UUID
	err = s.store.WithTx(ctx, func(q *db.Queries) error {
		settled, searchAgain = true, false // WithTx may run this again
		offer, err := q.GetOffer(ctx, offerID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && offer.Status != pending) {
			return nil // already answered
		}
		if err != nil {
			return err
		}
		orderID = offer.OrderID
		// Same lock as accept and cancel, so only one of them can end this offer.
		order, err := q.LockOrder(ctx, orderID)
		if err != nil {
			return err
		}
		riderID, err := q.ExpireOffer(ctx, offerID)
		if errors.Is(err, pgx.ErrNoRows) {
			// Answered while we waited for the lock, or not due yet. Look again later;
			// an answered offer is settled then.
			settled = false
			return nil
		}
		if err != nil {
			return err
		}
		if err := q.ReleaseSlot(ctx, riderID); err != nil {
			return err
		}
		searchAgain = order.Status == string(orders.Ready) && order.RiderID == nil
		return orders.RecordEvent(ctx, q, orderID, "OFFER_EXPIRED", orders.System,
			map[string]any{"offer_id": offerID, "rider_id": riderID})
	})
	if err != nil {
		return false, err
	}
	if searchAgain {
		s.queue.Enqueue(ctx, orderID)
	}
	return settled, nil
}
