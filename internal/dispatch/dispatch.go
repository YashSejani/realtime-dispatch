// Package dispatch finds a rider for every READY order.
//
// Redis finds candidates and wakes things up. Postgres decides: every reservation,
// accept and expiry is a conditional UPDATE under the order's row lock. No Redis
// lock is involved, so losing Redis can delay an order but never assign it twice.
package dispatch

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/events"
	"github.com/YashSejani/realtime-dispatch/internal/geo"
	"github.com/YashSejani/realtime-dispatch/internal/orders"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/store"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
	"github.com/YashSejani/realtime-dispatch/internal/surge"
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
	surge   *surge.Service
}

func NewService(s *store.Store, rdb *redis.Client, q *Queue, rs *riders.Service, e *events.Publisher, sg *surge.Service, workers int) *Service {
	return &Service{store: s, rdb: rdb, queue: q, riders: rs, events: e, surge: sg, workers: max(1, workers)}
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

	trip := geo.Trip{Pickup: geo.Point{Lat: order.Lat, Lng: order.Lng}, Drop: geo.Point{Lat: order.DropLat, Lng: order.DropLng}}
	steps := radiusStepsKm
	if s.surge.At(ctx, order.Lat, order.Lng) > 1 {
		steps = steps[1:] // everyone close is busy, so look further right away
	}
	tried := 0
	for _, km := range steps {
		near, err := s.riders.Nearby(ctx, order.Lat, order.Lng, km)
		if err != nil {
			return err
		}
		if len(near) == tried {
			continue // the wider circle has nobody new
		}
		tried = len(near)
		if done, err := s.offerToBest(ctx, orderID, trip, near); done || err != nil {
			return err
		}
	}

	missed, err := s.store.MarkNoRider(ctx, orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.queue.delay(ctx, orderID, *missed.ReadyAt, backoff(missed.DispatchAttempts))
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

// batchingBonusKm is how much further away a rider may be if they can take this order
// along with one they are about to collect.
const batchingBonusKm = 1.5

type scored struct {
	riderID uuid.UUID
	score   float64 // in km; lower is better
	batched bool
}

// rank sorts the free riders: by distance, but riders on the same route come earlier.
// near must be sorted by distance; equal scores keep that order.
func rank(trip geo.Trip, near []riders.Candidate, free map[uuid.UUID]bool, pickups map[uuid.UUID][]geo.Trip) []scored {
	var out []scored
	for _, c := range near {
		if !free[c.ID] {
			continue
		}
		r := scored{riderID: c.ID, score: c.Km}
		if slices.ContainsFunc(pickups[c.ID], func(other geo.Trip) bool { return geo.SameRoute(trip, other) }) {
			r.batched, r.score = true, r.score-batchingBonusKm
		}
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(a, b scored) int { return cmp.Compare(a.score, b.score) })
	return out
}

// offerToBest goes through the free riders, best first, until one has a slot. done is
// true if the order needs no more work.
func (s *Service) offerToBest(ctx context.Context, orderID uuid.UUID, trip geo.Trip, near []riders.Candidate) (done bool, err error) {
	ids := make([]uuid.UUID, len(near))
	for i, c := range near {
		ids[i] = c.ID
	}
	rows, err := s.store.ListAvailableRiders(ctx, db.ListAvailableRidersParams{Ids: ids, OrderID: orderID})
	if err != nil {
		return false, err
	}
	free := make(map[uuid.UUID]bool, len(rows))
	var busy []uuid.UUID // with an order, but room for another
	for _, r := range rows {
		free[r.ID] = true
		if r.Load > 0 {
			busy = append(busy, r.ID)
		}
	}
	pickups, err := s.upcomingPickups(ctx, busy)
	if err != nil {
		return false, err
	}
	for _, r := range rank(trip, near, free, pickups) {
		err := s.offer(ctx, orderID, r.riderID, r.batched)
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

func (s *Service) upcomingPickups(ctx context.Context, riderIDs []uuid.UUID) (map[uuid.UUID][]geo.Trip, error) {
	if len(riderIDs) == 0 {
		return nil, nil
	}
	rows, err := s.store.ListUpcomingPickups(ctx, riderIDs)
	out := map[uuid.UUID][]geo.Trip{}
	for _, r := range rows {
		out[r.RiderID] = append(out[r.RiderID], geo.Trip{Pickup: geo.Point{Lat: r.Lat, Lng: r.Lng}, Drop: geo.Point{Lat: r.DropLat, Lng: r.DropLng}})
	}
	return out, err
}

var (
	errRiderFull  = errors.New("rider has no free slot")
	errOrderTaken = errors.New("order no longer needs a rider")
)

// offer reserves one of the rider's slots and creates the offer, both or neither.
func (s *Service) offer(ctx context.Context, orderID, riderID uuid.UUID, batched bool) error {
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
		if err != nil || !batched {
			return err
		}
		return orders.RecordEvent(ctx, q, orderID, "BATCH_OFFERED", orders.System, map[string]any{"offer_id": offerID, "rider_id": riderID})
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
