//go:build integration

package integration

import (
	"testing"
)

// The test server has no AI key, so these check the template answers and the rules around them.

func askSupport(t *testing.T, token string, body map[string]any) reply {
	t.Helper()
	return call(t, "POST", "/api/support/ask", token, body)
}

func TestSupportAnswersMatchTheOrder(t *testing.T) {
	w := newWorldWith(t, 1, 1)
	customer, rider := w.Customers[0].Token, w.Riders[0]
	askSupport(t, customer, map[string]any{"question": "where is my food?"}).want(t, 404, "NOT_FOUND") // no orders yet

	old := w.paidOrder(t)
	setStatus(t, old, admin(), "CANCELLED").want(t, 200, "")
	order := w.newOrder(t).str("id")
	matches := func(field string, body map[string]any) reply {
		t.Helper()
		a := askSupport(t, customer, body).want(t, 200, "")
		o := call(t, "GET", "/api/orders/"+a.str("order_id"), customer, nil)
		if a.str("status") != o.str("status") || a.str("answer") == "" || a.body["grounded"] != true || a.str("source") != "template" {
			t.Errorf("%s: %v", field, a.body)
		}
		eta, hasETA := a.body["eta_seconds"].(float64)
		real, hasReal := o.body["eta_seconds"].(float64)
		if hasETA != hasReal || eta-real > 2 || real-eta > 2 {
			t.Errorf("eta %v, the order says %v", a.body["eta_seconds"], o.body["eta_seconds"])
		}
		return a
	}
	if a := matches("question", map[string]any{"question": "where is my order?"}); a.str("order_id") != order {
		t.Error("must use the active order, not the cancelled one")
	}
	pay(t, "evt-support-"+order, order, 280).want(t, 200, "")
	matches("message", map[string]any{"message": "why is it late?"})
	setStatus(t, order, w.Restaurants[0].Token, "READY").want(t, 200, "")
	matches("query", map[string]any{"query": "eta?", "order_id": order})
	_, _, offer := w.waitForOffer(t, order)
	answerOffer(t, rider, offer, "accept").want(t, 200, "")
	setStatus(t, order, rider.Token, "PICKED_UP").want(t, 200, "")
	matches("on the way", map[string]any{"question": "?"})
	setStatus(t, order, rider.Token, "DELIVERED").want(t, 200, "")
	matches("delivered", map[string]any{"question": "?"})
	if a := askSupport(t, customer, map[string]any{"question": "?", "order_id": old}).want(t, 200, ""); a.str("status") != "CANCELLED" {
		t.Errorf("asked about the old order, got %v", a.body)
	}
}

func TestSupportIsPrivate(t *testing.T) {
	w := newWorld(t)
	order := w.paidOrder(t)
	q := map[string]any{"question": "where?", "order_id": order}
	askSupport(t, w.Customers[1].Token, q).want(t, 404, "NOT_FOUND")
	askSupport(t, w.Riders[0].Token, q).want(t, 403, "FORBIDDEN")
	askSupport(t, "", q).want(t, 401, "UNAUTHENTICATED")
	askSupport(t, admin(), q).want(t, 200, "")
	askSupport(t, admin(), map[string]any{"question": "where?"}).want(t, 400, "VALIDATION_FAILED")
	askSupport(t, w.Customers[0].Token, map[string]any{"order_id": order}).want(t, 400, "VALIDATION_FAILED")
	askSupport(t, w.Customers[0].Token, map[string]any{"question": "?", "order_id": "x"}).want(t, 400, "VALIDATION_FAILED")
}

func TestDelayReasons(t *testing.T) {
	w := newWorldWith(t, 0, 1)
	order, customer := w.paidOrder(t), w.Customers[0].Token
	reasonOf := func() any { return call(t, "GET", "/api/orders/"+order, customer, nil).body["delay_reason"] }
	if r := reasonOf(); r != nil {
		t.Errorf("a new order is late: %v", r)
	}
	exec(t, "UPDATE orders SET accepted_at = now() - interval '2 hours' WHERE id = $1", order)
	if r := reasonOf(); r != "KITCHEN_DELAY" {
		t.Errorf("got %v", r)
	}
	ops := func() (found any) {
		t.Helper()
		r := call(t, "GET", "/api/admin/delays", admin(), nil).want(t, 200, "")
		for _, o := range r.body["orders"].([]any) {
			if m := o.(map[string]any); m["order_id"] == order {
				found = m["delay_reason"]
			}
		}
		if found != nil && r.body["counts"].(map[string]any)[found.(string)] == nil {
			t.Error("listed, but not counted")
		}
		return found
	}
	if r := ops(); r != "KITCHEN_DELAY" {
		t.Errorf("ops see %v", r)
	}
	if n := count(t, "SELECT count(*) FROM orders WHERE id = $1 AND delay_reason = 'KITCHEN_DELAY'", order); n != 1 {
		t.Error("the reason was not stored for lists")
	}
	exec(t, "UPDATE orders SET accepted_at = now() WHERE id = $1", order)
	if ops() != nil || count(t, "SELECT count(*) FROM orders WHERE id = $1 AND delay_reason IS NULL", order) != 1 {
		t.Error("the reason must disappear once the order is on time")
	}
	call(t, "GET", "/api/admin/delays", customer, nil).want(t, 403, "FORBIDDEN")
}
