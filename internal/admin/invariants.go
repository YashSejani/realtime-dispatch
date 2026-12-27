// Package admin has the endpoints for operations staff.
package admin

import (
	"net/http"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/store"
)

type Handler struct {
	store *store.Store
	auth  *auth.Service
}

func NewHandler(s *store.Store, a *auth.Service) *Handler { return &Handler{store: s, auth: a} }

type invariants struct {
	OK         bool             `json:"ok"`
	Violations map[string]int64 `json:"violations"`
	Checked    map[string]int64 `json:"checked"`
}

// Invariants proves on the running system that no order has two riders and no rider
// carries too much.
func (h *Handler) Invariants(w http.ResponseWriter, r *http.Request) error {
	c, err := h.store.CheckInvariants(r.Context())
	if err != nil {
		return err
	}
	out := invariants{OK: true, Violations: map[string]int64{
		"double_assignments":       c.DoubleAssignments,
		"riders_over_capacity":     c.RidersOverCapacity,
		"wrong_rider_loads":        c.WrongRiderLoads,
		"riders_without_accept":    c.RidersWithoutAccept,
		"offers_on_settled_orders": c.OffersOnSettledOrders,
		"unpaid_orders_moving":     c.UnpaidOrdersMoving,
	}, Checked: map[string]int64{"orders": c.OrdersChecked, "riders": c.RidersChecked}}
	for _, n := range out.Violations {
		out.OK = out.OK && n == 0
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}
