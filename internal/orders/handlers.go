package orders

import (
	"encoding/base64"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/delay"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

func (s *Service) writeOrder(w http.ResponseWriter, r *http.Request, status int, o db.Order) error {
	v, err := ViewOf(o)
	if err != nil {
		return err
	}
	p := s.progressOf(r.Context(), o)
	v.ETASeconds, v.DelayReason = p.ETASeconds, nil
	if p.DelayReason != delay.OnTime {
		v.DelayReason = (*string)(&p.DelayReason)
	}
	return httpx.WriteJSON(w, status, v)
}

func (s *Service) Create(w http.ResponseWriter, r *http.Request) error {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		return apierr.ErrIdempotencyKeyRequired
	}
	if len(key) > 255 {
		return httpx.FieldError("Idempotency-Key", "must be at most 255 characters")
	}
	req, err := httpx.Decode[createRequest](r)
	if err != nil {
		return err
	}
	p, _ := auth.From(r.Context())
	order, replayed, err := s.create(r.Context(), p.ID, key, req)
	if err != nil {
		return err
	}
	if replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	return s.writeOrder(w, r, http.StatusCreated, order)
}

func (s *Service) Get(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	p, _ := auth.From(r.Context())
	order, err := s.get(r.Context(), id, p)
	if err != nil {
		return err
	}
	return s.writeOrder(w, r, http.StatusOK, order)
}

type statusRequest struct {
	Status string `json:"status" validate:"required"`
	Reason string `json:"reason" validate:"max=500"`
}

func (s *Service) SetStatus(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	req, err := httpx.Decode[statusRequest](r)
	if err != nil {
		return err
	}
	to, err := parseStatus(req.Status)
	if err != nil {
		return err
	}
	p, _ := auth.From(r.Context())
	order, err := s.changeStatus(r.Context(), id, to, p, req.Reason)
	if err != nil {
		return err
	}
	return s.writeOrder(w, r, http.StatusOK, order)
}

func parseStatus(v string) (Status, error) {
	st := Status(strings.ToUpper(strings.TrimSpace(v)))
	if !slices.Contains(allStatuses, st) {
		return "", httpx.FieldError("status", "must be one of PLACED, ACCEPTED, READY, PICKED_UP, DELIVERED, CANCELLED")
	}
	return st, nil
}

type listResponse struct {
	Orders     []View  `json:"orders"`
	NextCursor *string `json:"next_cursor"`
}

// List shows each role its own orders; admins see all.
func (s *Service) List(w http.ResponseWriter, r *http.Request) error {
	limit, err := httpx.Limit(r)
	if err != nil {
		return err
	}
	// One extra row tells us whether there is a next page.
	params := db.ListOrdersParams{PageSize: limit + 1}
	p, _ := auth.From(r.Context())
	switch p.Role {
	case auth.Customer:
		params.CustomerID = &p.ID
	case auth.Restaurant:
		params.RestaurantID = &p.ID
	case auth.Rider:
		params.RiderID = &p.ID
	case auth.Admin:
	default:
		return apierr.ErrForbidden
	}
	if v := r.URL.Query().Get("status"); v != "" {
		st, err := parseStatus(v)
		if err != nil {
			return err
		}
		params.Status = (*string)(&st)
	}
	if v := r.URL.Query().Get("cursor"); v != "" {
		at, id, ok := parseCursor(v)
		if !ok {
			return httpx.FieldError("cursor", "is invalid")
		}
		params.BeforeAt, params.BeforeID = &at, &id
	}

	rows, err := s.store.ListOrders(r.Context(), params)
	if err != nil {
		return err
	}
	res := listResponse{Orders: []View{}}
	if len(rows) > int(limit) {
		rows = rows[:limit]
		c := makeCursor(rows[limit-1])
		res.NextCursor = &c
	}
	for _, o := range rows {
		v, err := ViewOf(o)
		if err != nil {
			return err
		}
		res.Orders = append(res.Orders, v)
	}
	return httpx.WriteJSON(w, http.StatusOK, res)
}

// The cursor holds created_at in microseconds (Postgres precision) and the id.
func makeCursor(o db.Order) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(o.CreatedAt.UnixMicro(), 10) + "_" + o.ID.String()))
}

func parseCursor(c string) (time.Time, uuid.UUID, bool) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	micros, idText, _ := strings.Cut(string(b), "_")
	n, err1 := strconv.ParseInt(micros, 10, 64)
	id, err2 := uuid.Parse(idText)
	return time.UnixMicro(n), id, err1 == nil && err2 == nil
}
