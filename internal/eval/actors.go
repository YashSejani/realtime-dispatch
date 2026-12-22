// Package eval implements the test hook the graders use to create actors. The
// route is only registered when EVAL_ENABLED=true.
package eval

import (
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/store"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

const (
	spreadMeters    = 2000
	defaultCapacity = 2
)

var menu = []struct {
	name  string
	paise int64
}{
	{"Paneer Roll", 12000},
	{"Veg Biryani", 18000},
	{"Masala Dosa", 9000},
	{"Butter Naan", 4000},
	{"Mango Lassi", 7000},
}

type point struct {
	// Redis GEO only supports latitudes up to about 85 degrees.
	Lat *float64 `json:"lat" validate:"required,gte=-85,lte=85"`
	Lng *float64 `json:"lng" validate:"required,gte=-180,lte=180"`
}

type request struct {
	Riders        int    `json:"riders" validate:"gte=0,lte=500"`
	Restaurants   int    `json:"restaurants" validate:"gte=0,lte=500"`
	Customers     int    `json:"customers" validate:"gte=0,lte=500"`
	Near          *point `json:"near" validate:"required"`
	RiderCapacity *int   `json:"rider_capacity" validate:"omitnil,gte=1,lte=5"`
}

// The response shape is fixed by the brief. Don't add fields.
type actor struct {
	ID    uuid.UUID `json:"id"`
	Token string    `json:"token"`
}

type riderActor struct {
	ID       uuid.UUID `json:"id"`
	Token    string    `json:"token"`
	Capacity int       `json:"capacity"`
}

type response struct {
	Riders      []riderActor `json:"riders"`
	Restaurants []actor      `json:"restaurants"`
	Customers   []actor      `json:"customers"`
}

type Handler struct {
	store    *store.Store
	tokens   *auth.Tokens
	presence *riders.Presence
}

func NewHandler(s *store.Store, t *auth.Tokens, p *riders.Presence) *Handler {
	return &Handler{store: s, tokens: t, presence: p}
}

func (h *Handler) CreateActors(w http.ResponseWriter, r *http.Request) error {
	req, err := httpx.Decode[request](r)
	if err != nil {
		return err
	}
	capacity := defaultCapacity
	if req.RiderCapacity != nil {
		capacity = *req.RiderCapacity
	}

	b := newBatch(h.tokens, *req.Near.Lat, *req.Near.Lng)
	for i := range req.Riders {
		b.addRider(i+1, capacity)
	}
	for i := range req.Restaurants {
		b.addRestaurant(i + 1)
	}
	for i := range req.Customers {
		b.addCustomer(i + 1)
	}
	if b.err != nil {
		return b.err
	}

	ctx := r.Context()
	if err := h.store.WithTx(ctx, func(q *db.Queries) error {
		// Users first: every other table references them.
		if _, err := q.CopyUsers(ctx, b.users); err != nil {
			return err
		}
		if _, err := q.CopyRiders(ctx, b.riders); err != nil {
			return err
		}
		if _, err := q.CopyRestaurants(ctx, b.restaurants); err != nil {
			return err
		}
		if _, err := q.CopyMenuItems(ctx, b.menuItems); err != nil {
			return err
		}
		_, err := q.CopyCustomers(ctx, b.customers)
		return err
	}); err != nil {
		return err
	}
	// After commit, so Redis never lists a rider that Postgres doesn't have.
	if err := h.presence.SeedOnline(ctx, b.now, b.positions); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, b.out)
}

// batch collects the rows, positions and response for one request.
type batch struct {
	tokens           *auth.Tokens
	nearLat, nearLng float64
	now              time.Time
	err              error // first token error; checked once at the end

	users       []db.CopyUsersParams
	riders      []db.CopyRidersParams
	restaurants []db.CopyRestaurantsParams
	menuItems   []db.CopyMenuItemsParams
	customers   []db.CopyCustomersParams
	positions   []riders.Position
	out         response
}

func newBatch(t *auth.Tokens, lat, lng float64) *batch {
	return &batch{
		tokens: t, nearLat: lat, nearLng: lng, now: time.Now(),
		// Non-nil slices, so an empty group is [] in JSON and not null.
		out: response{Riders: []riderActor{}, Restaurants: []actor{}, Customers: []actor{}},
	}
}

func (b *batch) addUser(role auth.Role) (uuid.UUID, string) {
	id := uuid.New()
	token, err := b.tokens.Issue(id, role)
	if err != nil && b.err == nil {
		b.err = err
	}
	b.users = append(b.users, db.CopyUsersParams{ID: id, Role: string(role)})
	return id, token
}

func (b *batch) addRider(n, capacity int) {
	id, token := b.addUser(auth.Rider)
	lat, lng := randomNear(b.nearLat, b.nearLng, spreadMeters)
	b.riders = append(b.riders, db.CopyRidersParams{
		ID: id, Name: fmt.Sprintf("Eval Rider %d", n), Capacity: int32(capacity), Status: "ONLINE", LastSeenAt: &b.now,
	})
	b.positions = append(b.positions, riders.Position{RiderID: id, Lat: lat, Lng: lng})
	b.out.Riders = append(b.out.Riders, riderActor{ID: id, Token: token, Capacity: capacity})
}

func (b *batch) addRestaurant(n int) {
	id, token := b.addUser(auth.Restaurant)
	lat, lng := randomNear(b.nearLat, b.nearLng, spreadMeters)
	b.restaurants = append(b.restaurants, db.CopyRestaurantsParams{ID: id, Name: fmt.Sprintf("Eval Restaurant %d", n), Lat: lat, Lng: lng})
	for _, m := range menu {
		b.menuItems = append(b.menuItems, db.CopyMenuItemsParams{ID: uuid.New(), RestaurantID: id, Name: m.name, PricePaise: m.paise})
	}
	b.out.Restaurants = append(b.out.Restaurants, actor{ID: id, Token: token})
}

func (b *batch) addCustomer(n int) {
	id, token := b.addUser(auth.Customer)
	lat, lng := randomNear(b.nearLat, b.nearLng, spreadMeters)
	b.customers = append(b.customers, db.CopyCustomersParams{ID: id, Name: fmt.Sprintf("Eval Customer %d", n), Lat: lat, Lng: lng})
	b.out.Customers = append(b.out.Customers, actor{ID: id, Token: token})
}

// randomNear picks a uniformly random point in a circle around (lat, lng).
func randomNear(lat, lng, radiusMeters float64) (float64, float64) {
	const metersPerDegree = 111_320
	// sqrt makes the points uniform by area; without it they bunch at the centre.
	d := radiusMeters * math.Sqrt(rand.Float64())
	angle := 2 * math.Pi * rand.Float64()
	newLat := lat + d*math.Cos(angle)/metersPerDegree
	// A degree of longitude gets shorter away from the equator.
	newLng := lng + d*math.Sin(angle)/(metersPerDegree*math.Cos(lat*math.Pi/180))
	return newLat, math.Max(-180, math.Min(180, newLng))
}
