package orders

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/delay"
	"github.com/YashSejani/realtime-dispatch/internal/eta"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

// Progress is where an order is right now. ETASeconds is nil when there is nothing to
// estimate: before the payment, and after the end.
type Progress struct {
	Order      db.Order
	Rider      *riders.Fix // nil without a rider, or if they never sent a position
	ETASeconds *int64
	ETAAt      *time.Time
	Phase      eta.Phase
	// DelayReason is worked out now, so it can be fresher than Order.DelayReason.
	DelayReason delay.Reason
}

func (p Progress) Finished() bool {
	return p.Order.Status == string(Delivered) || p.Order.Status == string(Cancelled)
}

// Progress returns the order with its position and arrival time, if this user may see it.
func (s *Service) Progress(ctx context.Context, id uuid.UUID, p auth.Principal) (Progress, error) {
	order, err := s.get(ctx, id, p)
	if err != nil {
		return Progress{}, err
	}
	return s.progressOf(ctx, order), nil
}

// progressOf never fails: an order without an arrival time is better than no order.
func (s *Service) progressOf(ctx context.Context, o db.Order) Progress {
	out := Progress{Order: o, DelayReason: delay.OnTime}
	if o.DelayReason != nil {
		out.DelayReason = delay.Reason(*o.DelayReason)
	}
	if out.Finished() {
		return out
	}
	restaurant, err := s.store.GetRestaurant(ctx, o.RestaurantID)
	if err != nil {
		slog.WarnContext(ctx, "no eta", "order_id", o.ID, "err", err)
		return out
	}
	now := time.Now()
	if o.Status == string(Placed) {
		out.DelayReason = classify(o, restaurant, nil, now)
		return out // no arrival time before the payment
	}
	in := eta.Input{
		Pickup: eta.Point{Lat: restaurant.Lat, Lng: restaurant.Lng}, Drop: eta.Point{Lat: o.DropLat, Lng: o.DropLng},
		Assigned: o.RiderID != nil, PickedUp: o.Status == string(PickedUp),
	}
	if o.Status == string(Accepted) && o.AcceptedAt != nil {
		in.PrepLeft = o.AcceptedAt.Add(time.Duration(restaurant.AvgPrepSecs) * time.Second).Sub(now)
	}
	var shown time.Time
	if o.RiderID != nil {
		if out.Rider, shown, err = s.riders.LastFix(ctx, *o.RiderID, o.ID); err != nil {
			slog.WarnContext(ctx, "rider position not available", "order_id", o.ID, "err", err)
		}
	}
	if err == nil { // without Redis every rider would look offline
		out.DelayReason = classify(o, restaurant, out.Rider, now)
	}
	if out.Rider != nil {
		in.Rider, in.SpeedKmh = &eta.Point{Lat: out.Rider.Lat, Lng: out.Rider.Lng}, out.Rider.SpeedKmh
	}
	left, phase := eta.Estimate(in)
	at := eta.Arrival(now, left, shown)
	seconds := eta.SecondsUntil(at, now)
	out.ETAAt, out.ETASeconds, out.Phase = &at, &seconds, phase
	return out
}
