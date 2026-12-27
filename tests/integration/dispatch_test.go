//go:build integration

package integration

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/dispatch"
	"github.com/YashSejani/realtime-dispatch/internal/events"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/surge"
)

func (w world) readyOrder(t *testing.T) string {
	t.Helper()
	id := w.paidOrder(t)
	setStatus(t, id, w.Restaurants[0].Token, "READY").want(t, 200, "")
	return id
}

func offersOf(t *testing.T, r actor) map[string]string { // order id → offer id
	t.Helper()
	out := map[string]string{}
	list, ok := call(t, "GET", "/api/riders/"+r.ID+"/offers", r.Token, nil).want(t, 200, "").body["offers"].([]any)
	if !ok {
		t.Fatal("offers must be a list, even when empty")
	}
	for _, o := range list {
		m := o.(map[string]any)
		out[m["order_id"].(string)] = m["offer_id"].(string)
	}
	return out
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

// waitForOffer returns the rider being asked, another rider, and the offer.
func (w world) waitForOffer(t *testing.T, order string) (asked, other actor, offer string) {
	t.Helper()
	eventually(t, "a rider is offered the order", func() bool {
		for i, r := range w.Riders {
			if id := offersOf(t, r)[order]; id != "" {
				asked, other, offer = r, w.Riders[(i+1)%len(w.Riders)], id
				return true
			}
		}
		return false
	})
	return
}

func answerOffer(t *testing.T, r actor, offer, answer string) reply {
	t.Helper()
	return call(t, "POST", "/api/riders/"+r.ID+"/offers/"+offer+"/"+answer, r.Token, nil)
}

func exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func dispatcher() *dispatch.Service {
	return dispatch.NewService(st, rdb, dispatch.NewQueue(rdb), riders.NewService(st, rdb), events.NewPublisher(rdb), surger(), 1)
}

func surger() *surge.Service {
	return surge.NewService(st, rdb, riders.NewService(st, rdb), events.NewPublisher(rdb))
}

func load(t *testing.T, r actor) int { return count(t, "SELECT load FROM riders WHERE id = $1", r.ID) }

// checkInvariants looks at the whole database: these must hold at any moment.
func checkInvariants(t *testing.T) {
	t.Helper()
	r := call(t, "GET", "/api/admin/invariants", admin(), nil).want(t, 200, "")
	if r.body["ok"] != true {
		t.Errorf("broken invariants: %v", r.body["violations"])
	}
}

// admin logs in once: checking a password is slow on purpose.
var admin = sync.OnceValue(func() string {
	return call(&testing.T{}, "POST", "/api/auth/login", "", map[string]string{"email": adminEmail, "password": adminPassword}).str("token")
})

func TestSafetyReportFindsProblems(t *testing.T) {
	w := newWorld(t)
	order := w.readyOrder(t)
	rider, other, offer := w.waitForOffer(t, order)
	answerOffer(t, rider, offer, "accept").want(t, 200, "")
	checkInvariants(t)
	broken := func(name string) {
		t.Helper()
		r := call(t, "GET", "/api/admin/invariants", admin(), nil).want(t, 200, "")
		if r.body["ok"] != false || r.body["violations"].(map[string]any)[name] == 0.0 {
			t.Errorf("%s not found: %v", name, r.body)
		}
	}

	exec(t, "UPDATE riders SET load = 0 WHERE id = $1", rider.ID)
	broken("wrong_rider_loads")
	exec(t, "UPDATE riders SET load = 1 WHERE id = $1", rider.ID)

	exec(t, "UPDATE orders SET rider_id = $1 WHERE id = $2", other.ID, order)
	broken("riders_without_accept")
	exec(t, "UPDATE orders SET rider_id = $1 WHERE id = $2", rider.ID, order)

	exec(t, "UPDATE orders SET payment_status = 'PENDING' WHERE id = $1", order)
	broken("unpaid_orders_moving")
	exec(t, "UPDATE orders SET payment_status = 'PAID' WHERE id = $1", order)
	checkInvariants(t)

	call(t, "GET", "/api/admin/invariants", rider.Token, nil).want(t, 403, "FORBIDDEN")
}

func TestDeliveryFromReadyToDelivered(t *testing.T) {
	w := newWorld(t)
	order := w.readyOrder(t)
	rider, other, offer := w.waitForOffer(t, order)
	if load(t, rider) != 1 {
		t.Error("an open offer must take a slot")
	}

	call(t, "GET", "/api/riders/"+rider.ID+"/offers", other.Token, nil).want(t, 403, "FORBIDDEN")
	call(t, "GET", "/api/riders/"+rider.ID+"/offers", admin(), nil).want(t, 200, "")
	answerOffer(t, actor{rider.ID, other.Token}, offer, "accept").want(t, 403, "FORBIDDEN")
	answerOffer(t, other, offer, "accept").want(t, 404, "NOT_FOUND")
	answerOffer(t, rider, uuid.NewString(), "accept").want(t, 404, "NOT_FOUND")
	setStatus(t, order, rider.Token, "PICKED_UP").want(t, 404, "NOT_FOUND") // not theirs yet

	got := answerOffer(t, rider, offer, "accept").want(t, 200, "")
	if got.str("rider_id") != rider.ID || got.str("id") != order || got.str("status") != "READY" {
		t.Errorf("unexpected order %v", got.body)
	}
	answerOffer(t, rider, offer, "accept").want(t, 409, "OFFER_NOT_PENDING")
	answerOffer(t, rider, offer, "reject").want(t, 409, "OFFER_NOT_PENDING")
	if len(offersOf(t, rider)) != 0 {
		t.Error("an accepted offer is still listed")
	}
	carrying := func() bool { return rdb.SIsMember(context.Background(), "rider:"+rider.ID+":orders", order).Val() }
	if !carrying() {
		t.Error("pings don't know about the delivery")
	}

	setStatus(t, order, rider.Token, "DELIVERED").want(t, 409, "INVALID_TRANSITION")
	setStatus(t, order, other.Token, "PICKED_UP").want(t, 404, "NOT_FOUND")
	setStatus(t, order, rider.Token, "PICKED_UP").want(t, 200, "")
	setStatus(t, order, rider.Token, "DELIVERED").want(t, 200, "")
	setStatus(t, order, rider.Token, "DELIVERED").want(t, 200, "") // a retry must not free a second slot
	if load(t, rider) != 0 || carrying() {
		t.Error("the rider is still busy")
	}
	checkInvariants(t)
}

func TestFiftyAcceptsOneWinner(t *testing.T) {
	w := newWorld(t)
	order := w.readyOrder(t)
	rider, _, offer := w.waitForOffer(t, order)
	won := 0
	for _, r := range inParallel(50, func(int) reply { return answerOffer(t, rider, offer, "accept") }) {
		if r.status == 200 {
			won++
		} else {
			r.want(t, 409, "OFFER_NOT_PENDING")
		}
	}
	if won != 1 {
		t.Errorf("%d accepts succeeded", won)
	}
	if n := count(t, "SELECT count(*) FROM order_events WHERE order_id = $1 AND type = 'RIDER_ASSIGNED'", order); n != 1 {
		t.Errorf("%d assignments recorded", n)
	}
	checkInvariants(t)
}

func TestWorkersOnOneOrderMakeOneOffer(t *testing.T) {
	w := newWorldWith(t, 5, 2)
	for range 5 {
		order := w.readyOrder(t)
		for _, err := range inParallel(10, func(int) error { return dispatcher().Dispatch(context.Background(), uuid.MustParse(order)) }) {
			if err != nil {
				t.Fatal(err)
			}
		}
		if n := count(t, "SELECT count(*) FROM offers WHERE order_id = $1", order); n != 1 {
			t.Fatalf("%d offers for one order", n)
		}
	}
	checkInvariants(t)
}

func TestCapacityIsNeverExceeded(t *testing.T) {
	w := newWorldWith(t, 1, 2)
	rider := w.Riders[0]
	inParallel(10, func(int) error { w.readyOrder(t); return nil })
	eventually(t, "both slots are used", func() bool { return len(offersOf(t, rider)) == 2 })
	eventually(t, "the other orders wait", func() bool {
		return count(t, "SELECT count(*) FROM orders WHERE restaurant_id = $1 AND delay_reason = 'NO_RIDER_AVAILABLE'", w.Restaurants[0].ID) == 8
	})
	checkInvariants(t)

	var first string
	for order, offer := range offersOf(t, rider) {
		answerOffer(t, rider, offer, "accept").want(t, 200, "")
		first = order
	}
	if load(t, rider) != 2 {
		t.Errorf("load %d, want 2", load(t, rider))
	}
	setStatus(t, first, rider.Token, "PICKED_UP").want(t, 200, "")
	setStatus(t, first, rider.Token, "DELIVERED").want(t, 200, "")
	retryNow(t)
	eventually(t, "a waiting order gets the free slot", func() bool { return len(offersOf(t, rider)) == 1 })
	checkInvariants(t)
}

// retryNow ends the wait of every delayed order.
func retryNow(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for _, id := range rdb.ZRange(ctx, "dispatch:delayed", 0, -1).Val() {
		if err := rdb.ZAddXX(ctx, "dispatch:delayed", goredis.Z{Score: 1, Member: id}).Err(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIgnoredOfferGoesToTheNextRider(t *testing.T) {
	w := newWorld(t)
	order := w.readyOrder(t)
	rider, next, offer := w.waitForOffer(t, order)

	// Late by the database's clock, before the expiry loop has noticed.
	exec(t, "UPDATE offers SET expires_at = now() WHERE id = $1", offer)
	if len(offersOf(t, rider)) != 0 {
		t.Error("an expired offer is still listed")
	}
	answerOffer(t, rider, offer, "accept").want(t, 410, "OFFER_EXPIRED")
	answerOffer(t, rider, offer, "reject").want(t, 410, "OFFER_EXPIRED")

	rdb.ZAdd(context.Background(), "offers:deadlines", goredis.Z{Score: 1, Member: offer}) // now it notices
	eventually(t, "the next rider is asked", func() bool { return offersOf(t, next)[order] != "" })
	answerOffer(t, rider, offer, "accept").want(t, 410, "OFFER_EXPIRED")
	if load(t, rider) != 0 || load(t, next) != 1 {
		t.Errorf("loads %d and %d, want 0 and 1", load(t, rider), load(t, next))
	}
	answerOffer(t, next, offersOf(t, next)[order], "accept").want(t, 200, "")
	answerOffer(t, rider, offer, "accept").want(t, 410, "OFFER_EXPIRED")
	checkInvariants(t)
}

func TestAcceptRacingTheDeadline(t *testing.T) {
	w := newWorldWith(t, 1, 5)
	rider, admin, d := w.Riders[0], admin(), dispatcher()
	acceptedN, expiredN := 0, 0
	for i := range 40 {
		order := w.readyOrder(t)
		_, _, offer := w.waitForOffer(t, order)
		exec(t, "UPDATE offers SET expires_at = clock_timestamp() + interval '4 milliseconds' WHERE id = $1", offer)
		replies := inParallel(8, func(j int) reply {
			time.Sleep(time.Duration(i%8+j%2) * time.Millisecond)
			if j%2 == 0 {
				if _, err := d.ExpireOffer(context.Background(), uuid.MustParse(offer)); err != nil {
					t.Error(err)
				}
				return reply{}
			}
			return answerOffer(t, rider, offer, "accept")
		})
		won := slices.ContainsFunc(replies, func(r reply) bool { return r.status == 200 })
		if _, err := d.ExpireOffer(context.Background(), uuid.MustParse(offer)); err != nil {
			t.Fatal(err)
		}
		status, assigned := "EXPIRED", 0
		if won {
			status, assigned = "ACCEPTED", 1
			acceptedN++
		} else {
			time.Sleep(4 * time.Millisecond)
			_, _ = d.ExpireOffer(context.Background(), uuid.MustParse(offer))
			expiredN++
		}
		if count(t, "SELECT count(*) FROM offers WHERE id = $1 AND status = $2", offer, status) != 1 ||
			count(t, "SELECT count(*) FROM orders WHERE id = $1 AND rider_id IS NOT NULL", order) != assigned {
			t.Fatalf("round %d: the offer and the order disagree (accepted: %v)", i, won)
		}
		checkInvariants(t)
		setStatus(t, order, admin, "CANCELLED").want(t, 200, "")
	}
	t.Logf("%d accepted, %d expired", acceptedN, expiredN)
	if acceptedN == 0 || expiredN == 0 {
		t.Error("the race always ended the same way, so it tested nothing")
	}
}

func TestCancelRacingAccept(t *testing.T) {
	w := newWorldWith(t, 1, 5)
	rider, admin := w.Riders[0], admin()
	for range 20 {
		order := w.readyOrder(t)
		_, _, offer := w.waitForOffer(t, order)
		replies := inParallel(2, func(i int) reply {
			if i == 0 {
				return setStatus(t, order, admin, "CANCELLED")
			}
			return answerOffer(t, rider, offer, "accept")
		})
		replies[0].want(t, 200, "") // an admin can cancel before and after the accept
		if replies[1].status != 200 {
			replies[1].want(t, 409, "OFFER_NOT_PENDING")
		}
		if load(t, rider) != 0 {
			t.Fatalf("load %d after the only order was cancelled", load(t, rider))
		}
		checkInvariants(t)
	}
}

func TestRejectAsksTheNextRiderAtOnce(t *testing.T) {
	w := newWorld(t)
	order := w.readyOrder(t)
	rider, next, offer := w.waitForOffer(t, order)
	answerOffer(t, rider, offer, "reject").want(t, 200, "")
	answerOffer(t, rider, offer, "accept").want(t, 409, "OFFER_NOT_PENDING")
	eventually(t, "the next rider is asked", func() bool { return offersOf(t, next)[order] != "" })
	if load(t, rider) != 0 {
		t.Error("the slot was not returned")
	}
	checkInvariants(t)
}

func TestNearestRiderIsAskedFirst(t *testing.T) {
	w := newWorldWith(t, 4, 1)
	var lat, lng float64
	if err := pool.QueryRow(context.Background(), "SELECT lat, lng FROM restaurants WHERE id = $1", w.Restaurants[0].ID).Scan(&lat, &lng); err != nil {
		t.Fatal(err)
	}
	// 0.6, 7, 2 and 4 km away; the first is asked first, then 2, 4 and 7.
	for i, km := range []float64{0.6, 7, 2, 4} {
		ping(t, w.Riders[i], point{Lat: lat + km/111.32, Lng: lng}).want(t, 204, "")
	}
	order := w.readyOrder(t)
	for _, want := range []int{0, 2, 3, 1} {
		rider, _, offer := w.waitForOffer(t, order)
		if rider.ID != w.Riders[want].ID {
			t.Fatalf("wrong rider asked; wanted number %d", want)
		}
		answerOffer(t, rider, offer, "reject").want(t, 200, "")
	}
}

func TestOrderWaitsForARider(t *testing.T) {
	w := newWorldWith(t, 0, 2)
	order := w.readyOrder(t)
	eventually(t, "the reason is shown", func() bool {
		return call(t, "GET", "/api/orders/"+order, w.Customers[0].Token, nil).str("delay_reason") == "NO_RIDER_AVAILABLE"
	})
	// Someone comes online later, in the same town.
	late := newWorldWith(t, 1, 2).Riders[0]
	ping(t, late, w.At).want(t, 204, "")
	retryNow(t)
	eventually(t, "the late rider is asked", func() bool { return offersOf(t, late)[order] != "" })
	r := answerOffer(t, late, offersOf(t, late)[order], "accept").want(t, 200, "")
	if r.body["delay_reason"] != nil {
		t.Errorf("delay_reason %v after a rider was found", r.body["delay_reason"])
	}
}

func TestOldOrdersAreLeftToOps(t *testing.T) {
	w := newWorldWith(t, 0, 2)
	order := w.readyOrder(t)
	exec(t, "UPDATE orders SET ready_at = now() - interval '16 minutes' WHERE id = $1", order)
	rider := newWorldWith(t, 1, 2).Riders[0]
	ping(t, rider, w.At).want(t, 204, "")
	if err := dispatcher().Dispatch(context.Background(), uuid.MustParse(order)); err != nil {
		t.Fatal(err)
	}
	if len(offersOf(t, rider)) != 0 {
		t.Error("a 16 minute old order was offered")
	}
}

func TestNothingIsLostWhenRedisIsWiped(t *testing.T) {
	w := newWorldWith(t, 1, 1)
	rider, ctx := w.Riders[0], context.Background()
	offered := w.readyOrder(t)
	_, _, offer := w.waitForOffer(t, offered)
	waiting := w.readyOrder(t)
	exec(t, "UPDATE orders SET ready_at = now() - interval '1 minute' WHERE id = $1", waiting)

	if err := rdb.FlushAll(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	if err := dispatcher().Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if rdb.ZScore(ctx, "offers:deadlines", offer).Val() == 0 {
		t.Error("the open offer has no timer, so it would never expire")
	}
	ping(t, rider, w.At).want(t, 204, "")
	answerOffer(t, rider, offer, "accept").want(t, 200, "")
	setStatus(t, offered, rider.Token, "PICKED_UP").want(t, 200, "")
	setStatus(t, offered, rider.Token, "DELIVERED").want(t, 200, "")
	eventually(t, "the waiting order is offered", func() bool { retryNow(t); return offersOf(t, rider)[waiting] != "" })
	checkInvariants(t)
}

func TestIdleSystemAsksPostgresNothing(t *testing.T) {
	ctx := context.Background()
	rdb.Set(ctx, "bg:alive", 1, 0)
	rdb.Del(ctx, "bg:dirty", "dispatch:delayed", "offers:deadlines")
	// With the pool closed, any query would fail.
	broken, err := brokenStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := dispatch.NewService(broken, rdb, dispatch.NewQueue(rdb), riders.NewService(broken, rdb), events.NewPublisher(rdb), surger(), 1)
	if err := d.Reconcile(ctx); err != nil {
		t.Errorf("the idle reconciler used Postgres: %v", err)
	}
	rdb.Set(ctx, "bg:dirty", 1, time.Minute)
	if err := d.Reconcile(ctx); err == nil {
		t.Error("expected a query after a change")
	}
}
