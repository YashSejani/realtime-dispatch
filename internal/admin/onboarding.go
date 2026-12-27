package admin

import (
	"context"
	"crypto/rand"
	"math"
	"net/http"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

type restaurantRequest struct {
	Email string `json:"email" validate:"required,email,max=254"`
	// Left out, a random password is created and shown once in the reply.
	Password    string   `json:"password" validate:"omitempty,min=8,max=72"`
	Name        string   `json:"name" validate:"required,max=100"`
	Lat         *float64 `json:"lat" validate:"required,gte=-85,lte=85"`
	Lng         *float64 `json:"lng" validate:"required,gte=-180,lte=180"`
	AvgPrepSecs *int32   `json:"avg_prep_secs" validate:"omitnil,gte=60,lte=7200"`
	Menu        []struct {
		Name  string  `json:"name" validate:"required,max=100"`
		Price float64 `json:"price" validate:"gte=1,lte=5000"` // rupees
	} `json:"menu" validate:"max=100,dive"`
}

type riderRequest struct {
	Email string `json:"email" validate:"required,email,max=254"`
	// Left out, a random password is created and shown once in the reply.
	Password string `json:"password" validate:"omitempty,min=8,max=72"`
	Name     string `json:"name" validate:"required,max=100"`
	Capacity *int32 `json:"capacity" validate:"omitnil,gte=1,lte=5"`
}

type account struct {
	ID       uuid.UUID `json:"id"`
	Role     auth.Role `json:"role"`
	Email    string    `json:"email"`
	Password string    `json:"password,omitempty"` // only if we made it up
	Token    string    `json:"token"`
}

func (h *Handler) CreateRestaurant(w http.ResponseWriter, r *http.Request) error {
	req, err := httpx.Decode[restaurantRequest](r)
	if err != nil {
		return err
	}
	prep := int32(900)
	if req.AvgPrepSecs != nil {
		prep = *req.AvgPrepSecs
	}
	return h.create(w, r, auth.Restaurant, req.Email, req.Password, func(ctx context.Context, q *db.Queries, id uuid.UUID) error {
		if err := q.CreateRestaurant(ctx, db.CreateRestaurantParams{ID: id, Name: req.Name, Lat: *req.Lat, Lng: *req.Lng, AvgPrepSecs: prep}); err != nil {
			return err
		}
		menu := make([]db.CopyMenuItemsParams, len(req.Menu))
		for i, m := range req.Menu {
			menu[i] = db.CopyMenuItemsParams{ID: uuid.New(), RestaurantID: id, Name: m.Name, PricePaise: int64(math.Round(m.Price * 100))}
		}
		_, err := q.CopyMenuItems(ctx, menu)
		return err
	})
}

// CreateRider adds a rider. They are offline until their first ping.
func (h *Handler) CreateRider(w http.ResponseWriter, r *http.Request) error {
	req, err := httpx.Decode[riderRequest](r)
	if err != nil {
		return err
	}
	capacity := int32(2)
	if req.Capacity != nil {
		capacity = *req.Capacity
	}
	return h.create(w, r, auth.Rider, req.Email, req.Password, func(ctx context.Context, q *db.Queries, id uuid.UUID) error {
		return q.CreateRider(ctx, db.CreateRiderParams{ID: id, Name: req.Name, Capacity: capacity})
	})
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request, role auth.Role, email, password string,
	profile func(context.Context, *db.Queries, uuid.UUID) error) error {
	out := account{Role: role}
	if password == "" {
		password = rand.Text() // 26 random characters
		out.Password = password
	}
	a, err := h.auth.CreateAccount(r.Context(), role, email, password, profile)
	if err != nil {
		return err
	}
	out.ID, out.Email, out.Token = a.ID, a.Email, a.Token
	return httpx.WriteJSON(w, http.StatusCreated, out)
}
