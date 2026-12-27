package support

import (
	"fmt"

	"github.com/YashSejani/realtime-dispatch/internal/delay"
	"github.com/YashSejani/realtime-dispatch/internal/orders"
)

func meaning(f facts) string {
	switch f.status {
	case orders.Placed:
		return "We have your order and are waiting for the payment."
	case orders.Accepted:
		return "Your payment arrived and the restaurant is preparing your food."
	case orders.Ready:
		if f.hasRider {
			return "Your food is ready and a rider is on the way to the restaurant to collect it."
		}
		return "Your food is ready and we are looking for a rider."
	case orders.PickedUp:
		return "Your rider has the food and is on the way to you."
	case orders.Delivered:
		return "Your order has been delivered."
	default:
		if f.payment == orders.RefundPending {
			return "Your order was cancelled and a refund is pending."
		}
		return "Your order was cancelled."
	}
}

var whyLate = map[delay.Reason]string{
	delay.OnTime:               "",
	delay.PaymentPending:       "The payment hasn't reached us yet.",
	delay.KitchenDelay:         "The restaurant is taking longer than usual.",
	delay.NoRiderAvailable:     "All riders nearby are busy, so finding one is taking longer.",
	delay.RiderOffline:         "We've lost contact with the rider's phone for the moment.",
	delay.RiderDelayedToPickup: "The rider needs longer than usual to reach the restaurant.",
	delay.SlowRoute:            "The rider is moving slowly, probably because of traffic.",
}

// template answers without any AI. It's built from the same facts, so it's always right,
// just less conversational.
func template(f facts) string {
	text := meaning(f)
	if why := whyLate[f.reason]; why != "" {
		text += " " + why
	}
	if m := f.etaMinutes(); m != nil {
		unit := "minutes"
		if *m == 1 {
			unit = "minute"
		}
		text += fmt.Sprintf(" It should arrive in about %d %s.", *m, unit)
	}
	return text
}
