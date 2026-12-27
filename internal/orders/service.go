package orders

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/events"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/store"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
	"github.com/YashSejani/realtime-dispatch/internal/surge"
)

// Dispatcher finds a rider for a READY order, in the background.
type Dispatcher interface {
	Enqueue(ctx context.Context, orderID uuid.UUID)
}

type Service struct {
	store      *store.Store
	events     *events.Publisher
	riders     *riders.Service
	dispatcher Dispatcher
	surge      *surge.Service
}

func NewService(s *store.Store, e *events.Publisher, rs *riders.Service, d Dispatcher, sg *surge.Service) *Service {
	return &Service{store: s, events: e, riders: rs, dispatcher: d, surge: sg}
}

// canSee: the customer who ordered, the restaurant cooking it, the rider carrying
// it, and admins.
func canSee(o db.Order, p auth.Principal) bool {
	switch p.Role {
	case auth.Admin:
		return true
	case auth.Customer:
		return o.CustomerID == p.ID
	case auth.Restaurant:
		return o.RestaurantID == p.ID
	case auth.Rider:
		return o.RiderID != nil && *o.RiderID == p.ID
	default:
		return false
	}
}

// get answers 404 for someone else's order, exactly as for a missing one, so
// nobody can find out which order ids exist.
func (s *Service) get(ctx context.Context, id uuid.UUID, p auth.Principal) (db.Order, error) {
	order, err := s.store.GetOrder(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !canSee(order, p)) {
		return db.Order{}, apierr.ErrNotFound
	}
	return order, err
}

// changeStatus moves an order on behalf of a user.
func (s *Service) changeStatus(ctx context.Context, id uuid.UUID, to Status, p auth.Principal, reason string) (db.Order, error) {
	var meta map[string]any
	if reason != "" {
		meta = map[string]any{"reason": reason}
	}
	// If someone else changes the order between our read and our write, the write
	// matches nothing and we decide again from the new status. Each retry means the
	// order moved forward, and it can only do that a few times.
	for range len(allStatuses) {
		order, err := s.get(ctx, id, p)
		if err != nil {
			return order, err
		}
		from := Status(order.Status)
		noop, err := authorize(from, to, p.Role)
		if err != nil || noop {
			return order, err
		}
		if to == Accepted && order.PaymentStatus != Paid {
			return order, apierr.ErrPaymentPending
		}

		err = s.store.WithTx(ctx, func(q *db.Queries) error {
			var err error
			order, err = Transition(ctx, q, id, from, to, Actor{Role: p.Role, ID: &p.ID}, meta)
			if err != nil {
				return err
			}
			if !canSee(order, p) {
				return errStale // the order was taken from this rider since we read it
			}
			return freeRider(ctx, q, order)
		})
		if errors.Is(err, errStale) {
			continue
		}
		if err != nil {
			return order, err
		}
		s.announce(ctx, order)
		return order, nil
	}
	return db.Order{}, apierr.ErrInvalidTransition
}

// freeRider gives the rider's slot back when an order ends. It's part of the same
// transaction: a crash can't leave a rider with a slot that is used by nothing.
func freeRider(ctx context.Context, q *db.Queries, order db.Order) error {
	if s := Status(order.Status); s != Delivered && s != Cancelled {
		return nil
	}
	if order.RiderID != nil {
		return q.ReleaseSlot(ctx, *order.RiderID)
	}
	// Cancelled while a rider was being asked: withdraw the offer.
	riderID, err := q.CancelPendingOffer(ctx, order.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return q.ReleaseSlot(ctx, riderID)
}

// announce tells the rest of the system about a committed change.
func (s *Service) announce(ctx context.Context, order db.Order) {
	s.events.Status(ctx, order.ID, order.Status, order.UpdatedAt)
	switch Status(order.Status) {
	case Ready:
		s.dispatcher.Enqueue(ctx, order.ID)
	case PickedUp:
		s.riders.PickedUp(ctx, order.ID)
	case Delivered, Cancelled:
		if order.RiderID != nil {
			s.riders.EndDelivery(ctx, *order.RiderID, order.ID)
		}
	}
}
