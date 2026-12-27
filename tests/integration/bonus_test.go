//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/ratelimit"
)

// orderTo creates a paid, READY order to this address.
func (w world) orderTo(t *testing.T, drop point) string {
	t.Helper()
	o := call(t, "POST", "/api/orders", w.Customers[0].Token, map[string]any{"restaurant_id": w.Restaurants[0].ID, "drop": drop},
		"Idempotency-Key", uuid.NewString()).want(t, 201, "")
	pay(t, uuid.NewString(), o.str("id"), o.body["total"]).want(t, 200, "")
	setStatus(t, o.str("id"), w.Restaurants[0].Token, "READY").want(t, 200, "")
	return o.str("id")
}

func (w world) restaurant(t *testing.T) point {
	t.Helper()
	var p point
	if err := pool.QueryRow(context.Background(), "SELECT lat, lng FROM restaurants WHERE id = $1", w.Restaurants[0].ID).Scan(&p.Lat, &p.Lng); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOrdersOnTheSameRouteShareARider(t *testing.T) {
	w := newWorldWith(t, 2, 3)
	shop := w.restaurant(t)
	km := func(north float64) point { return point{shop.Lat + north/111.195, shop.Lng} }
	carrier, free := w.Riders[0], w.Riders[1]
	ping(t, carrier, km(1.2)).want(t, 204, "")
	ping(t, free, km(3.5)).want(t, 204, "")

	first := w.orderTo(t, km(3))
	rider, _, offer := w.waitForOffer(t, first)
	if rider.ID != carrier.ID {
		t.Fatal("the nearest rider should get the first order")
	}
	answerOffer(t, carrier, offer, "accept").want(t, 200, "")
	ping(t, free, km(0.4)).want(t, 204, "") // now closer to the restaurant than the carrier

	sameWay := w.orderTo(t, km(2.5))
	rider, _, offer = w.waitForOffer(t, sameWay)
	if rider.ID != carrier.ID {
		t.Error("an order on the same route should go to the rider who is already going there")
	}
	if n := count(t, "SELECT count(*) FROM order_events WHERE order_id = $1 AND type = 'BATCH_OFFERED'", sameWay); n != 1 {
		t.Errorf("%d batch events", n)
	}
	answerOffer(t, carrier, offer, "accept").want(t, 200, "")

	otherWay := w.orderTo(t, km(-2.5))
	if rider, _, _ = w.waitForOffer(t, otherWay); rider.ID != free.ID {
		t.Error("an order the other way should go to the nearest rider")
	}

	// Once the food is picked up, the rider has left: no more batching.
	setStatus(t, first, carrier.Token, "PICKED_UP").want(t, 200, "")
	setStatus(t, sameWay, carrier.Token, "PICKED_UP").want(t, 200, "")
	if rider, _, _ = w.waitForOffer(t, w.orderTo(t, km(2))); rider.ID != free.ID {
		t.Error("a rider who already left the restaurant got another order there")
	}
	checkInvariants(t)
}

func TestSurgeRaisesTheFeeWhereRidersAreMissing(t *testing.T) {
	w := newWorldWith(t, 0, 1)
	ctx, shop := context.Background(), w.restaurant(t)
	for range 4 {
		w.orderTo(t, shop)
	}
	surgeAt := func() float64 {
		t.Helper()
		if _, err := surger().Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		return surger().At(ctx, shop.Lat, shop.Lng)
	}
	if m := surgeAt(); m != 1.5 {
		t.Fatalf("multiplier %v for 4 orders and no rider", m)
	}
	key := uuid.NewString()
	body := map[string]any{"restaurant_id": w.Restaurants[0].ID}
	place := func() reply {
		return call(t, "POST", "/api/orders", w.Customers[0].Token, body, "Idempotency-Key", key).want(t, 201, "")
	}
	o := place()
	if o.body["surge_multiplier"] != 1.5 || o.body["delivery_fee"] != 45.0 || o.body["total"] != 295.0 {
		t.Errorf("order during surge: %v", o.body)
	}
	far := newWorldWith(t, 0, 1)
	if m := far.newOrder(t).body["surge_multiplier"]; m != 1.0 {
		t.Errorf("another town pays %v too", m)
	}
	r := call(t, "GET", "/api/admin/surge", admin(), nil).want(t, 200, "")
	found := false
	for _, c := range r.body["cells"].([]any) {
		m := c.(map[string]any)
		found = found || (m["multiplier"] == 1.5 && m["waiting_orders"] == 4.0)
	}
	if !found {
		t.Errorf("not in the ops list: %v", r.body)
	}
	call(t, "GET", "/api/admin/surge", w.Customers[0].Token, nil).want(t, 403, "FORBIDDEN")

	// The rush is over. New orders cost the normal fee, the old one keeps its price.
	exec(t, "UPDATE orders SET status = 'CANCELLED' WHERE restaurant_id = $1 AND status = 'READY'", w.Restaurants[0].ID)
	if m := surgeAt(); m != 1 {
		t.Errorf("multiplier %v after the rush", m)
	}
	if again := place(); again.body["total"] != 295.0 {
		t.Errorf("the total changed to %v", again.body["total"])
	}
	pay(t, uuid.NewString(), o.str("id"), 295).want(t, 200, "")
}

func TestNoSurgeWhileEveryOrderHasAnOffer(t *testing.T) {
	w := newWorldWith(t, 1, 5)
	shop := w.restaurant(t)
	ping(t, w.Riders[0], shop).want(t, 204, "")
	for range 5 {
		w.orderTo(t, shop)
	}
	eventually(t, "all orders are offered", func() bool { return len(offersOf(t, w.Riders[0])) == 5 })
	if _, err := surger().Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m := surger().At(context.Background(), shop.Lat, shop.Lng); m != 1 {
		t.Errorf("multiplier %v although every order has a rider's slot", m)
	}
}

func TestOldestOrdersAreServedFirst(t *testing.T) {
	w := newWorldWith(t, 0, 1)
	shop, position := w.restaurant(t), map[string]int{}
	for i := range 40 {
		id := w.orderTo(t, shop)
		position[id] = i
	}
	eventually(t, "all orders wait", func() bool {
		return count(t, "SELECT count(*) FROM orders WHERE restaurant_id = $1 AND dispatch_attempts > 0", w.Restaurants[0].ID) == 40
	})
	rider := newWorldWith(t, 1, 2).Riders[0]
	ping(t, rider, shop).want(t, 204, "")
	retryNow(t)
	eventually(t, "the rider gets two offers", func() bool { return len(offersOf(t, rider)) == 2 })
	for id := range offersOf(t, rider) {
		// Eight workers run side by side, so the order isn't exact.
		if position[id] >= 16 {
			t.Errorf("order number %d of 40 was served first", position[id]+1)
		}
	}
}

func TestRateLimit(t *testing.T) {
	tokens := auth.NewTokens(jwtSecret)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	handlerWith := func(c *goredis.Client) http.Handler { return tokens.Authenticate(ratelimit.New(c).Middleware(ok)) }
	h := handlerWith(rdb)
	send := func(h http.Handler, path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	token := func() string { s, _ := tokens.Issue(uuid.New(), auth.Rider); return s }
	me, other, path := token(), token(), "/api/riders/x/location"

	start := time.Now()
	passed := 0
	for _, r := range inParallel(100, func(int) *httptest.ResponseRecorder { return send(h, path, me) }) {
		if r.Code == 204 {
			passed++
			continue
		}
		var body struct{ Error struct{ Code string } }
		if json.Unmarshal(r.Body.Bytes(), &body) != nil || r.Code != 429 || body.Error.Code != "RATE_LIMITED" || r.Header().Get("Retry-After") != "1" {
			t.Fatalf("%d %s %v", r.Code, r.Body, r.Header())
		}
	}
	// 20 at once, plus 5 for each second the test took.
	if most := 20 + int(5*time.Since(start).Seconds()) + 1; passed < 20 || passed > most {
		t.Errorf("%d of 100 passed, want 20 to %d", passed, most)
	}
	if send(h, path, other).Code != 204 || send(h, "/api/orders", me).Code != 204 {
		t.Error("the limit must not touch other users or other kinds of requests")
	}
	time.Sleep(250 * time.Millisecond)
	if send(h, path, me).Code != 204 {
		t.Error("a token must be back after a fifth of a second")
	}
	for range 50 {
		if send(h, "/api/payments/webhook", "").Code != 204 {
			t.Fatal("webhooks must never be limited")
		}
	}
	// Redis is gone: serve everyone.
	broken := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	defer broken.Close()
	if send(handlerWith(broken), path, me).Code != 204 {
		t.Error("without Redis everyone must get through")
	}
}
