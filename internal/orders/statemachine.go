// Package orders creates orders and moves them through their life cycle.
package orders

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

type Status string

const (
	Placed    Status = "PLACED"
	Accepted  Status = "ACCEPTED"
	Ready     Status = "READY"
	PickedUp  Status = "PICKED_UP"
	Delivered Status = "DELIVERED"
	Cancelled Status = "CANCELLED"
)

var allStatuses = []Status{Placed, Accepted, Ready, PickedUp, Delivered, Cancelled}

// AllStatuses returns every status an order can have.
func AllStatuses() []Status { return slices.Clone(allStatuses) }

const (
	Unpaid        = "PENDING"
	Paid          = "PAID"
	RefundPending = "REFUND_PENDING"
)

// systemRole is for changes made by the server itself. No token can carry it.
const systemRole auth.Role = "system"

// Actor is who made a change; it's stored in order_events. ID is nil for the system.
type Actor struct {
	Role auth.Role
	ID   *uuid.UUID
}

var System = Actor{Role: systemRole}

// transitions is the whole state machine: from → to → who may do it. Anything not
// listed is illegal. Restaurants and admins may ask for ACCEPTED, but an unpaid
// order is refused, and payment itself accepts the order.
var transitions = map[Status]map[Status][]auth.Role{
	Placed: {
		Accepted:  {systemRole, auth.Restaurant, auth.Admin},
		Cancelled: {auth.Customer, auth.Restaurant, auth.Admin},
	},
	Accepted: {
		Ready:     {auth.Restaurant, auth.Admin},
		Cancelled: {auth.Restaurant, auth.Admin},
	},
	Ready: {
		PickedUp:  {auth.Rider},
		Cancelled: {auth.Admin},
	},
	PickedUp: {
		Delivered: {auth.Rider},
		Cancelled: {auth.Admin},
	},
}

// authorize decides whether role may move an order from → to. noop is true when
// the order is already there, which makes a client's retry safe.
//
// 403 means "your role can never ask for this status". 409 means "not from the
// status the order is in now".
func authorize(from, to Status, role auth.Role) (noop bool, err error) {
	reachable, roleCan := false, false
	for _, targets := range transitions {
		roles, ok := targets[to]
		reachable = reachable || ok
		roleCan = roleCan || slices.Contains(roles, role)
	}
	switch {
	case reachable && !roleCan:
		return false, apierr.ErrForbidden.WithMessage("a " + string(role) + " cannot set an order to " + string(to))
	case from == to && roleCan:
		return true, nil
	case !slices.Contains(transitions[from][to], role):
		return false, invalidTransition(from, to)
	}
	return false, nil
}

func invalidTransition(from, to Status) error {
	return apierr.ErrInvalidTransition.
		WithMessage("cannot move order from " + string(from) + " to " + string(to)).
		WithDetails(map[string]any{"from": from, "to": to})
}

// errStale means the order was no longer in the expected status.
var errStale = errors.New("order status changed concurrently")

// Transition is the only way an order's status changes. It must run inside a
// transaction (q is bound to it), so the status and its audit event are saved
// together. The caller publishes the change after commit.
func Transition(ctx context.Context, q *db.Queries, id uuid.UUID, from, to Status, by Actor, meta map[string]any) (db.Order, error) {
	order, err := q.TransitionOrder(ctx, db.TransitionOrderParams{ID: id, FromStatus: string(from), ToStatus: string(to)})
	if errors.Is(err, pgx.ErrNoRows) {
		return order, errStale
	}
	if err != nil {
		return order, err
	}
	return order, recordEvent(ctx, q, id, "STATUS", &from, &to, by, meta)
}

func recordEvent(ctx context.Context, q *db.Queries, id uuid.UUID, kind string, from, to *Status, by Actor, meta map[string]any) error {
	var metaJSON []byte
	if len(meta) > 0 {
		var err error
		if metaJSON, err = json.Marshal(meta); err != nil {
			return err
		}
	}
	return q.InsertOrderEvent(ctx, db.InsertOrderEventParams{
		OrderID: id, Type: kind, FromStatus: (*string)(from), ToStatus: (*string)(to),
		ActorRole: string(by.Role), ActorID: by.ID, Meta: metaJSON,
	})
}

// RecordEvent adds something other than a status change to the order's history.
func RecordEvent(ctx context.Context, q *db.Queries, id uuid.UUID, kind string, by Actor, meta map[string]any) error {
	return recordEvent(ctx, q, id, kind, nil, nil, by, meta)
}

// RecordPayment adds a PAYMENT event to the order's history.
func RecordPayment(ctx context.Context, q *db.Queries, id uuid.UUID, meta map[string]any) error {
	return RecordEvent(ctx, q, id, "PAYMENT", System, meta)
}
