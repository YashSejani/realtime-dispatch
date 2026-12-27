package eta

import (
	"math"
	"testing"
	"time"
)

func kmh(v float64) *float64 { return &v }

// north returns a point that many kilometres north of the restaurant.
func north(km float64) Point { return Point{Lat: 12.97 + km/111.195, Lng: 77.59} }

func TestEstimate(t *testing.T) {
	// The customer lives 3 km away: 3.9 km by road, 13 minutes at 18 km/h.
	base := Input{Pickup: north(0), Drop: north(3)}
	with := func(change func(*Input)) Input { in := base; change(&in); return in }
	rider := func(km float64) *Point { p := north(km); return &p }

	for _, c := range []struct {
		name    string
		in      Input
		minutes float64
		phase   Phase
	}{
		{"cooking for 10 more minutes", with(func(i *Input) { i.PrepLeft = 10 * time.Minute }), 10 + 5 + 13, Preparing},
		{"kitchen is late", with(func(i *Input) { i.PrepLeft = -time.Hour }), 5 + 13, Preparing},
		{"rider 1.5 km from the restaurant", with(func(i *Input) { i.Assigned, i.Rider = true, rider(-1.5) }), 6.5 + 2 + 13, ToRestaurant},
		{"rider without a position", with(func(i *Input) { i.Assigned = true }), 5 + 13, ToRestaurant},
		{"halfway", with(func(i *Input) { i.Assigned, i.PickedUp, i.Rider = true, true, rider(1.5) }), 6.5, ToCustomer},
		{"at the door", with(func(i *Input) { i.Assigned, i.PickedUp, i.Rider = true, true, rider(3) }), 0, ToCustomer},
		{"red light counts as 8 km/h", with(func(i *Input) { i.PickedUp, i.Rider, i.SpeedKmh = true, rider(0), kmh(0) }), 29.25, ToCustomer},
		{"never faster than 35 km/h", with(func(i *Input) { i.PickedUp, i.Rider, i.SpeedKmh = true, rider(0), kmh(140) }), 6.686, ToCustomer},
	} {
		t.Run(c.name, func(t *testing.T) {
			left, phase := Estimate(c.in)
			if math.Abs(left.Minutes()-c.minutes) > 0.05 || phase != c.phase {
				t.Errorf("got %.2f min %s, want %.2f %s", left.Minutes(), phase, c.minutes, c.phase)
			}
		})
	}
}

func TestEstimateFallsAsTheRiderComesCloser(t *testing.T) {
	last := time.Hour * 24
	check := func(in Input) {
		left, _ := Estimate(in)
		if left >= last || left < 0 {
			t.Fatalf("%v after %v", left, last)
		}
		last = left
	}
	for km := -2.0; km < 0; km += 0.25 {
		p := north(km)
		check(Input{Pickup: north(0), Drop: north(3), Assigned: true, Rider: &p})
	}
	for km := 0.0; km <= 3; km += 0.25 {
		p := north(km)
		check(Input{Pickup: north(0), Drop: north(3), Assigned: true, PickedUp: true, Rider: &p})
	}
}

func TestArrivalIgnoresSmallChanges(t *testing.T) {
	now := time.UnixMilli(1_766_800_000_000)
	shown := now.Add(10 * time.Minute)
	if got := Arrival(now, 10*time.Minute+29*time.Second, shown); got != shown {
		t.Error("29 seconds must not move the arrival time")
	}
	if got := Arrival(now, 11*time.Minute, shown); got != now.Add(11*time.Minute) {
		t.Error("a minute must move it")
	}
	if got := Arrival(now, time.Minute, time.Time{}); got != now.Add(time.Minute) {
		t.Error("the first estimate is taken as it is")
	}
	if SecondsUntil(now.Add(-time.Minute), now) != 0 {
		t.Error("must not be negative")
	}
}
