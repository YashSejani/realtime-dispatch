package orders

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/geo"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

const (
	baseDeliveryFeePaise = 3000
	defaultMealPaise     = 25000
	maxDropMeters        = 15_000
)

// createRequest is lenient about what may be left out, because the brief doesn't
// fix this body. What is sent is checked strictly.
type createRequest struct {
	RestaurantID string        `json:"restaurant_id" validate:"required,uuid_rfc4122"`
	Items        []itemRequest `json:"items" validate:"omitnil,min=1,max=20,dive"`
	Drop         *dropRequest  `json:"drop" validate:"omitnil"`
}

type itemRequest struct {
	MenuItemID *string  `json:"menu_item_id" validate:"omitnil,uuid_rfc4122"`
	Name       string   `json:"name" validate:"required_without=MenuItemID,max=100"`
	Qty        *int64   `json:"qty" validate:"omitnil,gte=1,lte=20"`
	Price      *float64 `json:"price" validate:"omitnil,gte=1,lte=5000"` // rupees; ignored for menu items
}

type dropRequest struct {
	Lat *float64 `json:"lat" validate:"required,gte=-90,lte=90"`
	Lng *float64 `json:"lng" validate:"required,gte=-180,lte=180"`
}

// hash identifies the request's meaning. It's taken from the parsed struct, so
// spacing and field order don't matter.
func (r createRequest) hash() (string, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// create returns the order for this key. replayed is true if it already existed.
func (s *Service) create(ctx context.Context, customerID uuid.UUID, key string, req createRequest) (order db.Order, replayed bool, err error) {
	hash, err := req.hash()
	if err != nil {
		return order, false, err
	}

	// A normal retry ends here. It's only a shortcut: it also keeps a retry working
	// if the menu changed since. The unique index below is what prevents duplicates.
	order, err = s.replay(ctx, customerID, key, hash)
	if err == nil || !errors.Is(err, pgx.ErrNoRows) {
		return order, err == nil, err
	}

	params, err := s.price(ctx, customerID, req)
	if err != nil {
		return order, false, err
	}
	params.IdempotencyKey, params.RequestHash = key, hash

	created := false
	err = s.store.WithTx(ctx, func(q *db.Queries) error {
		created = false // WithTx may run this again
		var err error
		order, err = q.InsertOrder(ctx, params)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // a copy of this request won the race
		}
		if err != nil {
			return err
		}
		created = true
		placed := Placed
		return recordEvent(ctx, q, order.ID, "STATUS", nil, &placed, Actor{Role: auth.Customer, ID: &customerID}, nil)
	})
	if err != nil || created {
		return order, false, err
	}
	order, err = s.replay(ctx, customerID, key, hash)
	return order, err == nil, err
}

// replay finds the order made with this key. It returns pgx.ErrNoRows if there is none.
func (s *Service) replay(ctx context.Context, customerID uuid.UUID, key, hash string) (db.Order, error) {
	order, err := s.store.GetOrderByKey(ctx, db.GetOrderByKeyParams{CustomerID: customerID, IdempotencyKey: key})
	if err == nil && order.RequestHash != hash {
		return db.Order{}, apierr.ErrIdempotencyKeyReused
	}
	return order, err
}

// price fills in defaults and works out the total. The client never sends one.
func (s *Service) price(ctx context.Context, customerID uuid.UUID, req createRequest) (db.InsertOrderParams, error) {
	var p db.InsertOrderParams
	restaurantID, err := uuid.Parse(req.RestaurantID)
	if err != nil {
		return p, httpx.FieldError("restaurant_id", "must be a UUID")
	}
	restaurant, err := s.store.GetRestaurant(ctx, restaurantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, apierr.ErrNotFound.WithMessage("restaurant not found")
	}
	if err != nil {
		return p, err
	}

	lat, lng, err := s.dropPoint(ctx, customerID, req.Drop)
	if err != nil {
		return p, err
	}
	if geo.DistanceMeters(restaurant.Lat, restaurant.Lng, lat, lng) > maxDropMeters {
		return p, httpx.FieldError("drop", "must be within 15 km of the restaurant")
	}

	lines, err := s.lines(ctx, restaurantID, req.Items)
	if err != nil {
		return p, err
	}
	var items int64
	for _, l := range lines {
		items += l.PricePaise * l.Qty
	}
	itemsJSON, err := json.Marshal(lines)
	if err != nil {
		return p, err
	}
	// Saved with the order, so the total never changes afterwards.
	multiplier := s.surge.At(ctx, restaurant.Lat, restaurant.Lng)
	fee := int64(math.Round(baseDeliveryFeePaise * multiplier))
	return db.InsertOrderParams{
		ID: uuid.New(), CustomerID: customerID, RestaurantID: restaurantID,
		ItemsPaise: items, DeliveryFeePaise: fee, TotalPaise: items + fee,
		SurgeMultiplier: multiplier, Items: itemsJSON, DropLat: lat, DropLng: lng,
	}, nil
}

func (s *Service) dropPoint(ctx context.Context, customerID uuid.UUID, drop *dropRequest) (lat, lng float64, err error) {
	if drop != nil {
		return *drop.Lat, *drop.Lng, nil
	}
	c, err := s.store.GetCustomer(ctx, customerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, apierr.ErrUnauthenticated // valid token, but the account is gone
	}
	return c.Lat, c.Lng, err
}

func (s *Service) lines(ctx context.Context, restaurantID uuid.UUID, items []itemRequest) ([]line, error) {
	if items == nil {
		return []line{{Name: "Meal", Qty: 1, PricePaise: defaultMealPaise}}, nil
	}
	menu, err := s.menuFor(ctx, restaurantID, items)
	if err != nil {
		return nil, err
	}
	lines := make([]line, len(items))
	for i, it := range items {
		l := line{Name: it.Name, Qty: 1, PricePaise: defaultMealPaise}
		if it.Qty != nil {
			l.Qty = *it.Qty
		}
		if it.Price != nil {
			l.PricePaise = int64(math.Round(*it.Price * 100))
		}
		if it.MenuItemID != nil {
			// The menu's name and price always win over what the client sent.
			m, ok := menu[uuid.MustParse(*it.MenuItemID)]
			if !ok {
				return nil, httpx.FieldError(fmt.Sprintf("items[%d].menu_item_id", i), "is not on this restaurant's menu")
			}
			l.MenuItemID, l.Name, l.PricePaise = &m.ID, m.Name, m.PricePaise
		}
		lines[i] = l
	}
	return lines, nil
}

// menuFor loads every menu item in the request with one query.
func (s *Service) menuFor(ctx context.Context, restaurantID uuid.UUID, items []itemRequest) (map[uuid.UUID]db.MenuItem, error) {
	var ids []uuid.UUID
	for i, it := range items {
		if it.MenuItemID == nil {
			continue
		}
		id, err := uuid.Parse(*it.MenuItemID)
		if err != nil {
			return nil, httpx.FieldError(fmt.Sprintf("items[%d].menu_item_id", i), "must be a UUID")
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.store.GetMenuItems(ctx, db.GetMenuItemsParams{RestaurantID: restaurantID, Ids: ids})
	if err != nil {
		return nil, err
	}
	menu := make(map[uuid.UUID]db.MenuItem, len(rows))
	for _, m := range rows {
		menu[m.ID] = m
	}
	return menu, nil
}
