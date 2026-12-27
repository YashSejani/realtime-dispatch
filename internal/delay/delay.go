// Package delay decides why an order is late. The rules are fixed, so ops can trust
// the labels and count them. The AI only explains the result; it never picks one.
package delay

import (
	"time"

	"github.com/YashSejani/realtime-dispatch/internal/eta"
)

type Reason string

const (
	OnTime               Reason = "ON_TIME"
	PaymentPending       Reason = "PAYMENT_PENDING"
	KitchenDelay         Reason = "KITCHEN_DELAY"
	NoRiderAvailable     Reason = "NO_RIDER_AVAILABLE"
	RiderOffline         Reason = "RIDER_OFFLINE"
	RiderDelayedToPickup Reason = "RIDER_DELAYED_TO_PICKUP"
	SlowRoute            Reason = "SLOW_ROUTE"
	paymentPatience             = 2 * time.Minute
	dispatchPatience            = time.Minute
	offlineAfter                = time.Minute
	longestRideToPickup         = 10 * time.Minute
	settleIn                    = 2 * time.Minute // a rider needs a moment to set off
	slowKmh                     = 8
	atTheDoorMeters             = 100 // standing still here is normal
	kitchenTolerance            = 1.3
)

type Input struct {
	Status                                      string
	Paid, Assigned                              bool
	CreatedAt                                   time.Time
	AcceptedAt, ReadyAt, AssignedAt, PickedUpAt *time.Time
	PrepTime                                    time.Duration
	FailedSearches                              int32
	RiderSeen                                   *time.Time // last ping; nil if unknown
	Rider                                       *eta.Point
	SpeedKmh                                    *float64 // smoothed over about the last half minute
	Pickup, Drop                                eta.Point
	Now                                         time.Time
}

// Classify returns the first rule that matches.
func Classify(in Input) Reason {
	longer := func(since *time.Time, d time.Duration) bool { return since != nil && in.Now.Sub(*since) > d }
	switch {
	case in.Status == "PLACED" && !in.Paid && longer(&in.CreatedAt, paymentPatience):
		return PaymentPending
	case in.Status == "ACCEPTED" && longer(in.AcceptedAt, time.Duration(float64(in.PrepTime)*kitchenTolerance)):
		return KitchenDelay
	case in.Status == "READY" && !in.Assigned && (in.FailedSearches > 0 || longer(in.ReadyAt, dispatchPatience)):
		return NoRiderAvailable
	case (in.Status != "READY" && in.Status != "PICKED_UP") || !in.Assigned:
		return OnTime
	case in.RiderSeen == nil || longer(in.RiderSeen, offlineAfter):
		return RiderOffline
	case in.Status == "READY" && (eta.Ride(*in.Rider, in.Pickup, in.SpeedKmh) > longestRideToPickup ||
		(longer(in.AssignedAt, settleIn) && in.slow(in.Pickup))):
		return RiderDelayedToPickup
	case in.Status == "PICKED_UP" && longer(in.PickedUpAt, settleIn) && in.slow(in.Drop):
		return SlowRoute
	}
	return OnTime
}

func (in Input) slow(target eta.Point) bool {
	return in.SpeedKmh != nil && *in.SpeedKmh < slowKmh && eta.Meters(*in.Rider, target) > atTheDoorMeters
}
