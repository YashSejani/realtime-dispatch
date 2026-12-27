package delay

import (
	"testing"
	"time"

	"github.com/YashSejani/realtime-dispatch/internal/eta"
)

func TestClassify(t *testing.T) {
	now := time.UnixMilli(1_766_800_000_000)
	ago := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	at := func(km float64) *eta.Point { return &eta.Point{Lat: 12.97 + km/111.195, Lng: 77.59} }
	kmh := func(v float64) *float64 { return &v }
	const m = time.Minute

	// The restaurant is at 0 km, the customer at 3 km.
	placed := Input{Status: "PLACED", CreatedAt: *ago(3 * m)}
	accepted := Input{Status: "ACCEPTED", Paid: true, PrepTime: 10 * m, AcceptedAt: ago(12 * m)}
	ready := Input{Status: "READY", Paid: true, ReadyAt: ago(30 * time.Second)}
	toPickup := Input{Status: "READY", Paid: true, Assigned: true, ReadyAt: ago(9 * m), AssignedAt: ago(5 * m), RiderSeen: ago(0), Rider: at(-1), SpeedKmh: kmh(20)}
	toDrop := Input{Status: "PICKED_UP", Paid: true, Assigned: true, PickedUpAt: ago(5 * m), RiderSeen: ago(0), Rider: at(1), SpeedKmh: kmh(20)}

	for _, c := range []struct {
		name   string
		in     Input
		change func(*Input)
		want   Reason
	}{
		{"unpaid for 3 minutes", placed, func(*Input) {}, PaymentPending},
		{"unpaid for 1 minute", placed, func(i *Input) { i.CreatedAt = *ago(m) }, OnTime},
		{"12 minutes for a 10 minute meal", accepted, func(*Input) {}, OnTime},
		{"14 minutes for a 10 minute meal", accepted, func(i *Input) { i.AcceptedAt = ago(14 * m) }, KitchenDelay},
		{"just ready", ready, func(*Input) {}, OnTime},
		{"ready, and the first search failed", ready, func(i *Input) { i.FailedSearches = 1 }, NoRiderAvailable},
		{"ready for 2 minutes without a rider", ready, func(i *Input) { i.ReadyAt = ago(2 * m) }, NoRiderAvailable},
		{"rider on the way to the restaurant", toPickup, func(*Input) {}, OnTime},
		{"rider silent for 2 minutes", toPickup, func(i *Input) { i.RiderSeen = ago(2 * m) }, RiderOffline},
		{"rider never seen", toPickup, func(i *Input) { i.RiderSeen, i.Rider = nil, nil }, RiderOffline},
		{"rider 6 km from the restaurant", toPickup, func(i *Input) { i.Rider = at(-6) }, RiderDelayedToPickup},
		{"rider not moving", toPickup, func(i *Input) { i.SpeedKmh = kmh(1) }, RiderDelayedToPickup},
		{"rider not moving, but only just assigned", toPickup, func(i *Input) { i.SpeedKmh, i.AssignedAt = kmh(1), ago(m) }, OnTime},
		{"rider waiting at the counter", toPickup, func(i *Input) { i.SpeedKmh, i.Rider = kmh(0), at(0) }, OnTime},
		{"riding to the customer", toDrop, func(*Input) {}, OnTime},
		{"stuck in traffic", toDrop, func(i *Input) { i.SpeedKmh = kmh(4) }, SlowRoute},
		{"at the customer's door", toDrop, func(i *Input) { i.SpeedKmh, i.Rider = kmh(0), at(3) }, OnTime},
		{"rider offline with the food", toDrop, func(i *Input) { i.RiderSeen = ago(3 * m) }, RiderOffline},
		{"delivered", toDrop, func(i *Input) { i.Status = "DELIVERED" }, OnTime},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := c.in
			in.Now, in.Pickup, in.Drop = now, *at(0), *at(3)
			c.change(&in)
			if got := Classify(in); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}
