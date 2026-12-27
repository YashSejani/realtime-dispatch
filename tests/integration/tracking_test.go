//go:build integration

package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

type sseEvent struct {
	id   int64
	name string
	data map[string]any
}

// track opens the stream and returns its events; the channel closes when the stream ends.
func track(t *testing.T, order, token string, headers ...string) (int, <-chan sseEvent) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", baseURL+"/api/orders/"+order+"/track?token="+token, nil)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan sseEvent, 200)
	if res.StatusCode == 200 && res.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("content type %q", res.Header.Get("Content-Type"))
	}
	go func() {
		defer close(out)
		defer res.Body.Close()
		var e sseEvent
		for lines := bufio.NewScanner(res.Body); lines.Scan(); {
			switch key, value, _ := strings.Cut(lines.Text(), ": "); key {
			case "id":
				e.id, _ = strconv.ParseInt(value, 10, 64)
			case "event":
				e.name = value
			case "data":
				_ = json.Unmarshal([]byte(value), &e.data)
				out <- e
				e = sseEvent{}
			}
		}
	}()
	return res.StatusCode, out
}

// next skips to the next event with this name.
func next(t *testing.T, events <-chan sseEvent, name string) sseEvent {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e, open := <-events:
			if !open {
				t.Fatalf("the stream ended before %q", name)
			}
			if e.name == name {
				return e
			}
		case <-timeout:
			t.Fatalf("no %q event", name)
		}
	}
}

func ended(t *testing.T, events <-chan sseEvent) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case _, open := <-events:
			if !open {
				return
			}
		case <-timeout:
			t.Fatal("the stream is still open")
		}
	}
}

func TestTrackingFollowsTheWholeDelivery(t *testing.T) {
	w := newWorldWith(t, 1, 1)
	rider, customer, order := w.Riders[0], w.Customers[0].Token, w.paidOrder(t)
	var pickup, drop point
	if err := pool.QueryRow(context.Background(), `SELECT r.lat, r.lng, o.drop_lat, o.drop_lng FROM orders o
		JOIN restaurants r ON r.id = o.restaurant_id WHERE o.id = $1`, order).Scan(&pickup.Lat, &pickup.Lng, &drop.Lat, &drop.Lng); err != nil {
		t.Fatal(err)
	}
	// One kilometre beyond the restaurant.
	ping(t, rider, point{pickup.Lat + 1/111.195, pickup.Lng}).want(t, 204, "")

	_, events := track(t, order, customer)
	snap := next(t, events, "snapshot")
	if snap.data["status"] != "ACCEPTED" || snap.data["phase"] != "PREPARING" || snap.data["eta_seconds"].(float64) < 300 || snap.data["location"] != nil {
		t.Errorf("snapshot %v", snap.data)
	}
	if time.Since(time.UnixMilli(snap.id)).Abs() > 10*time.Second {
		t.Errorf("id %d is not a current unix time in ms", snap.id)
	}

	setStatus(t, order, w.Restaurants[0].Token, "READY").want(t, 200, "")
	if e := next(t, events, "status"); e.data["status"] != "READY" {
		t.Errorf("status %v", e.data)
	}
	next(t, events, "eta")

	_, _, offer := w.waitForOffer(t, order)
	answerOffer(t, rider, offer, "accept").want(t, 200, "")
	if e := next(t, events, "assigned"); e.data["rider_id"] != rider.ID {
		t.Errorf("assigned %v", e.data)
	}
	far := next(t, events, "eta")
	if far.data["phase"] != "TO_RESTAURANT" {
		t.Errorf("eta %v", far.data)
	}
	ping(t, rider, map[string]any{"lat": pickup.Lat, "lng": pickup.Lng, "speed": 18}).want(t, 204, "")
	if e := next(t, events, "location"); e.data["lat"] != pickup.Lat || e.data["rider_id"] != rider.ID {
		t.Errorf("location %v", e.data)
	}
	near := next(t, events, "eta")
	// 1.3 km by road at 18 km/h is 260 seconds.
	if saved := far.data["eta_seconds"].(float64) - near.data["eta_seconds"].(float64); saved < 230 || saved > 290 {
		t.Errorf("one kilometre closer saved %v seconds", saved)
	}

	setStatus(t, order, rider.Token, "PICKED_UP").want(t, 200, "")
	next(t, events, "status")
	if e := next(t, events, "eta"); e.data["phase"] != "TO_CUSTOMER" || e.data["eta_seconds"].(float64) >= near.data["eta_seconds"].(float64) {
		t.Errorf("eta after pickup %v", e.data)
	}
	ping(t, rider, map[string]any{"lat": drop.Lat, "lng": drop.Lng, "speed": 18}).want(t, 204, "")
	if e := next(t, events, "eta"); e.data["eta_seconds"].(float64) > 1 {
		t.Errorf("at the door, but eta %v", e.data)
	}
	// The order itself tells the same story as the stream.
	if v, ok := call(t, "GET", "/api/orders/"+order, customer, nil).body["eta_seconds"].(float64); !ok || v > 1 {
		t.Errorf("order eta_seconds %v", v)
	}
	// Someone who opens the app now sees where the rider is.
	_, second := track(t, order, customer)
	if s := next(t, second, "snapshot"); s.data["location"] == nil || s.data["rider_id"] != rider.ID || s.data["phase"] != "TO_CUSTOMER" {
		t.Errorf("snapshot on the way %v", s.data)
	}

	setStatus(t, order, rider.Token, "DELIVERED").want(t, 200, "")
	if e := next(t, events, "status"); e.data["status"] != "DELIVERED" {
		t.Errorf("last status %v", e.data)
	}
	ended(t, events)
	ended(t, second)

	// Opening a finished order shows the result once; a browser that reconnects by
	// itself is told to stop.
	_, late := track(t, order, customer)
	if s := next(t, late, "snapshot"); s.data["status"] != "DELIVERED" || s.data["eta_seconds"] != nil {
		t.Errorf("finished snapshot %v", s.data)
	}
	ended(t, late)
	if code, _ := track(t, order, customer, "Last-Event-ID", "1"); code != 204 {
		t.Errorf("reconnecting to a finished order gave %d, want 204", code)
	}
}

// Whatever the timing, a change during connecting must arrive: in the snapshot or as an event.
func TestNoChangeIsLostWhileConnecting(t *testing.T) {
	w := newWorldWith(t, 0, 1)
	inEvent := 0
	for i := range 60 {
		order := w.paidOrder(t)
		done := make(chan struct{})
		go func() {
			defer close(done)
			setStatus(t, order, w.Restaurants[0].Token, "READY")
		}()
		time.Sleep(time.Duration(i%20) * 250 * time.Microsecond) // before, during and after the change
		_, events := track(t, order, w.Customers[0].Token)
		if next(t, events, "snapshot").data["status"] != "READY" {
			if e := next(t, events, "status"); e.data["status"] != "READY" {
				t.Errorf("got %v", e.data)
			}
			inEvent++
		}
		<-done
	}
	t.Logf("%d of 60 changes came as an event, the others in the snapshot", inEvent)
	if inEvent == 0 || inEvent == 60 {
		t.Error("the race always ended the same way, so it tested nothing")
	}
}

func TestTrackingIsPrivate(t *testing.T) {
	w := newWorld(t)
	order := w.paidOrder(t)
	path := "/api/orders/" + order + "/track"
	call(t, "GET", path, "", nil).want(t, 401, "UNAUTHENTICATED")
	call(t, "GET", path+"?token=nonsense", "", nil).want(t, 401, "UNAUTHENTICATED")
	call(t, "GET", path, w.Customers[1].Token, nil).want(t, 404, "NOT_FOUND")
	call(t, "GET", path, w.Riders[0].Token, nil).want(t, 403, "FORBIDDEN")
	// ?token= works only where a browser needs it.
	call(t, "GET", "/api/me?token="+w.Customers[0].Token, "", nil).want(t, 401, "UNAUTHENTICATED")
	if code, events := track(t, order, admin()); code != 200 {
		t.Errorf("admin got %d", code)
	} else {
		next(t, events, "snapshot")
	}
}

func TestUnpaidOrderHasNoArrivalTime(t *testing.T) {
	w := newWorld(t)
	if o := w.newOrder(t); o.body["eta_seconds"] != nil {
		t.Errorf("eta_seconds %v before payment", o.body["eta_seconds"])
	}
}
