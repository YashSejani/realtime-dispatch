package dispatch

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/orders"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

const (
	pending  = "PENDING"
	accepted = "ACCEPTED"
	rejected = "REJECTED"
	expired  = "EXPIRED"
)

type point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

type offerView struct {
	OfferID   uuid.UUID `json:"offer_id"`
	OrderID   uuid.UUID `json:"order_id"`
	ExpiresAt time.Time `json:"expires_at"`
	Pickup    point     `json:"pickup"`
	Drop      point     `json:"drop"`
}

// ListOffers shows a rider the offers they can still accept.
func (s *Service) ListOffers(w http.ResponseWriter, r *http.Request) error {
	riderID, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	if p, _ := auth.From(r.Context()); p.Role != auth.Admin && p.ID != riderID {
		return apierr.ErrForbidden.WithMessage("you can only see your own offers")
	}
	rows, err := s.store.ListOpenOffers(r.Context(), riderID)
	if err != nil {
		return err
	}
	out := make([]offerView, len(rows))
	for i, o := range rows {
		out[i] = offerView{OfferID: o.ID, OrderID: o.OrderID, ExpiresAt: o.ExpiresAt,
			Pickup: point{o.PickupLat, o.PickupLng}, Drop: point{o.DropLat, o.DropLng}}
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"offers": out})
}

func (s *Service) Accept(w http.ResponseWriter, r *http.Request) error {
	riderID, offerID, err := ownOffer(r)
	if err != nil {
		return err
	}
	order, err := s.accept(r.Context(), riderID, offerID)
	if err != nil {
		return err
	}
	view, err := orders.ViewOf(order)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) Reject(w http.ResponseWriter, r *http.Request) error {
	riderID, offerID, err := ownOffer(r)
	if err != nil {
		return err
	}
	if err := s.reject(r.Context(), riderID, offerID); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"offer_id": offerID, "status": rejected})
}

func ownOffer(r *http.Request) (riderID, offerID uuid.UUID, err error) {
	if riderID, err = httpx.PathID(r, "id"); err != nil {
		return
	}
	if p, _ := auth.From(r.Context()); p.ID != riderID {
		return riderID, offerID, apierr.ErrForbidden.WithMessage("you can only answer your own offers")
	}
	offerID, err = httpx.PathID(r, "offerId")
	return
}

// accept gives the order to the rider. However many requests arrive at once, only one
// can succeed: they queue up on the order's lock, and the first one changes both
// conditions that the others need (the offer is PENDING, the order has no rider).
//
// The rider's load doesn't change: the slot was reserved when the offer was made.
func (s *Service) accept(ctx context.Context, riderID, offerID uuid.UUID) (db.Order, error) {
	var order db.Order
	err := s.store.WithTx(ctx, func(q *db.Queries) error {
		orderID, err := answer(ctx, q, riderID, offerID, accepted)
		if err != nil {
			return err
		}
		order, err = q.AssignRider(ctx, db.AssignRiderParams{ID: orderID, RiderID: riderID})
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.ErrAlreadyAssigned
		}
		if err != nil {
			return err
		}
		return orders.RecordEvent(ctx, q, orderID, "RIDER_ASSIGNED", orders.Actor{Role: auth.Rider, ID: &riderID},
			map[string]any{"offer_id": offerID})
	})
	if err != nil {
		return order, err
	}

	s.stopTimer(ctx, offerID)
	s.events.Assigned(ctx, order.ID, riderID, order.UpdatedAt)
	restaurant, err := s.store.GetRestaurant(context.WithoutCancel(ctx), order.RestaurantID)
	if err != nil {
		slog.WarnContext(ctx, "delivery not tracked", "order_id", order.ID, "err", err)
		return order, nil // the rider has the order; only live tracking is affected
	}
	s.riders.StartDelivery(ctx, riders.Delivery{OrderID: order.ID, RiderID: riderID, Status: order.Status, ReadyAt: order.ReadyAt,
		PickupLat: restaurant.Lat, PickupLng: restaurant.Lng, DropLat: order.DropLat, DropLng: order.DropLng})
	return order, nil
}

// reject frees the slot and asks the next rider right away.
func (s *Service) reject(ctx context.Context, riderID, offerID uuid.UUID) error {
	var orderID uuid.UUID
	err := s.store.WithTx(ctx, func(q *db.Queries) error {
		var err error
		if orderID, err = answer(ctx, q, riderID, offerID, rejected); err != nil {
			return err
		}
		if err := q.ReleaseSlot(ctx, riderID); err != nil {
			return err
		}
		return orders.RecordEvent(ctx, q, orderID, "OFFER_REJECTED", orders.Actor{Role: auth.Rider, ID: &riderID},
			map[string]any{"offer_id": offerID})
	})
	if err != nil {
		return err
	}
	s.stopTimer(ctx, offerID)
	s.queue.Enqueue(ctx, orderID)
	return nil
}

// answer locks the order and changes the offer from PENDING to status, or explains
// why it can't.
func answer(ctx context.Context, q *db.Queries, riderID, offerID uuid.UUID, status string) (orderID uuid.UUID, err error) {
	offer, err := q.GetOffer(ctx, offerID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && offer.RiderID != riderID) {
		return orderID, apierr.ErrNotFound.WithMessage("offer not found")
	}
	if err != nil {
		return orderID, err
	}
	// Reading the offer above took no lock. The order is always locked first.
	if _, err := q.LockOrder(ctx, offer.OrderID); err != nil {
		return orderID, err
	}
	rows, err := q.AnswerOffer(ctx, db.AnswerOfferParams{ID: offerID, Status: status})
	if err != nil || rows == 1 {
		return offer.OrderID, err
	}
	// Read again: it may have changed while we waited for the lock.
	if offer, err = q.GetOffer(ctx, offerID); err != nil {
		return orderID, err
	}
	if offer.Status == expired || (offer.Status == pending && offer.Overdue) {
		return orderID, apierr.ErrOfferExpired
	}
	return orderID, apierr.ErrOfferNotPending
}

// stopTimer only tidies up. A leftover timer finds the offer answered and does nothing.
func (s *Service) stopTimer(ctx context.Context, offerID uuid.UUID) {
	if err := s.rdb.ZRem(context.WithoutCancel(ctx), deadlinesKey, offerID.String()).Err(); err != nil {
		slog.WarnContext(ctx, "offer timer not removed", "offer_id", offerID, "err", err)
	}
}
