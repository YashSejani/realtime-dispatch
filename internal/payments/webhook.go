package payments

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/YashSejani/realtime-dispatch/internal/events"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/orders"
	"github.com/YashSejani/realtime-dispatch/internal/store"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

const (
	maxWebhookBytes = 64 << 10
	typeSucceeded   = "payment.succeeded"
)

// What an event did, as stored in payment_events.outcome.
const (
	applied        = "APPLIED"
	amountMismatch = "AMOUNT_MISMATCH"
	orderCancelled = "ORDER_CANCELLED"
	ignored        = "IGNORED"
)

type envelope struct {
	ID   string `json:"id" validate:"required,max=255"`
	Type string `json:"type" validate:"required,max=100"`
}

type succeededEvent struct {
	Data struct {
		OrderID string  `json:"order_id" validate:"required,uuid_rfc4122"`
		Amount  float64 `json:"amount" validate:"gt=0,lte=1000000000"` // rupees, like the order's total
	} `json:"data"`
}

type response struct {
	Received bool         `json:"received"`
	Order    *orders.View `json:"order,omitempty"`
}

type Webhook struct {
	store  *store.Store
	events *events.Publisher
	secret string
}

func NewWebhook(s *store.Store, e *events.Publisher, secret string) *Webhook {
	return &Webhook{store: s, events: e, secret: secret}
}

func (h *Webhook) Handle(w http.ResponseWriter, r *http.Request) error {
	// The signature covers the exact bytes sent, so read them before parsing.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return apierr.ErrBodyTooLarge
		}
		return err
	}
	if err := verify(h.secret, r.Header.Get("X-Signature"), body, time.Now()); err != nil {
		return err
	}

	ev, err := httpx.DecodeFrom[envelope](bytes.NewReader(body))
	if err != nil {
		return err
	}
	if ev.Type != typeSucceeded {
		// A 2xx tells the provider to stop retrying an event we don't use.
		return httpx.WriteJSON(w, http.StatusOK, response{Received: true})
	}
	pay, err := httpx.DecodeFrom[succeededEvent](bytes.NewReader(body))
	if err != nil {
		return err
	}
	orderID, err := uuid.Parse(pay.Data.OrderID)
	if err != nil {
		return httpx.FieldError("data.order_id", "must be a UUID")
	}
	return h.succeeded(w, r, ev.ID, orderID, int64(math.Round(pay.Data.Amount*100)))
}

func (h *Webhook) succeeded(w http.ResponseWriter, r *http.Request, eventID string, orderID uuid.UUID, paise int64) error {
	ctx := r.Context()
	order, outcome, err := h.apply(ctx, eventID, orderID, paise)
	if err != nil {
		return err
	}
	switch outcome {
	case "":
		// Nothing was changed. The problem statement asks for replays to be rejected. A
		// provider that repeats an event because our first answer got lost sees from the
		// code that it was processed.
		return apierr.ErrDuplicateEvent.WithDetails(map[string]any{"event_id": eventID})
	case amountMismatch:
		slog.WarnContext(ctx, "payment amount mismatch", "order_id", orderID, "event_id", eventID,
			"paid_paise", paise, "total_paise", order.TotalPaise)
		return apierr.ErrAmountMismatch
	case applied:
		h.events.Status(ctx, order.ID, order.Status, order.UpdatedAt)
	}
	view, err := orders.ViewOf(order)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, response{Received: true, Order: &view})
}

// apply records the event and pays the order in one transaction, so there is never
// a recorded event without its effect, or the other way round. An empty outcome
// means the event id was already processed.
func (h *Webhook) apply(ctx context.Context, eventID string, orderID uuid.UUID, paise int64) (order db.Order, outcome string, err error) {
	err = h.store.WithTx(ctx, func(q *db.Queries) error {
		outcome = "" // WithTx may run this again
		var err error
		// The row lock makes events for one order run one at a time, so the decision
		// below can't be based on a status that is about to change.
		order, err = q.LockOrder(ctx, orderID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.ErrNotFound.WithMessage("order not found")
		}
		if err != nil {
			return err
		}

		result := decide(order, paise)
		rows, err := q.InsertPaymentEvent(ctx, db.InsertPaymentEventParams{
			EventID: eventID, OrderID: orderID, Type: typeSucceeded, AmountPaise: paise, Outcome: result,
		})
		if err != nil || rows == 0 {
			return err // 0 rows: a replay, so change nothing
		}
		outcome = result
		meta := map[string]any{"event_id": eventID, "amount_paise": paise, "outcome": result}
		if err := orders.RecordPayment(ctx, q, orderID, meta); err != nil {
			return err
		}

		switch result {
		case applied:
			if err := q.SetPaymentStatus(ctx, db.SetPaymentStatusParams{ID: orderID, PaymentStatus: orders.Paid}); err != nil {
				return err
			}
			order, err = orders.Transition(ctx, q, orderID, orders.Placed, orders.Accepted, orders.System, nil)
			return err
		case orderCancelled:
			if err := q.SetPaymentStatus(ctx, db.SetPaymentStatusParams{ID: orderID, PaymentStatus: orders.RefundPending}); err != nil {
				return err
			}
			order, err = q.GetOrder(ctx, orderID)
			return err
		}
		return nil
	})
	return order, outcome, err
}

// decide says what a successful payment means for the order in its current state.
func decide(o db.Order, paise int64) string {
	switch {
	case o.PaymentStatus != orders.Unpaid:
		return ignored // already paid by another event
	case paise != o.TotalPaise:
		return amountMismatch // the order stays payable by a correct event
	case o.Status == string(orders.Cancelled):
		return orderCancelled // the money arrived too late: refund it
	default:
		return applied
	}
}
