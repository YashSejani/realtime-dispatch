// The simulator runs a busy evening against a server, through the public API only:
// customers order and pay, restaurants cook, riders drive around, answer offers and
// deliver. Some riders are too slow or say no. At the end it reports whether any
// promise was broken, and exits with 1 if so.
//
//	go run ./cmd/simulator -base http://localhost:8080
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"github.com/YashSejani/realtime-dispatch/internal/payments"
)

type options struct {
	base           string
	orders, riders int
	duration       time.Duration // new orders arrive during this time
	drain          time.Duration // then this long to finish them
	speedKmh       float64
	secret         string
	email, pass    string
}

func main() {
	_ = godotenv.Load() // for the webhook secret and the admin login
	var o options
	flag.StringVar(&o.base, "base", "http://localhost:8080", "server to test")
	flag.IntVar(&o.orders, "orders", 300, "number of orders")
	flag.IntVar(&o.riders, "riders", 100, "number of riders (up to 500)")
	flag.DurationVar(&o.duration, "duration", 2*time.Minute, "time over which the orders arrive")
	flag.DurationVar(&o.drain, "drain", 4*time.Minute, "longest time to wait for the last deliveries")
	flag.Float64Var(&o.speedKmh, "speed", 250, "rider speed in km/h; about 10 times real life, so a run takes minutes")
	flag.Parse()
	o.secret = os.Getenv("WEBHOOK_SECRET")
	if o.secret == "" {
		o.secret = "whsec_aiopen_r2_test" // the public test secret from the brief
	}
	o.email, o.pass = os.Getenv("ADMIN_EMAIL"), os.Getenv("ADMIN_PASSWORD")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ok, err := simulate(ctx, o, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "simulator:", err)
		os.Exit(1)
	}
	if !ok {
		os.Exit(1)
	}
}

type actor struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

type order struct {
	ID          string     `json:"id"`
	Status      string     `json:"status"`
	Total       float64    `json:"total"`
	Surge       float64    `json:"surge_multiplier"`
	RiderID     *string    `json:"rider_id"`
	DelayReason *string    `json:"delay_reason"`
	ReadyAt     *time.Time `json:"ready_at"`
	AssignedAt  *time.Time `json:"assigned_at"`
}

type simulation struct {
	options
	api         *client
	stats       *stats
	admin       string // token; empty without an admin login
	restaurants []actor
	customers   []actor

	mu     sync.Mutex
	owner  map[string]actor  // order id → its customer
	taken  map[string]string // order id → rider
	done   map[string]bool   // delivered
	failed int               // orders that could not be created or cooked
}

func simulate(ctx context.Context, o options, out io.Writer) (ok bool, err error) {
	st := newStats()
	s := &simulation{options: o, stats: st, api: newClient(o.base, st),
		owner: map[string]actor{}, taken: map[string]string{}, done: map[string]bool{}}

	var admin struct{ Token string }
	if o.pass != "" && s.api.call(ctx, "POST", "/api/auth/login", "", map[string]string{"email": o.email, "password": o.pass}, &admin) == 200 {
		s.admin = admin.Token
	} else {
		fmt.Fprintln(out, "No admin login (ADMIN_EMAIL, ADMIN_PASSWORD), so the server's own safety report is skipped.")
	}

	// A random town, so that other tests on the same server aren't disturbed.
	town := point{Lat: 10 + 20*rand.Float64(), Lng: 73 + 14*rand.Float64()}
	var actors struct {
		Riders                 []*rider
		Restaurants, Customers []actor
	}
	if code := s.api.call(ctx, "POST", "/api/eval/actors", "", map[string]any{
		"riders": o.riders, "restaurants": 20, "customers": 50, "near": town, "rider_capacity": 2,
	}, &actors); code != 201 {
		return false, fmt.Errorf("creating the actors failed with HTTP %d; is EVAL_ENABLED=true?", code)
	}
	s.restaurants, s.customers = actors.Restaurants, actors.Customers
	fmt.Fprintf(out, "%d orders over %s, %d riders, against %s\n", o.orders, o.duration, o.riders, o.base)

	start := time.Now()
	runCtx, stopRiders := context.WithCancel(ctx)
	defer stopRiders()
	var riders, orders sync.WaitGroup
	for _, r := range actors.Riders {
		r.sim, r.speedKmh = s, o.speedKmh
		r.pos = point{Lat: town.Lat + 0.03*(rand.Float64()-0.5), Lng: town.Lng + 0.03*(rand.Float64()-0.5)}
		riders.Go(func() { r.run(runCtx) })
	}
	for i := range o.orders {
		orders.Go(func() {
			if sleep(ctx, o.duration*time.Duration(i)/time.Duration(o.orders)) {
				s.placeOrder(ctx, i)
			}
		})
	}
	s.watch(ctx, out, start)
	orders.Wait()
	stopRiders()
	riders.Wait()
	if ctx.Err() != nil {
		return false, errors.New("interrupted")
	}
	return s.report(ctx, out, time.Since(start)), nil
}

// watch prints the progress and checks the server's safety report during the run,
// because a problem could appear and disappear again before the end.
func (s *simulation) watch(ctx context.Context, out io.Writer, start time.Time) {
	for sleep(ctx, 2*time.Second) {
		elapsed := time.Since(start)
		s.mu.Lock()
		created, assigned, delivered, failed := len(s.owner), len(s.taken), len(s.done), s.failed
		s.mu.Unlock()
		if int(elapsed.Seconds())%10 < 2 {
			fmt.Fprintf(out, "%4.0fs  created %d, assigned %d, delivered %d\n", elapsed.Seconds(), created, assigned, delivered)
			s.checkInvariants(ctx)
		}
		if delivered+failed >= s.orders || elapsed > s.duration+s.drain {
			return
		}
	}
}

// placeOrder is one order from the customer's tap to food on the counter.
func (s *simulation) placeOrder(ctx context.Context, i int) {
	customer, kitchen := s.customers[i%len(s.customers)], s.restaurants[rand.IntN(len(s.restaurants))]
	body, key := map[string]any{"restaurant_id": kitchen.ID}, fmt.Sprintf("sim-%d", i)
	var o order
	if !s.expect(ctx, "create order", s.api.call(ctx, "POST", "/api/orders", customer.Token, body, &o, "Idempotency-Key", key), 201) {
		s.giveUp()
		return
	}
	s.mu.Lock()
	s.owner[o.ID] = customer
	s.mu.Unlock()
	if o.Surge > 1 {
		s.stats.add("orders with a surge price")
	}

	if rand.Float64() < 0.1 { // an impatient customer taps twice
		var again order
		if s.api.call(ctx, "POST", "/api/orders", customer.Token, body, &again, "Idempotency-Key", key) == 201 && again.ID != o.ID {
			s.stats.violation("one idempotency key created two orders")
		}
		s.stats.add("orders sent twice")
	}
	if !s.expect(ctx, "payment webhook", s.pay(ctx, o), 200, 409) { // 409: our first try worked, but its answer got lost
		s.giveUp()
		return
	}
	if rand.Float64() < 0.1 { // the provider sends the event again
		if s.expect(ctx, "repeated webhook", s.pay(ctx, o), 409) {
			s.stats.add("repeated webhooks refused with 409")
		}
	}
	sleep(ctx, 2*time.Second+time.Duration(rand.Int64N(int64(4*time.Second)))) // cooking
	code := s.api.call(ctx, "POST", "/api/orders/"+o.ID+"/status", kitchen.Token, map[string]string{"status": "READY"}, nil)
	if !s.expect(ctx, "READY", code, 200) {
		s.giveUp()
	}
}

func (s *simulation) giveUp() { s.mu.Lock(); s.failed++; s.mu.Unlock() }

func (s *simulation) pay(ctx context.Context, o order) int {
	body, _ := json.Marshal(map[string]any{"id": "evt-sim-" + o.ID, "type": "payment.succeeded",
		"data": map[string]any{"order_id": o.ID, "amount": o.Total}})
	return s.api.call(ctx, "POST", "/api/payments/webhook", "", body, nil, "X-Signature", payments.Sign(s.secret, time.Now(), body))
}

func (s *simulation) assigned(orderID, riderID string) {
	s.mu.Lock()
	first, twice := s.taken[orderID]
	s.taken[orderID] = riderID
	s.mu.Unlock()
	if twice && first != riderID {
		s.stats.violation("order %s was given to two riders", orderID)
	}
}

func (s *simulation) delivered(orderID string) { s.mu.Lock(); s.done[orderID] = true; s.mu.Unlock() }

// expect records an answer that should not happen. Code 0 was already counted by the
// client, try by try.
func (s *simulation) expect(ctx context.Context, what string, code int, want ...int) bool {
	if slices.Contains(want, code) {
		return true
	}
	if code != 0 && ctx.Err() == nil {
		s.stats.failure(fmt.Sprintf("%s: unexpected HTTP %d", what, code))
	}
	return false
}

func (s *simulation) checkInvariants(ctx context.Context) {
	if s.admin == "" {
		return
	}
	var res struct {
		OK         bool
		Violations map[string]int
	}
	if s.api.call(ctx, "GET", "/api/admin/invariants", s.admin, nil, &res) != 200 {
		return
	}
	s.stats.add("safety reports from the server")
	if !res.OK {
		s.stats.violation("the server's safety report found %v", res.Violations)
	}
}

func (s *simulation) report(ctx context.Context, out io.Writer, took time.Duration) bool {
	var waits []time.Duration
	unfinished := map[string]int{}
	assigned, unassigned := 0, 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	limit := make(chan struct{}, 20)
	for id, customer := range s.owner {
		wg.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			var o order
			ok := s.api.call(ctx, "GET", "/api/orders/"+id, customer.Token, nil, &o) == 200
			mu.Lock()
			defer mu.Unlock()
			switch {
			case !ok:
				unfinished["could not be read"]++
				return
			case o.AssignedAt != nil && o.ReadyAt != nil:
				assigned++
				waits = append(waits, o.AssignedAt.Sub(*o.ReadyAt))
			default:
				unassigned++
			}
			if o.Status != "DELIVERED" {
				why := "no reason given"
				if o.DelayReason != nil {
					why = *o.DelayReason
				} else if o.RiderID != nil {
					why = "has a rider"
				}
				unfinished[o.Status+", "+why]++
			}
			if s.done[id] && o.Status != "DELIVERED" {
				s.stats.violation("order %s was delivered but is %s", id, o.Status)
			}
		})
	}
	wg.Wait()
	s.checkInvariants(ctx)
	s.cleanUp(ctx)

	fmt.Fprintf(out, "\n--- Report (%s) ---\n", took.Round(time.Second))
	fmt.Fprintf(out, "Orders: %d created, %d assigned, %d delivered\n", len(s.owner), assigned, len(s.done))
	fmt.Fprintf(out, "Time from READY to a rider accepting: p50 %.1fs, p95 %.1fs, slowest %.1fs\n",
		percentile(waits, 50).Seconds(), percentile(waits, 95).Seconds(), percentile(waits, 100).Seconds())
	fmt.Fprintf(out, "Requests: %d (%.0f per second), p50 %d ms, p95 %d ms\n", len(s.stats.requests), float64(len(s.stats.requests))/took.Seconds(),
		percentile(s.stats.requests, 50).Milliseconds(), percentile(s.stats.requests, 95).Milliseconds())
	printCounts(out, s.stats.counts)
	if len(unfinished) > 0 {
		fmt.Fprintln(out, "Not delivered:")
		printCounts(out, unfinished)
	}
	if len(s.stats.failures) > 0 {
		fmt.Fprintln(out, "Failed or unexpected answers:")
		printCounts(out, s.stats.failures)
	}
	if len(s.stats.violations) > 0 {
		fmt.Fprintf(out, "BROKEN PROMISES: %d\n  %s\n", len(s.stats.violations), strings.Join(s.stats.violations, "\n  "))
		return false
	}
	fmt.Fprintln(out, "Broken promises: 0 (no order with two riders, no rider over capacity, no late accept)")
	if len(s.done) != s.orders {
		fmt.Fprintf(out, "FAILED: only %d of %d orders were delivered\n", len(s.done), s.orders)
		return false
	}
	return true
}

// cleanUp cancels what is left, so riders of the next test aren't offered old orders.
func (s *simulation) cleanUp(ctx context.Context) {
	if s.admin == "" {
		return
	}
	for id := range s.owner {
		if !s.done[id] {
			s.api.call(ctx, "POST", "/api/orders/"+id+"/status", s.admin, map[string]string{"status": "CANCELLED", "reason": "simulator clean-up"}, nil)
		}
	}
}
