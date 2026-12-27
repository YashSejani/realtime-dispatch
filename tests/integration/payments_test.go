//go:build integration

package integration

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/payments"
)

func TestSameWebhookSentAtOncePaysOnce(t *testing.T) {
	w := newWorld(t)
	id, event := w.newOrder(t).str("id"), uuid.NewString()
	applied := 0
	for _, r := range inParallel(10, func(int) reply { return pay(t, event, id, 280) }) {
		if r.status == 200 {
			applied++
		} else {
			r.want(t, 409, "DUPLICATE_EVENT")
		}
	}
	if applied != 1 {
		t.Errorf("applied %d times", applied)
	}
	if n := count(t, "SELECT count(*) FROM order_events WHERE order_id = $1 AND to_status = 'ACCEPTED'", id); n != 1 {
		t.Errorf("%d ACCEPTED events", n)
	}
	if n := count(t, "SELECT count(*) FROM payment_events WHERE order_id = $1", id); n != 1 {
		t.Errorf("%d payment events", n)
	}
}

func TestReplayChangesNothing(t *testing.T) {
	w := newWorld(t)
	id, event := w.newOrder(t).str("id"), uuid.NewString()
	pay(t, event, id, 280).want(t, 200, "")
	get := func() string {
		order := call(t, "GET", "/api/orders/"+id, w.Customers[0].Token, nil).want(t, 200, "").body
		delete(order, "eta_seconds") // counts down by itself
		b, _ := json.Marshal(order)
		return string(b)
	}
	before := get()
	pay(t, event, id, 280).want(t, 409, "DUPLICATE_EVENT")
	// Also when the replay pretends to be about another order: the event id is used up.
	other := w.newOrder(t).str("id")
	pay(t, event, other, 280).want(t, 409, "DUPLICATE_EVENT")
	if s := call(t, "GET", "/api/orders/"+other, w.Customers[0].Token, nil).str("payment_status"); s != "PENDING" {
		t.Errorf("a used event paid another order: %s", s)
	}
	if after := get(); after != before {
		t.Errorf("order changed:\n%s\n%s", before, after)
	}
}

func TestForgedWebhooksChangeNothing(t *testing.T) {
	w := newWorld(t)
	id := w.newOrder(t).str("id")
	body, _ := json.Marshal(map[string]any{
		"id": "evt_forged", "type": "payment.succeeded", "data": map[string]any{"order_id": id, "amount": 280},
	})
	send := func(signature string) reply {
		return call(t, "POST", "/api/payments/webhook", "", body, "X-Signature", signature)
	}
	send(payments.Sign("wrong-secret", time.Now(), body)).want(t, 401, "INVALID_SIGNATURE")
	send(payments.Sign(webhookSecret, time.Now().Add(-10*time.Minute), body)).want(t, 401, "STALE_SIGNATURE")
	send("").want(t, 400, "BAD_SIGNATURE_HEADER")
	if n := count(t, "SELECT count(*) FROM orders WHERE id = $1 AND status = 'PLACED' AND payment_status = 'PENDING'", id); n != 1 {
		t.Error("a forged webhook changed the order")
	}
	if n := count(t, "SELECT count(*) FROM payment_events WHERE order_id = $1", id); n != 0 {
		t.Error("a forged webhook was recorded")
	}
}

func TestPaymentEdgeCases(t *testing.T) {
	w := newWorld(t)
	t.Run("wrong amount leaves the order payable", func(t *testing.T) {
		id := w.newOrder(t).str("id")
		pay(t, uuid.NewString(), id, 279.99).want(t, 422, "AMOUNT_MISMATCH")
		pay(t, uuid.NewString(), id, 280).want(t, 200, "")
	})
	t.Run("unknown order", func(t *testing.T) {
		pay(t, uuid.NewString(), uuid.NewString(), 280).want(t, 404, "NOT_FOUND")
	})
	t.Run("payment after cancellation is refunded", func(t *testing.T) {
		id := w.newOrder(t).str("id")
		setStatus(t, id, w.Customers[0].Token, "CANCELLED").want(t, 200, "")
		order := pay(t, uuid.NewString(), id, 280).want(t, 200, "").body["order"].(map[string]any)
		if order["status"] != "CANCELLED" || order["payment_status"] != "REFUND_PENDING" {
			t.Fatalf("got %v %v", order["status"], order["payment_status"])
		}
	})
	t.Run("other event types are acknowledged", func(t *testing.T) {
		body := []byte(`{"id":"evt_x","type":"payment.created","data":{}}`)
		call(t, "POST", "/api/payments/webhook", "", body, "X-Signature", payments.Sign(webhookSecret, time.Now(), body)).want(t, 200, "")
	})
}

// Whichever comes first, the money is never lost: a cancelled order that was paid
// always ends up waiting for a refund.
func TestPaymentRacingCancellation(t *testing.T) {
	w := newWorld(t)
	for range 15 {
		id := w.newOrder(t).str("id")
		inParallel(2, func(i int) reply {
			if i == 0 {
				return pay(t, uuid.NewString(), id, 280)
			}
			return setStatus(t, id, w.Customers[0].Token, "CANCELLED")
		})
		o := call(t, "GET", "/api/orders/"+id, w.Customers[0].Token, nil)
		got := o.str("status") + " " + o.str("payment_status")
		if got != "ACCEPTED PAID" && got != "CANCELLED REFUND_PENDING" {
			t.Fatalf("inconsistent order: %s", got)
		}
	}
}
