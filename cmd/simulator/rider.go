package main

import (
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/YashSejani/realtime-dispatch/internal/geo"
)

const (
	pingEvery = 5 * time.Second
	pollEvery = 2 * time.Second
	step      = 500 * time.Millisecond
)

type point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

type offer struct {
	ID     string `json:"offer_id"`
	Order  string `json:"order_id"`
	Pickup point  `json:"pickup"`
	Drop   point  `json:"drop"`
}

// answer is what a rider will do with an offer, and when.
type answer struct {
	offer
	at   time.Time
	kind string // accept, late, reject
}

type delivery struct {
	order        string
	pickup, drop point
	pickedUp     bool
}

func (d delivery) next() point {
	if d.pickedUp {
		return d.drop
	}
	return d.pickup
}

type rider struct {
	ID       string `json:"id"`
	Token    string `json:"token"`
	Capacity int    `json:"capacity"`

	sim      *simulation
	pos      point
	speedKmh float64
	carrying []delivery
	answers  []answer
	seen     map[string]bool
}

// run is one rider's working day: move, send the location, answer offers, deliver.
// Everything happens in one goroutine, so the rider's own state needs no locks.
func (r *rider) run(ctx context.Context) {
	r.seen = map[string]bool{}
	// Real phones don't all send at the same moment.
	if !sleep(ctx, time.Duration(rand.Int64N(int64(pingEvery)))) {
		return
	}
	var lastPing, lastPoll time.Time
	lastMove := time.Now()
	for {
		now := time.Now()
		r.move(ctx, now.Sub(lastMove))
		lastMove = now
		if now.Sub(lastPing) >= pingEvery {
			lastPing = now
			code := r.sim.api.call(ctx, "POST", "/api/riders/"+r.ID+"/location", r.Token,
				map[string]any{"lat": r.pos.Lat, "lng": r.pos.Lng}, nil)
			r.sim.expect(ctx, "ping", code, 204)
		}
		r.answerDue(ctx)
		// A full rider can't get offers, so there is no need to ask.
		if len(r.carrying) < r.Capacity && now.Sub(lastPoll) >= pollEvery {
			lastPoll = now
			r.poll(ctx)
		}
		if !sleep(ctx, step) {
			return
		}
	}
}

// move goes toward the nearest next stop and does what has to be done there.
func (r *rider) move(ctx context.Context, elapsed time.Duration) {
	if len(r.carrying) == 0 {
		return
	}
	i := 0
	for j := range r.carrying {
		if distance(r.pos, r.carrying[j].next()) < distance(r.pos, r.carrying[i].next()) {
			i = j
		}
	}
	d := &r.carrying[i]
	r.pos = moveToward(r.pos, d.next(), r.speedKmh/3.6*elapsed.Seconds())
	if distance(r.pos, d.next()) > 1 {
		return
	}
	status := "PICKED_UP"
	if d.pickedUp {
		status = "DELIVERED"
	}
	code := r.sim.api.call(ctx, "POST", "/api/orders/"+d.order+"/status", r.Token, map[string]string{"status": status}, nil)
	if !r.sim.expect(ctx, status, code, 200) {
		return // try again on the next step
	}
	if !d.pickedUp {
		d.pickedUp = true
		return
	}
	r.sim.delivered(d.order)
	r.carrying = slices.Delete(r.carrying, i, i+1)
}

func (r *rider) poll(ctx context.Context) {
	var res struct {
		Offers []offer `json:"offers"`
	}
	code := r.sim.api.call(ctx, "GET", "/api/riders/"+r.ID+"/offers", r.Token, nil, &res)
	if !r.sim.expect(ctx, "list offers", code, 200) {
		return
	}
	// Checked here too, from the outside: this doesn't trust the server's own report.
	if n := len(res.Offers) + len(r.carrying); n > r.Capacity {
		r.sim.stats.violation("a rider with capacity %d had %d offers and orders", r.Capacity, n)
	}
	for _, o := range res.Offers {
		if r.seen[o.ID] {
			continue
		}
		r.seen[o.ID] = true
		a := answer{offer: o, kind: "accept", at: time.Now().Add(time.Second + time.Duration(rand.Int64N(int64(3*time.Second))))}
		switch p := rand.Float64(); {
		case p < 0.05:
			a.kind = "reject"
		case p < 0.15: // fell asleep: answers after the 30 seconds are over
			a.kind, a.at = "late", time.Now().Add(35*time.Second)
		}
		r.answers = append(r.answers, a)
	}
}

func (r *rider) answerDue(ctx context.Context) {
	now := time.Now()
	var later []answer
	for _, a := range r.answers {
		if a.at.After(now) {
			later = append(later, a)
			continue
		}
		action := "accept"
		if a.kind == "reject" {
			action = "reject"
		}
		code := r.sim.api.call(ctx, "POST", "/api/riders/"+r.ID+"/offers/"+a.ID+"/"+action, r.Token, nil, nil)
		if ctx.Err() != nil {
			return
		}
		switch {
		case a.kind == "late" && code == 200:
			r.sim.stats.violation("an accept 35 seconds after the offer succeeded")
		case a.kind == "late":
			if r.sim.expect(ctx, "late accept", code, 410) {
				r.sim.stats.add("late accepts refused with 410")
			}
		case a.kind == "reject":
			if r.sim.expect(ctx, "reject", code, 200, 410) {
				r.sim.stats.add("offers rejected")
			}
		// If a reply got lost, the retry says 409 although the order is ours. Ask.
		case code == 200 || (code == 409 && r.sim.api.call(ctx, "GET", "/api/orders/"+a.Order, r.Token, nil, nil) == 200):
			r.sim.assigned(a.Order, r.ID)
			if slices.ContainsFunc(r.carrying, func(d delivery) bool { return !d.pickedUp && sameRoute(d, a.offer) }) {
				r.sim.stats.add("orders carried together with another on the same route")
			}
			r.carrying = append(r.carrying, delivery{order: a.Order, pickup: a.Pickup, drop: a.Drop})
		default: // 410 is possible on a slow connection
			r.sim.expect(ctx, "accept", code, 410)
		}
	}
	r.answers = later
}

func sameRoute(d delivery, o offer) bool {
	return geo.SameRoute(geo.Trip{Pickup: geo.Point(d.pickup), Drop: geo.Point(d.drop)}, geo.Trip{Pickup: geo.Point(o.Pickup), Drop: geo.Point(o.Drop)})
}

func distance(a, b point) float64 { return geo.DistanceMeters(a.Lat, a.Lng, b.Lat, b.Lng) }

// moveToward goes in a straight line, but not past the target.
func moveToward(from, to point, meters float64) point {
	d := distance(from, to)
	if d <= meters || d == 0 {
		return to
	}
	f := math.Max(0, meters/d)
	return point{Lat: from.Lat + (to.Lat-from.Lat)*f, Lng: from.Lng + (to.Lng-from.Lng)*f}
}

// sleep returns false if ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
