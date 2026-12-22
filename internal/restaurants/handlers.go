// Package restaurants lists restaurants and their menus.
package restaurants

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/store"
)

type menuItem struct {
	ID    uuid.UUID `json:"id"`
	Name  string    `json:"name"`
	Price float64   `json:"price"`
}

type restaurant struct {
	ID   uuid.UUID  `json:"id"`
	Name string     `json:"name"`
	Lat  float64    `json:"lat"`
	Lng  float64    `json:"lng"`
	Menu []menuItem `json:"menu"`
}

type Handler struct{ store *store.Store }

func NewHandler(s *store.Store) *Handler { return &Handler{store: s} }

func (h *Handler) List(w http.ResponseWriter, r *http.Request) error {
	limit, err := httpx.Limit(r)
	if err != nil {
		return err
	}
	rows, err := h.store.ListRestaurants(r.Context(), limit)
	if err != nil {
		return err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, x := range rows {
		ids[i] = x.ID
	}
	// One query for all menus, not one per restaurant.
	items, err := h.store.ListMenuItems(r.Context(), ids)
	if err != nil {
		return err
	}
	menus := map[uuid.UUID][]menuItem{}
	for _, m := range items {
		menus[m.RestaurantID] = append(menus[m.RestaurantID], menuItem{ID: m.ID, Name: m.Name, Price: float64(m.PricePaise) / 100})
	}
	out := make([]restaurant, len(rows))
	for i, x := range rows {
		out[i] = restaurant{ID: x.ID, Name: x.Name, Lat: x.Lat, Lng: x.Lng, Menu: menus[x.ID]}
		if out[i].Menu == nil {
			out[i].Menu = []menuItem{}
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"restaurants": out})
}
