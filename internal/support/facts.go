package support

import (
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/delay"
	"github.com/YashSejani/realtime-dispatch/internal/orders"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

// facts is everything true about the order at the moment of the question. All tools
// and the template read from it, so they can't contradict each other.
type facts struct {
	orderID    uuid.UUID
	status     orders.Status
	payment    string
	hasRider   bool
	rider      *location
	etaSeconds *int64
	etaAt      *time.Time
	reason     delay.Reason
	timeline   []map[string]any
}

type location struct {
	lat, lng float64
	at       time.Time
}

func factsOf(p orders.Progress, events []db.ListOrderEventsRow) facts {
	f := facts{orderID: p.Order.ID, status: orders.Status(p.Order.Status), payment: p.Order.PaymentStatus,
		hasRider: p.Order.RiderID != nil, etaSeconds: p.ETASeconds, etaAt: p.ETAAt, reason: p.DelayReason,
		timeline: []map[string]any{}}
	if p.Rider != nil {
		f.rider = &location{lat: p.Rider.Lat, lng: p.Rider.Lng, at: p.Rider.At}
	}
	for _, e := range events {
		what := e.Type
		if e.ToStatus != nil {
			what = *e.ToStatus
		}
		f.timeline = append(f.timeline, map[string]any{"event": what, "at": e.At})
	}
	return f
}

// etaMinutes is nil if there is no arrival time.
func (f facts) etaMinutes() *int {
	if f.etaSeconds == nil {
		return nil
	}
	m := max(1, int(math.Round(float64(*f.etaSeconds)/60)))
	return &m
}

const statusTool = "get_order_status"

type tool struct {
	name, description string
	run               func(facts) map[string]any
}

// tools take no arguments. In particular no order id: the server has already checked
// that this order belongs to the user, and the model can't ask about another one.
var tools = []tool{
	{statusTool, "Current status of the order and its payment, and whether a rider is assigned.", func(f facts) map[string]any {
		return map[string]any{"status": f.status, "meaning": meaning(f), "payment_status": f.payment, "rider_assigned": f.hasRider}
	}},
	{"get_order_timeline", "What happened to the order so far, with times.", func(f facts) map[string]any {
		return map[string]any{"events": f.timeline}
	}},
	{"get_rider_location", "Last known position of the rider.", func(f facts) map[string]any {
		if f.rider == nil {
			return map[string]any{"known": false}
		}
		return map[string]any{"known": true, "lat": f.rider.lat, "lng": f.rider.lng, "at": f.rider.at}
	}},
	{"get_eta", "Minutes until the order arrives. Null if it can't be estimated.", func(f facts) map[string]any {
		return map[string]any{"eta_minutes": f.etaMinutes()}
	}},
	{"classify_delay", "Whether the order is late, and why.", func(f facts) map[string]any {
		return map[string]any{"delay_reason": f.reason, "meaning": whyLate[f.reason]}
	}},
}

func runTool(name string, f facts) (map[string]any, bool) {
	for _, t := range tools {
		if t.name == name {
			return t.run(f), true
		}
	}
	return map[string]any{"error": "unknown tool"}, false
}
