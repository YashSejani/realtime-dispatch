// Package dispatch finds a rider for every READY order.
//
// Redis finds candidates and wakes things up. Postgres decides: every reservation,
// accept and expiry is a conditional UPDATE under the order's row lock. No Redis
// lock is involved, so losing Redis can delay an order but never assign it twice.
package dispatch

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/events"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/store"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

// giveUpAfter is how long we look for a rider. After that the order stays READY with
// delay_reason NO_RIDER_AVAILABLE, for ops to handle.
const giveUpAfter = 15 * time.Minute

var maxWait = pgtype.Interval{Microseconds: giveUpAfter.Microseconds(), Valid: true}

// Prefer someone close; go further only if nobody there is free.
var radiusStepsKm = []float64{3, 5, 8}

type Service struct {
	store   *store.Store
	rdb     *redis.Client
	queue   *Queue
	riders  *riders.Service
	events  *events.Publisher
	workers int
}

func NewService(s *store.Store, rdb *redis.Client, q *Queue, rs *riders.Service, e *events.Publisher, workers int) *Service {
	return &Service{store: s, rdb: rdb, queue: q, riders: rs, events: e, workers: max(1, workers)}
}

// Dispatch offers the order to the nearest free rider, or schedules another try.
// Running it twice for one order is harmless, so the queue may deliver a job twice.
func (s *Service) Dispatch(ctx context.Context, orderID uuid.UUID) error {
	order, err := s.store.GetDispatchable(ctx, db.GetDispatchableParams{ID: orderID, MaxWait: maxWait})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // assigned, cancelled, being offered, or too old
	}
	if err != nil {
		return err
	}

	tried := 0
	for _, km := range radiusStepsKm {
		near, err := s.riders.Nearby(ctx, order.Lat, order.Lng, km)
		if err != nil {
			return err
		}
		if len(near) == tried {
			continue // the wider circle has nobody new
		}
		tried = len(near)
		if done, err := s.offerToNearest(ctx, orderID, near); done || err != nil {
			return err
		}
	}

	attempts, err := s.store.MarkNoRider(ctx, orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.queue.delay(ctx, orderID, backoff(attempts))
}

// backoff waits 5 seconds after the first try and 10 after every other. Waiting longer
// would leave orders without a rider although someone has become free. It's cheap
// enough, because retries only run while riders are online.
func backoff(attempts int32) time.Duration {
	if attempts <= 1 {
		return 5 * time.Second
	}
	return 10 * time.Second
}

// offerToNearest goes through the riders, nearest first, until one has a free slot.
// done is true if the order needs no more work.
func (s *Service) offerToNearest(ctx context.Context, orderID uuid.UUID, near []uuid.UUID) (done bool, err error) {
	ids, err := s.store.ListAvailableRiders(ctx, db.ListAvailableRidersParams{Ids: near, OrderID: orderID})
	if err != nil {
		return false, err
	}
	available := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		available[id] = true
	}
	for _, riderID := range near { // near is sorted by distance, the query result isn't
		if !available[riderID] {
			continue
		}
		err := s.offer(ctx, orderID, riderID)
		if errors.Is(err, errRiderFull) {
			continue // another order took the slot a moment ago
		}
		if errors.Is(err, errOrderTaken) {
			return true, nil
		}
		return err == nil, err
	}
	return false, nil
}

var (
	errRiderFull  = errors.New("rider has no free slot")
	errOrderTaken = errors.New("order no longer needs a rider")
)

// offer reserves one of the rider's slots and creates the offer, both or neither.
func (s *Service) offer(ctx context.Context, orderID, riderID uuid.UUID) error {
	offerID := uuid.New()
	var expiresAt time.Time
	err := s.store.WithTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockUnassigned(ctx, orderID); errors.Is(err, pgx.ErrNoRows) {
			return errOrderTaken
		} else if err != nil {
			return err
		}
		rows, err := q.ReserveSlot(ctx, riderID)
		if err != nil {
			return err
		}
		if rows == 0 {
			return errRiderFull
		}
		expiresAt, err = q.InsertOffer(ctx, db.InsertOfferParams{ID: offerID, OrderID: orderID, RiderID: riderID})
		if store.IsUniqueViolation(err) {
			return errOrderTaken // another worker was faster; the rollback returns the slot
		}
		return err
	})
	if err != nil {
		return err
	}
	if err := s.startTimer(ctx, offerID, expiresAt); err != nil {
		// The offer is saved, so this isn't a failure. The reconciler sets the timer.
		s.queue.missed.Store(true)
		slog.WarnContext(ctx, "offer timer not set", "offer_id", offerID, "err", err)
	}
	return nil
}
