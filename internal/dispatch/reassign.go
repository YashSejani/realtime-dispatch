package dispatch

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/orders"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

type reassignRequest struct {
	Reason string `json:"reason" validate:"max=500"`
}

// Reassign lets an admin take an order from a rider who disappeared before the pickup,
// and look for another one. It's never automatic: only a person can judge whether the
// first rider is really gone, and a wrong guess would send two riders.
//
// For an order without a rider, it starts the search again.
func (s *Service) Reassign(w http.ResponseWriter, r *http.Request) error {
	orderID, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	var req reassignRequest
	if r.ContentLength != 0 { // the reason is optional, and so is the body
		if req, err = httpx.Decode[reassignRequest](r); err != nil {
			return err
		}
	}
	admin, _ := auth.From(r.Context())
	order, err := s.reassign(r.Context(), orderID, admin.ID, req.Reason)
	if err != nil {
		return err
	}
	view, err := orders.ViewOf(order)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) reassign(ctx context.Context, orderID, adminID uuid.UUID, reason string) (db.Order, error) {
	var order db.Order
	var released *uuid.UUID
	err := s.store.WithTx(ctx, func(q *db.Queries) error {
		// With the order locked, the rider can't pick it up at the same moment.
		before, err := q.LockOrder(ctx, orderID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.ErrNotFound
		}
		if err != nil {
			return err
		}
		if before.Status != string(orders.Ready) {
			return apierr.ErrInvalidTransition.
				WithMessage("only a READY order can get another rider; this one is " + before.Status).
				WithDetails(map[string]any{"status": before.Status})
		}
		if released = before.RiderID; released != nil {
			// Lock order: orders, offers, riders.
			if _, err := q.ReleaseAcceptedOffer(ctx, orderID); err != nil {
				return err
			}
			if err := q.ReleaseSlot(ctx, *released); err != nil {
				return err
			}
			meta := map[string]any{"rider_id": *released}
			if reason != "" {
				meta["reason"] = reason
			}
			if err := orders.RecordEvent(ctx, q, orderID, "RIDER_RELEASED", orders.Actor{Role: auth.Admin, ID: &adminID}, meta); err != nil {
				return err
			}
		}
		order, err = q.RestartDispatch(ctx, orderID)
		return err
	})
	if err != nil {
		return order, err
	}
	if released != nil {
		s.riders.EndDelivery(ctx, *released, orderID)
		s.events.Released(ctx, orderID, order.UpdatedAt)
	}
	s.queue.Enqueue(ctx, orderID)
	return order, nil
}
