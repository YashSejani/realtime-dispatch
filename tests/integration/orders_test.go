//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestSameKeySentAtOnceCreatesOneOrder(t *testing.T) {
	w := newWorld(t)
	body := map[string]any{"restaurant_id": w.Restaurants[0].ID}
	replies := inParallel(20, func(int) reply {
		return call(t, "POST", "/api/orders", w.Customers[0].Token, body, "Idempotency-Key", "same")
	})
	created := 0
	for _, r := range replies {
		r.want(t, 201, "")
		if r.str("id") != replies[0].str("id") {
			t.Fatal("two different orders for one key")
		}
		if r.header.Get("Idempotent-Replayed") == "" {
			created++
		}
	}
	if created != 1 {
		t.Errorf("%d replies claim to have created the order", created)
	}
	if n := count(t, "SELECT count(*) FROM orders WHERE customer_id = $1", w.Customers[0].ID); n != 1 {
		t.Errorf("%d orders stored", n)
	}
	if n := count(t, "SELECT count(*) FROM order_events WHERE order_id = $1", replies[0].str("id")); n != 1 {
		t.Errorf("%d events stored", n)
	}
}

func TestIdempotencyKeyRules(t *testing.T) {
	w := newWorld(t)
	send := func(who actor, key string, body map[string]any) reply {
		return call(t, "POST", "/api/orders", who.Token, body, "Idempotency-Key", key)
	}
	body := map[string]any{"restaurant_id": w.Restaurants[0].ID}
	first := send(w.Customers[0], "k", body).want(t, 201, "")

	send(w.Customers[0], "", body).want(t, 400, "IDEMPOTENCY_KEY_REQUIRED")
	send(w.Customers[0], "k", map[string]any{"restaurant_id": w.Restaurants[1].ID}).want(t, 422, "IDEMPOTENCY_KEY_REUSED")
	if other := send(w.Customers[1], "k", body).want(t, 201, ""); other.str("id") == first.str("id") {
		t.Error("keys must be separate for each customer")
	}
}

func TestOrderTotals(t *testing.T) {
	w := newWorld(t)
	var itemID string
	var paise int64
	if err := pool.QueryRow(context.Background(),
		"SELECT id::text, price_paise FROM menu_items WHERE restaurant_id = $1 LIMIT 1", w.Restaurants[0].ID).Scan(&itemID, &paise); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		items any
		total float64
		code  string
	}{
		{"no items", nil, 280, ""},
		{"free-form", []map[string]any{{"name": "Roll", "qty": 2, "price": 120.55}, {"name": "Tea"}}, 521.10, ""},
		// The client's price for a menu item is ignored.
		{"menu item", []map[string]any{{"menu_item_id": itemID, "qty": 3, "price": 1}}, float64(paise*3+3000) / 100, ""},
		{"empty list", []map[string]any{}, 0, "VALIDATION_FAILED"},
		{"zero quantity", []map[string]any{{"name": "Roll", "qty": 0}}, 0, "VALIDATION_FAILED"},
		{"negative price", []map[string]any{{"name": "Roll", "price": -5}}, 0, "VALIDATION_FAILED"},
		{"unknown menu item", []map[string]any{{"menu_item_id": uuid.NewString()}}, 0, "VALIDATION_FAILED"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := map[string]any{"restaurant_id": w.Restaurants[0].ID}
			if c.items != nil {
				body["items"] = c.items
			}
			r := call(t, "POST", "/api/orders", w.Customers[0].Token, body, "Idempotency-Key", uuid.NewString())
			if c.code != "" {
				r.want(t, 400, c.code)
				return
			}
			if got := r.want(t, 201, "").body["total"]; got != c.total {
				t.Fatalf("total %v, want %v", got, c.total)
			}
		})
	}

	post := func(body map[string]any) reply {
		return call(t, "POST", "/api/orders", w.Customers[0].Token, body, "Idempotency-Key", uuid.NewString())
	}
	post(map[string]any{}).want(t, 400, "VALIDATION_FAILED")
	post(map[string]any{"restaurant_id": uuid.NewString()}).want(t, 404, "NOT_FOUND")
	post(map[string]any{"restaurant_id": w.Restaurants[0].ID, "drop": map[string]float64{"lat": 28.6, "lng": 77.2}}).
		want(t, 400, "VALIDATION_FAILED")
}

func TestOrderVisibility(t *testing.T) {
	w := newWorld(t)
	id := w.newOrder(t).str("id")
	get := func(token string) reply { return call(t, "GET", "/api/orders/"+id, token, nil) }
	get(w.Customers[0].Token).want(t, 200, "")
	get(w.Restaurants[0].Token).want(t, 200, "")
	get(w.Customers[1].Token).want(t, 404, "NOT_FOUND")
	get(w.Restaurants[1].Token).want(t, 404, "NOT_FOUND")
	get(w.Riders[0].Token).want(t, 404, "NOT_FOUND")
	get("").want(t, 401, "UNAUTHENTICATED")
	setStatus(t, id, w.Restaurants[1].Token, "CANCELLED").want(t, 404, "NOT_FOUND")
	call(t, "GET", "/api/orders/not-a-uuid", w.Customers[0].Token, nil).want(t, 404, "NOT_FOUND")
	call(t, "POST", "/api/orders", w.Riders[0].Token, map[string]any{}, "Idempotency-Key", "x").want(t, 403, "FORBIDDEN")
}

func TestStatusRules(t *testing.T) {
	w := newWorld(t)
	id, kitchen, customer := w.newOrder(t).str("id"), w.Restaurants[0].Token, w.Customers[0].Token

	setStatus(t, id, kitchen, "ACCEPTED").want(t, 409, "PAYMENT_PENDING")
	setStatus(t, id, kitchen, "READY").want(t, 409, "INVALID_TRANSITION")
	setStatus(t, id, customer, "READY").want(t, 403, "FORBIDDEN")
	setStatus(t, id, kitchen, "COOKED").want(t, 400, "VALIDATION_FAILED")

	pay(t, uuid.NewString(), id, 280).want(t, 200, "")
	setStatus(t, id, kitchen, "ACCEPTED").want(t, 200, "") // already accepted by the payment
	setStatus(t, id, customer, "CANCELLED").want(t, 409, "INVALID_TRANSITION")
	if r := setStatus(t, id, kitchen, "ready").want(t, 200, ""); r.str("status") != "READY" || r.body["ready_at"] == nil {
		t.Errorf("unexpected order %v", r.body)
	}
	setStatus(t, id, kitchen, "PLACED").want(t, 409, "INVALID_TRANSITION")
	// PLACED, ACCEPTED, READY: refused and repeated requests add nothing.
	if n := count(t, "SELECT count(*) FROM order_events WHERE order_id = $1 AND type = 'STATUS'", id); n != 3 {
		t.Errorf("%d status events, want 3", n)
	}
}

func TestReadyAndCancelAtOnceHaveOneWinner(t *testing.T) {
	w := newWorld(t)
	for range 15 {
		id := w.paidOrder(t)
		replies := inParallel(6, func(i int) reply {
			return setStatus(t, id, w.Restaurants[0].Token, []string{"READY", "CANCELLED"}[i%2])
		})
		final := call(t, "GET", "/api/orders/"+id, w.Customers[0].Token, nil).str("status")
		for i, r := range replies {
			target := []string{"READY", "CANCELLED"}[i%2]
			if target == final {
				r.want(t, 200, "")
			} else {
				r.want(t, 409, "INVALID_TRANSITION")
			}
		}
		if n := count(t, "SELECT count(*) FROM order_events WHERE order_id = $1 AND to_status IN ('READY','CANCELLED')", id); n != 1 {
			t.Fatalf("%d transitions stored, want 1", n)
		}
	}
}

func TestCancellingAPaidOrderAsksForARefund(t *testing.T) {
	w := newWorld(t)
	r := setStatus(t, w.paidOrder(t), w.Restaurants[0].Token, "CANCELLED").want(t, 200, "")
	if r.str("payment_status") != "REFUND_PENDING" {
		t.Fatalf("payment_status %q", r.str("payment_status"))
	}
}

func TestListPagesCoverEveryOrderOnce(t *testing.T) {
	w := newWorld(t)
	for range 5 {
		w.newOrder(t)
	}
	seen, cursor := map[string]bool{}, ""
	for page := 0; page < 5; page++ {
		r := call(t, "GET", "/api/orders?limit=2&cursor="+cursor, w.Customers[0].Token, nil).want(t, 200, "")
		for _, o := range r.body["orders"].([]any) {
			id := o.(map[string]any)["id"].(string)
			if seen[id] {
				t.Fatal("order repeated across pages")
			}
			seen[id] = true
		}
		if cursor = r.str("next_cursor"); cursor == "" {
			break
		}
	}
	if len(seen) != 5 {
		t.Fatalf("saw %d of 5 orders", len(seen))
	}
	if r := call(t, "GET", "/api/orders", w.Customers[1].Token, nil).want(t, 200, ""); len(r.body["orders"].([]any)) != 0 {
		t.Fatal("another customer's orders are visible")
	}
}
