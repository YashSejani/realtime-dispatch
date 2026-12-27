package orders

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

// line is one item as stored in orders.items. The price is copied from the menu,
// so a later menu change doesn't alter old orders.
type line struct {
	MenuItemID *uuid.UUID `json:"menu_item_id,omitempty"`
	Name       string     `json:"name"`
	Qty        int64      `json:"qty"`
	PricePaise int64      `json:"price_paise"`
}

type itemView struct {
	MenuItemID *uuid.UUID `json:"menu_item_id,omitempty"`
	Name       string     `json:"name"`
	Qty        int64      `json:"qty"`
	Price      float64    `json:"price"`
}

type pointView struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

// View is the order as clients see it. Money is in rupees.
type View struct {
	ID              uuid.UUID  `json:"id"`
	Status          string     `json:"status"`
	Total           float64    `json:"total"`
	PaymentStatus   string     `json:"payment_status"`
	CustomerID      uuid.UUID  `json:"customer_id"`
	RestaurantID    uuid.UUID  `json:"restaurant_id"`
	RiderID         *uuid.UUID `json:"rider_id"`
	Items           []itemView `json:"items"`
	ItemsTotal      float64    `json:"items_total"`
	DeliveryFee     float64    `json:"delivery_fee"`
	SurgeMultiplier float64    `json:"surge_multiplier"`
	Drop            pointView  `json:"drop"`
	DelayReason     *string    `json:"delay_reason"`
	// ETASeconds is only worked out for a single order, not in lists.
	ETASeconds  *int64     `json:"eta_seconds"`
	CreatedAt   time.Time  `json:"created_at"`
	PaidAt      *time.Time `json:"paid_at"`
	AcceptedAt  *time.Time `json:"accepted_at"`
	ReadyAt     *time.Time `json:"ready_at"`
	AssignedAt  *time.Time `json:"assigned_at"`
	PickedUpAt  *time.Time `json:"picked_up_at"`
	DeliveredAt *time.Time `json:"delivered_at"`
	CancelledAt *time.Time `json:"cancelled_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

func rupees(paise int64) float64 { return float64(paise) / 100 }

func ViewOf(o db.Order) (View, error) {
	var lines []line
	if err := json.Unmarshal(o.Items, &lines); err != nil {
		return View{}, err
	}
	items := make([]itemView, len(lines))
	for i, l := range lines {
		items[i] = itemView{MenuItemID: l.MenuItemID, Name: l.Name, Qty: l.Qty, Price: rupees(l.PricePaise)}
	}
	return View{
		ID: o.ID, Status: o.Status, Total: rupees(o.TotalPaise), PaymentStatus: o.PaymentStatus,
		CustomerID: o.CustomerID, RestaurantID: o.RestaurantID, RiderID: o.RiderID,
		Items: items, ItemsTotal: rupees(o.ItemsPaise), DeliveryFee: rupees(o.DeliveryFeePaise),
		SurgeMultiplier: o.SurgeMultiplier, Drop: pointView{o.DropLat, o.DropLng}, DelayReason: o.DelayReason,
		CreatedAt: o.CreatedAt, PaidAt: o.PaidAt, AcceptedAt: o.AcceptedAt, ReadyAt: o.ReadyAt,
		AssignedAt: o.AssignedAt, PickedUpAt: o.PickedUpAt, DeliveredAt: o.DeliveredAt,
		CancelledAt: o.CancelledAt, UpdatedAt: o.UpdatedAt,
	}, nil
}
