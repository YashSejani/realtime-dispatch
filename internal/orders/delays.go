package orders

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/delay"
	"github.com/YashSejani/realtime-dispatch/internal/eta"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

func classify(o db.Order, r db.Restaurant, fix *riders.Fix, now time.Time) delay.Reason {
	in := delay.Input{
		Status: o.Status, Paid: o.PaymentStatus == Paid, Assigned: o.RiderID != nil,
		CreatedAt: o.CreatedAt, AcceptedAt: o.AcceptedAt, ReadyAt: o.ReadyAt, AssignedAt: o.AssignedAt, PickedUpAt: o.PickedUpAt,
		PrepTime: time.Duration(r.AvgPrepSecs) * time.Second, FailedSearches: o.DispatchAttempts,
		Pickup: eta.Point{Lat: r.Lat, Lng: r.Lng}, Drop: eta.Point{Lat: o.DropLat, Lng: o.DropLng}, Now: now,
	}
	if fix != nil {
		in.RiderSeen, in.Rider, in.SpeedKmh = &fix.At, &eta.Point{Lat: fix.Lat, Lng: fix.Lng}, fix.SpeedKmh
	}
	return delay.Classify(in)
}

type delayedOrder struct {
	OrderID      uuid.UUID    `json:"order_id"`
	Status       string       `json:"status"`
	DelayReason  delay.Reason `json:"delay_reason"`
	RestaurantID uuid.UUID    `json:"restaurant_id"`
	RiderID      *uuid.UUID   `json:"rider_id"`
	CreatedAt    time.Time    `json:"created_at"`
}

// RefreshDelays classifies every active order and saves the reasons that changed.
func (s *Service) RefreshDelays(ctx context.Context) (counts map[delay.Reason]int, late []delayedOrder, err error) {
	rows, err := s.store.ListActiveOrders(ctx)
	if err != nil {
		return nil, nil, err
	}
	counts, late = map[delay.Reason]int{}, []delayedOrder{}
	var changed db.SaveDelayReasonsParams
	for _, row := range rows {
		o := row.Order
		var fix *riders.Fix
		if o.RiderID != nil {
			if fix, _, err = s.riders.LastFix(ctx, *o.RiderID, o.ID); err != nil {
				return nil, nil, err // without Redis every rider would look offline
			}
		}
		reason := classify(o, row.Restaurant, fix, time.Now())
		counts[reason]++
		stored := ""
		if reason != delay.OnTime {
			stored = string(reason)
			late = append(late, delayedOrder{OrderID: o.ID, Status: o.Status, DelayReason: reason,
				RestaurantID: o.RestaurantID, RiderID: o.RiderID, CreatedAt: o.CreatedAt})
		}
		if (o.DelayReason == nil && stored != "") || (o.DelayReason != nil && *o.DelayReason != stored) {
			changed.Ids = append(changed.Ids, o.ID)
			changed.Statuses = append(changed.Statuses, o.Status)
			changed.Reasons = append(changed.Reasons, stored)
		}
	}
	if len(changed.Ids) > 0 {
		err = s.store.SaveDelayReasons(ctx, changed)
	}
	return counts, late, err
}

// RunDelays keeps the stored reasons fresh, for lists. It works only for a while after
// the last change, so an idle system lets Postgres sleep. A single order and the ops
// page don't depend on it: they are classified when somebody asks.
func (s *Service) RunDelays(ctx context.Context) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			busy, err := s.events.RecentChanges(ctx)
			if err == nil && busy {
				_, _, err = s.RefreshDelays(ctx)
			}
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "delay classifier failed", "err", err)
			}
		}
	}
}

// Delays shows ops which orders are late now, and why.
func (s *Service) Delays(w http.ResponseWriter, r *http.Request) error {
	counts, late, err := s.RefreshDelays(r.Context())
	if err != nil {
		return err
	}
	h, err := s.store.DelayHistory(r.Context())
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"counts": counts, "orders": late,
		"last_24h": map[string]int64{"orders": h.Orders, "delivered": h.Delivered, "KITCHEN_DELAY": h.KitchenDelay,
			"NO_RIDER_AVAILABLE": h.NoRiderAvailable, "RIDER_DELAYED_TO_PICKUP": h.RiderDelayedToPickup},
	})
}
