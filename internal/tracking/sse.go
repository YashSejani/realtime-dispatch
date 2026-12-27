package tracking

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/eta"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/orders"
)

const (
	heartbeatEvery = 15 * time.Second
	writeTimeout   = 10 * time.Second
)

type Handler struct {
	hub    *Hub
	orders *orders.Service
}

func NewHandler(h *Hub, o *orders.Service) *Handler { return &Handler{hub: h, orders: o} }

type location struct {
	Lat float64   `json:"lat"`
	Lng float64   `json:"lng"`
	At  time.Time `json:"at"`
}

type arrival struct {
	ETASeconds *int64     `json:"eta_seconds"`
	ETAAt      *time.Time `json:"eta_at"`
	Phase      eta.Phase  `json:"phase,omitempty"`
}

type snapshot struct {
	OrderID  uuid.UUID  `json:"order_id"`
	Status   string     `json:"status"`
	RiderID  *uuid.UUID `json:"rider_id"`
	Location *location  `json:"location"`
	arrival
}

type etaEvent struct {
	OrderID uuid.UUID `json:"order_id"`
	arrival
}

// Track streams an order as server-sent events: first a snapshot of how things are
// now, then every change, until the order is delivered or cancelled.
func (h *Handler) Track(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	user, _ := auth.From(r.Context())

	// Subscribe first and read second. The other way round, a change between the two
	// would be lost.
	c := h.hub.subscribe(id)
	defer h.hub.unsubscribe(id, c)
	now, err := h.orders.Progress(r.Context(), id, user)
	if err != nil {
		return err
	}
	// Browsers reconnect whenever a stream ends. 204 is the standard way to say stop.
	if now.Finished() && r.Header.Get("Last-Event-ID") != "" {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}

	s := newStream(w)
	if err := s.send("snapshot", snapshotOf(now)); err != nil || now.Finished() {
		return nil // from here on the response has started, so errors just end it
	}
	h.follow(r.Context(), s, c, now.Order.UpdatedAt, id, user)
	return nil
}

func (h *Handler) follow(ctx context.Context, s *stream, c *client, last time.Time, id uuid.UUID, user auth.Principal) {
	heartbeat := time.NewTicker(heartbeatEvery)
	defer heartbeat.Stop()
	for {
		var err error
		select {
		case <-ctx.Done(): // the customer closed the app
			return
		case <-heartbeat.C: // keeps proxies from closing a quiet connection
			err = s.write(": heartbeat\n\n")
		case e, open := <-c.events:
			if !open {
				return
			}
			if e.Event != "status" && e.Event != "assigned" && e.Event != "released" {
				err = s.send(e.Event, e.Data)
				break
			}
			var change struct {
				Status string
				At     time.Time
			}
			if json.Unmarshal(e.Data, &change) != nil || !change.At.After(last) {
				break // the snapshot or an earlier event already included it
			}
			last = change.At
			if err = s.send(e.Event, e.Data); err != nil {
				return
			}
			if change.Status == string(orders.Delivered) || change.Status == string(orders.Cancelled) {
				return
			}
			// A new status changes the arrival time; don't wait for the next ping.
			if p, perr := h.orders.Progress(ctx, id, user); perr == nil && p.ETASeconds != nil {
				err = s.send("eta", etaEvent{OrderID: id, arrival: arrivalOf(p)})
			}
		}
		if err != nil {
			return
		}
	}
}

func arrivalOf(p orders.Progress) arrival {
	return arrival{ETASeconds: p.ETASeconds, ETAAt: p.ETAAt, Phase: p.Phase}
}

func snapshotOf(p orders.Progress) snapshot {
	out := snapshot{OrderID: p.Order.ID, Status: p.Order.Status, RiderID: p.Order.RiderID, arrival: arrivalOf(p)}
	if p.Rider != nil {
		out.Location = &location{Lat: p.Rider.Lat, Lng: p.Rider.Lng, At: p.Rider.At}
	}
	return out
}

// stream writes the server-sent events format.
type stream struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func newStream(w http.ResponseWriter) *stream {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no") // tells proxies to pass events on immediately
	s := &stream{w: w, rc: http.NewResponseController(w)}
	// The server's normal time limits would cut the stream after seconds.
	_ = s.rc.SetReadDeadline(time.Time{})
	return s
}

func (s *stream) send(name string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return s.write(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", time.Now().UnixMilli(), name, b))
}

func (s *stream) write(text string) error {
	// A new limit for each write: a stream may last for hours, but a phone that
	// vanished must not block us.
	_ = s.rc.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := s.w.Write([]byte(text)); err != nil {
		return err
	}
	return s.rc.Flush()
}
