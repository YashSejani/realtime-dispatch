//go:build integration

package integration

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAdminAddsARestaurantAndARider(t *testing.T) {
	at := newWorldWith(t, 0, 1).At
	mail := func(who string) string { return who + "-" + uuid.NewString()[:8] + "@example.com" }
	post := func(path, token string, body map[string]any) reply { return call(t, "POST", path, token, body) }
	login := func(email, password string) reply {
		return post("/api/auth/login", "", map[string]any{"email": email, "password": password})
	}

	kitchenMail := mail("Kitchen") // saved in lower case
	kitchen := post("/api/admin/restaurants", admin(), map[string]any{"email": kitchenMail, "name": "Tandoor", "lat": at.Lat, "lng": at.Lng,
		"menu": []map[string]any{{"name": "Naan", "price": 40.5}}}).want(t, 201, "")
	if kitchen.str("password") == "" || login(kitchenMail, kitchen.str("password")).want(t, 200, "").str("role") != "restaurant" {
		t.Error("the generated password must work")
	}
	riderMail := mail("rider")
	rider := post("/api/admin/riders", admin(), map[string]any{"email": riderMail, "name": "Ravi", "capacity": 3, "password": "chosen-password"}).want(t, 201, "")
	if _, shown := rider.body["password"]; shown {
		t.Error("a chosen password must not be sent back")
	}
	login(riderMail, "chosen-password").want(t, 200, "")
	wantOnline(t, rider.str("id"), false)

	// They work like everyone else: a whole delivery with the new accounts.
	customer := newWorldWith(t, 0, 1).Customers[0].Token
	o := call(t, "POST", "/api/orders", customer, map[string]any{"restaurant_id": kitchen.str("id"), "drop": at}, "Idempotency-Key", "x").want(t, 201, "")
	pay(t, uuid.NewString(), o.str("id"), o.body["total"]).want(t, 200, "")
	r := actor{rider.str("id"), rider.str("token")}
	ping(t, r, at).want(t, 204, "")
	setStatus(t, o.str("id"), kitchen.str("token"), "READY").want(t, 200, "")
	eventually(t, "the new rider is asked", func() bool { return offersOf(t, r)[o.str("id")] != "" })

	post("/api/admin/riders", admin(), map[string]any{"email": riderMail, "name": "Again"}).want(t, 409, "EMAIL_TAKEN")
	bad := post("/api/admin/restaurants", admin(), map[string]any{"email": "x", "password": "short", "lat": 91}).want(t, 400, "VALIDATION_FAILED")
	details := bad.body["error"].(map[string]any)["details"].(map[string]any)
	for _, f := range []string{"email", "password", "name", "lat", "lng"} {
		if details[f] == nil {
			t.Errorf("no message for %q: %v", f, details)
		}
	}
	post("/api/admin/riders", customer, map[string]any{}).want(t, 403, "FORBIDDEN")
	post("/api/admin/restaurants", kitchen.str("token"), map[string]any{}).want(t, 403, "FORBIDDEN")
	// Nobody can register as anything but a customer.
	sneaky := post("/api/auth/register", "", map[string]any{"email": mail("sneaky"), "password": "long-enough", "name": "S", "lat": 1, "lng": 1, "role": "admin"}).want(t, 201, "")
	if sneaky.str("role") != "customer" {
		t.Errorf("registered as %s", sneaky.str("role"))
	}
}

func reassign(t *testing.T, order string) reply {
	t.Helper()
	return call(t, "POST", "/api/admin/orders/"+order+"/reassign", admin(), map[string]string{"reason": "rider doesn't answer"})
}

func TestReassignGivesTheOrderToSomeoneElse(t *testing.T) {
	w := newWorld(t)
	order := w.readyOrder(t)
	first, second, offer := w.waitForOffer(t, order)
	answerOffer(t, first, offer, "accept").want(t, 200, "")
	_, events := track(t, order, w.Customers[0].Token)
	next(t, events, "snapshot")
	// Long ago: past the 15 minutes of searching, and past the 3 minutes before a rider may be asked again.
	exec(t, "UPDATE orders SET ready_at = now() - interval '20 minutes' WHERE id = $1", order)
	exec(t, "UPDATE offers SET created_at = now() - interval '20 minutes' WHERE id = $1", offer)

	if o := reassign(t, order).want(t, 200, ""); o.body["rider_id"] != nil || o.str("status") != "READY" {
		t.Errorf("after reassign: %v", o.body)
	}
	next(t, events, "released")
	rider, _, offer2 := w.waitForOffer(t, order)
	if rider.ID != second.ID {
		t.Fatal("the released rider was asked again")
	}
	if load(t, first) != 0 {
		t.Error("the first rider's slot is still taken")
	}
	setStatus(t, order, first.Token, "PICKED_UP").want(t, 404, "NOT_FOUND")
	answerOffer(t, first, offer, "accept").want(t, 409, "OFFER_NOT_PENDING")
	answerOffer(t, second, offer2, "accept").want(t, 200, "")
	checkInvariants(t)

	setStatus(t, order, second.Token, "PICKED_UP").want(t, 200, "")
	reassign(t, order).want(t, 409, "INVALID_TRANSITION") // the food is with the rider now
	reassign(t, uuid.NewString()).want(t, 404, "NOT_FOUND")
	call(t, "POST", "/api/admin/orders/"+order+"/reassign", second.Token, nil).want(t, 403, "FORBIDDEN")
}

func TestReassignRevivesAnOrderThatWasGivenUp(t *testing.T) {
	w := newWorldWith(t, 0, 1)
	order := w.readyOrder(t)
	exec(t, "UPDATE orders SET ready_at = now() - interval '1 hour' WHERE id = $1", order)
	rider := newWorldWith(t, 1, 1).Riders[0]
	ping(t, rider, w.At).want(t, 204, "")
	call(t, "POST", "/api/admin/orders/"+order+"/reassign", admin(), nil).want(t, 200, "") // no body is fine
	eventually(t, "the order is offered again", func() bool { return offersOf(t, rider)[order] != "" })
	reassign(t, order).want(t, 200, "") // while someone is being asked: nothing changes
	if len(offersOf(t, rider)) != 1 {
		t.Error("the open offer was lost")
	}
	checkInvariants(t)
}

func TestReassignRacingThePickup(t *testing.T) {
	w := newWorldWith(t, 1, 5)
	rider, picked := w.Riders[0], 0
	const rounds = 40
	for n := range rounds {
		order := w.readyOrder(t)
		_, _, offer := w.waitForOffer(t, order)
		answerOffer(t, rider, offer, "accept").want(t, 200, "")
		replies := inParallel(2, func(i int) reply {
			if i == 0 {
				time.Sleep(time.Duration(n%8) * 500 * time.Microsecond) // so that each side wins sometimes
				return reassign(t, order)
			}
			return setStatus(t, order, rider.Token, "PICKED_UP")
		})
		if (replies[0].status == 200) == (replies[1].status == 200) {
			t.Fatalf("exactly one must win: reassign %d, pickup %d", replies[0].status, replies[1].status)
		}
		if replies[1].status == 200 {
			picked++
		}
		checkInvariants(t)
		setStatus(t, order, admin(), "CANCELLED").want(t, 200, "")
	}
	t.Logf("the pickup won %d of %d times", picked, rounds)
	if picked == 0 || picked == rounds {
		t.Error("the race always ended the same way, so it tested nothing")
	}
}
