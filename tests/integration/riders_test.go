//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
)

var here = map[string]any{"lat": 12.97, "lng": 77.59}

func ping(t *testing.T, r actor, body any) reply {
	t.Helper()
	return call(t, "POST", "/api/riders/"+r.ID+"/location", r.Token, body)
}

// ridersAt is the riders module with its clock moved forward, on the same databases.
func ridersAt(ahead time.Duration) *riders.Service {
	s := riders.NewService(st, rdb)
	s.Now = func() time.Time { return time.Now().Add(ahead) }
	return s
}

func location(lat, lng float64) riders.Location { return riders.Location{Lat: &lat, Lng: &lng} }

// wantOnline checks all three places that know whether a rider is online.
func wantOnline(t *testing.T, id string, want bool) {
	t.Helper()
	ctx := context.Background()
	inSet := func(key string) bool {
		err := rdb.ZScore(ctx, key, id).Err()
		if err != nil && !errors.Is(err, goredis.Nil) {
			t.Fatal(err)
		}
		return err == nil
	}
	pg := count(t, "SELECT count(*) FROM riders WHERE id = $1 AND status = 'ONLINE'", id) == 1
	if onMap, seen := inSet("riders:geo"), inSet("riders:lastseen"); pg != want || onMap != want || seen != want {
		t.Errorf("rider %s: postgres %v, map %v, lastseen %v; want all %v", id, pg, onMap, seen, want)
	}
}

func TestPingRules(t *testing.T) {
	w := newWorld(t)
	rider, other := w.Riders[0], w.Riders[1]
	if r := ping(t, rider, map[string]any{"lat": 12.9, "lng": 77.5, "heading": 90, "speed": 20}).want(t, 204, ""); r.body != nil {
		t.Errorf("a 204 has no body, got %v", r.body)
	}
	pos, err := rdb.GeoPos(context.Background(), "riders:geo", rider.ID).Result()
	if err != nil || pos[0] == nil || pos[0].Latitude < 12.899 || pos[0].Latitude > 12.901 {
		t.Errorf("position not saved: %v %v", pos, err)
	}

	ping(t, actor{ID: rider.ID, Token: other.Token}, here).want(t, 403, "FORBIDDEN")
	ping(t, actor{ID: rider.ID, Token: w.Customers[0].Token}, here).want(t, 403, "FORBIDDEN")
	ping(t, actor{ID: rider.ID}, here).want(t, 401, "UNAUTHENTICATED")
	for _, bad := range []map[string]any{
		{}, {"lat": 12.9}, {"lat": 91, "lng": 77.5}, {"lat": 12.9, "lng": 181}, {"lat": "x", "lng": 77.5},
		{"lat": 12.9, "lng": 77.5, "speed": 151}, {"lat": 12.9, "lng": 77.5, "speed": -1}, {"lat": 12.9, "lng": 77.5, "heading": 361},
	} {
		ping(t, rider, bad).want(t, 400, "VALIDATION_FAILED")
	}
	// Zero is a real place.
	ping(t, rider, map[string]any{"lat": 0, "lng": 0}).want(t, 204, "")
}

func TestSilentRiderGoesOfflineAndComesBack(t *testing.T) {
	w := newWorld(t)
	silent, active := w.Riders[0], w.Riders[1]
	ctx := context.Background()

	if err := ridersAt(55 * time.Second).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	wantOnline(t, silent.ID, true) // 55 seconds is not a minute

	later := ridersAt(65 * time.Second)
	if err := later.Ping(ctx, uuid.MustParse(active.ID), location(12.97, 77.59)); err != nil {
		t.Fatal(err)
	}
	if err := later.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	wantOnline(t, silent.ID, false)
	wantOnline(t, active.ID, true)

	ping(t, silent, here).want(t, 204, "")
	wantOnline(t, silent.ID, true)
}

// Pings and sweeps land at the same moment, over and over. Whoever wins, a rider
// who has just sent a ping must be online everywhere, never in only one place.
func TestPingRacingTheSweep(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	for round := 1; round <= 30; round++ {
		s := ridersAt(time.Duration(round) * 61 * time.Second) // everyone has been silent for 61 s
		errs := inParallel(4, func(i int) error {
			if i < 2 {
				return s.Ping(ctx, uuid.MustParse(w.Riders[i].ID), location(12.97, 77.59))
			}
			return ridersAt(time.Duration(round) * 61 * time.Second).Sweep(ctx)
		})
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		wantOnline(t, w.Riders[0].ID, true)
		wantOnline(t, w.Riders[1].ID, true)
		if t.Failed() {
			t.Fatalf("round %d", round)
		}
	}
}

func TestNormalPingDoesNotWritePostgres(t *testing.T) {
	w := newWorld(t)
	version := func() int { return count(t, "SELECT xmin::text::bigint FROM riders WHERE id = $1", w.Riders[0].ID) }
	before := version() // changes with every write to the row
	for range 5 {
		ping(t, w.Riders[0], here).want(t, 204, "")
	}
	if version() != before {
		t.Error("a ping from an online rider wrote to Postgres")
	}
}

func TestDeletedRiderIsNotPutOnTheMap(t *testing.T) {
	id := uuid.New()
	token, err := auth.NewTokens(jwtSecret).Issue(id, auth.Rider)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second ping must not slip through as "already online"
		ping(t, actor{ID: id.String(), Token: token}, here).want(t, 401, "UNAUTHENTICATED")
	}
	wantOnline(t, id.String(), false)
}

func TestPostgresFailureIsRetried(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	later := ridersAt(65 * time.Second)
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	id := w.Riders[0].ID
	exec("ALTER TABLE riders RENAME TO riders_broken")
	sweepErr := later.Sweep(ctx)
	pingErr := later.Ping(ctx, uuid.MustParse(id), location(12.97, 77.59))
	exec("ALTER TABLE riders_broken RENAME TO riders")
	if sweepErr == nil || pingErr == nil {
		t.Fatalf("expected errors, got %v and %v", sweepErr, pingErr)
	}

	if err := later.Sweep(ctx); err != nil { // nobody new to find, but the failed ones are remembered
		t.Fatal(err)
	}
	wantOnline(t, id, false)
	ping(t, w.Riders[0], here).want(t, 204, "")
	wantOnline(t, id, true)
}

func TestRebuildAfterARestart(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	order := w.paidOrder(t)
	setStatus(t, order, w.Restaurants[0].Token, "READY").want(t, 200, "")
	lost, ghost := w.Riders[0], w.Riders[1]
	if _, err := pool.Exec(ctx, "UPDATE orders SET rider_id = $1 WHERE id = $2", ghost.ID, order); err != nil {
		t.Fatal(err)
	}
	// Redis lost one rider; Postgres missed the other one coming online.
	rdb.ZRem(ctx, "riders:lastseen", lost.ID)
	rdb.ZRem(ctx, "riders:geo", lost.ID)
	if _, err := pool.Exec(ctx, "UPDATE riders SET status = 'OFFLINE' WHERE id = $1", ghost.ID); err != nil {
		t.Fatal(err)
	}

	if err := ridersAt(10 * time.Second).Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	for _, r := range w.Riders {
		wantOnline(t, r.ID, false)
		ping(t, r, here).want(t, 204, "")
		wantOnline(t, r.ID, true)
	}

	// The order is back, so pings from its rider now keep track of speed.
	if got := rdb.SMembers(ctx, "rider:"+ghost.ID+":orders").Val(); len(got) != 1 || got[0] != order {
		t.Errorf("rider's orders: %v", got)
	}
	if route := rdb.HGetAll(ctx, "order:"+order+":route").Val(); route["status"] != "READY" || route["pickup_lat"] == "" || route["ready_at"] == "" {
		t.Errorf("route: %v", route)
	}
	ping(t, ghost, map[string]any{"lat": 12.97, "lng": 77.59, "speed": 30}).want(t, 204, "")
	ping(t, ghost, map[string]any{"lat": 12.97, "lng": 77.59, "speed": 20}).want(t, 204, "")
	if v, err := rdb.HGet(ctx, "rider:"+ghost.ID+":loc", "speed").Float64(); err != nil || v < 26.9 || v > 27.1 {
		t.Errorf("speed %v %v, want 0.3 × 20 + 0.7 × 30 = 27", v, err)
	}
}

func TestSweepLoopStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { riders.NewService(st, rdb).Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
}
