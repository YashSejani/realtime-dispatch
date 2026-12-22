package orders

import (
	"errors"
	"testing"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
)

// allowed repeats the rules from ARCHITECTURE.md by hand. Comparing against a
// second copy means an accidental edit to the transition table fails here.
var allowed = map[string]bool{
	"system PLACED ACCEPTED":        true,
	"restaurant PLACED ACCEPTED":    true,
	"admin PLACED ACCEPTED":         true,
	"restaurant ACCEPTED READY":     true,
	"admin ACCEPTED READY":          true,
	"rider READY PICKED_UP":         true,
	"rider PICKED_UP DELIVERED":     true,
	"customer PLACED CANCELLED":     true,
	"restaurant PLACED CANCELLED":   true,
	"admin PLACED CANCELLED":        true,
	"restaurant ACCEPTED CANCELLED": true,
	"admin ACCEPTED CANCELLED":      true,
	"admin READY CANCELLED":         true,
	"admin PICKED_UP CANCELLED":     true,
}

func TestEveryTransitionForEveryRole(t *testing.T) {
	// Statuses each role may ask for at all; anything else is 403.
	canAskFor := map[auth.Role]map[Status]bool{}
	roles := []auth.Role{auth.Customer, auth.Restaurant, auth.Rider, auth.Admin, systemRole}
	for _, role := range roles {
		canAskFor[role] = map[Status]bool{}
		for _, from := range allStatuses {
			for _, to := range allStatuses {
				if allowed[string(role)+" "+string(from)+" "+string(to)] {
					canAskFor[role][to] = true
				}
			}
		}
	}

	for _, role := range roles {
		for _, from := range allStatuses {
			for _, to := range allStatuses {
				name := string(role) + " " + string(from) + " " + string(to)
				noop, err := authorize(from, to, role)
				switch {
				case allowed[name]:
					if err != nil || noop {
						t.Errorf("%s: should be allowed, got noop=%v err=%v", name, noop, err)
					}
				case to == Placed: // no one can move an order back to PLACED
					if !errors.Is(err, apierr.ErrInvalidTransition) {
						t.Errorf("%s: want 409, got %v", name, err)
					}
				case !canAskFor[role][to]:
					if !errors.Is(err, apierr.ErrForbidden) {
						t.Errorf("%s: want 403, got %v", name, err)
					}
				case from == to:
					if err != nil || !noop {
						t.Errorf("%s: a repeat should be a no-op, got noop=%v err=%v", name, noop, err)
					}
				default:
					if !errors.Is(err, apierr.ErrInvalidTransition) {
						t.Errorf("%s: want 409, got %v", name, err)
					}
				}
			}
		}
	}
}

func TestHashIgnoresNothingThatMatters(t *testing.T) {
	two, three := int64(2), int64(3)
	a := createRequest{RestaurantID: "r", Items: []itemRequest{{Name: "x", Qty: &two}}}
	b := createRequest{RestaurantID: "r", Items: []itemRequest{{Name: "x", Qty: &three}}}
	ha, _ := a.hash()
	again, _ := a.hash()
	hb, _ := b.hash()
	if ha != again || ha == hb {
		t.Fatalf("same request %v, different quantity %v", ha == again, ha != hb)
	}
}
