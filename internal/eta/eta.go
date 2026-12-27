// Package eta estimates when an order arrives. It's plain maths: no database, no
// Redis, no clock of its own.
package eta

import (
	"time"

	"github.com/YashSejani/realtime-dispatch/internal/geo"
)

const (
	// Roads are not straight lines; in cities a trip is about 30% longer.
	roadFactor = 1.3
	// The measured speed is only trusted within a normal range for city traffic. The
	// lower limit matters at a red light: speed 0 would mean "never".
	minKmh, maxKmh, defaultKmh = 8, 35, 18
	// Parking, finding the counter and getting the bag.
	handover = 2 * time.Minute
	// Without a rider yet: finding one, their ride to the restaurant, and the handover.
	typicalPickup = 5 * time.Minute
	// Smaller changes are noise, and a jumping arrival time looks broken.
	jitter = 30 * time.Second
)

type Phase string

const (
	Preparing    Phase = "PREPARING"
	ToRestaurant Phase = "TO_RESTAURANT"
	ToCustomer   Phase = "TO_CUSTOMER"
)

type Point struct{ Lat, Lng float64 }

type Input struct {
	Pickup, Drop Point
	PrepLeft     time.Duration // until the food is ready; 0 once it is
	Assigned     bool
	PickedUp     bool
	Rider        *Point   // nil if there is no rider or no position yet
	SpeedKmh     *float64 // smoothed; nil if not known yet
}

// Estimate returns the time left until the food arrives.
func Estimate(in Input) (time.Duration, Phase) {
	trip := Ride(in.Pickup, in.Drop, in.SpeedKmh)
	switch {
	case in.PickedUp && in.Rider != nil:
		return Ride(*in.Rider, in.Drop, in.SpeedKmh), ToCustomer
	case in.PickedUp:
		return trip, ToCustomer
	case in.Assigned && in.Rider != nil:
		return Ride(*in.Rider, in.Pickup, in.SpeedKmh) + handover + trip, ToRestaurant
	case in.Assigned:
		return typicalPickup + trip, ToRestaurant
	default:
		return max(0, in.PrepLeft) + typicalPickup + trip, Preparing
	}
}

// Ride is how long a trip by road takes.
func Ride(from, to Point, kmh *float64) time.Duration {
	v := float64(defaultKmh)
	if kmh != nil {
		v = min(maxKmh, max(minKmh, *kmh))
	}
	return time.Duration(Meters(from, to) * roadFactor / (v / 3.6) * float64(time.Second))
}

// Meters is the straight-line distance.
func Meters(a, b Point) float64 { return geo.DistanceMeters(a.Lat, a.Lng, b.Lat, b.Lng) }

// Arrival turns the time left into a clock time. If that is close to the arrival
// time we showed before, it stays the same, so the customer sees a calm countdown.
func Arrival(now time.Time, left time.Duration, previous time.Time) time.Time {
	at := now.Add(left)
	if !previous.IsZero() && at.Sub(previous).Abs() < jitter {
		return previous
	}
	return at
}

// SecondsUntil is never negative: a rider who is a little late is "arriving now".
func SecondsUntil(at, now time.Time) int64 { return max(0, int64(at.Sub(now).Seconds())) }
