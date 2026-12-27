// Package tracking streams an order's progress to its customer.
package tracking

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/events"
)

// clientBuffer is how many events a slow phone may be behind.
const clientBuffer = 32

type event struct {
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

// client is one open stream. The hub closes the channel to end it.
type client struct{ events chan event }

// Hub passes events from Redis on to the open streams of this server. It uses one
// Redis subscription, however many customers are watching. Because the events come
// through Redis, it doesn't matter which server a rider's ping arrived at.
type Hub struct {
	rdb *redis.Client

	mu      sync.Mutex
	clients map[uuid.UUID]map[*client]struct{} // order id → open streams
	stopped bool
}

func NewHub(rdb *redis.Client) *Hub {
	return &Hub{rdb: rdb, clients: map[uuid.UUID]map[*client]struct{}{}}
}

// Run listens until ctx is cancelled, then ends all streams, so that a shutdown
// doesn't have to wait for customers to close their app.
func (h *Hub) Run(ctx context.Context) {
	sub := h.rdb.PSubscribe(ctx, events.Channel("*"))
	defer sub.Close()
	messages := sub.ChannelWithSubscriptions(redis.WithChannelSize(1024))
	for {
		select {
		case <-ctx.Done():
			h.endAll(true)
			return
		case m := <-messages:
			switch m := m.(type) {
			case *redis.Subscription:
				// Connected, or connected again after an outage. Events may have been
				// missed, so end all streams: they reconnect and get a fresh snapshot.
				h.endAll(false)
			case *redis.Message:
				h.broadcast(m.Channel, m.Payload)
			}
		}
	}
}

func (h *Hub) subscribe(orderID uuid.UUID) *client {
	c := &client{events: make(chan event, clientBuffer)}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		close(c.events)
		return c
	}
	if h.clients[orderID] == nil {
		h.clients[orderID] = map[*client]struct{}{}
	}
	h.clients[orderID][c] = struct{}{}
	return c
}

func (h *Hub) unsubscribe(orderID uuid.UUID, c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.remove(orderID, c)
}

// remove must be called with the lock held.
func (h *Hub) remove(orderID uuid.UUID, c *client) {
	delete(h.clients[orderID], c)
	if len(h.clients[orderID]) == 0 {
		delete(h.clients, orderID)
	}
}

func (h *Hub) broadcast(channel, payload string) {
	orderID, err := uuid.Parse(strings.TrimPrefix(channel, events.Channel("")))
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients[orderID]) == 0 {
		return // nobody is watching; this is the usual case
	}
	var e event
	if err := json.Unmarshal([]byte(payload), &e); err != nil {
		slog.Error("unreadable event", "channel", channel, "err", err)
		return
	}
	for c := range h.clients[orderID] {
		select {
		case c.events <- e:
		default:
			// Never wait for a slow phone: everyone else would wait too. It
			// reconnects and gets a fresh snapshot.
			h.remove(orderID, c)
			close(c.events)
		}
	}
}

func (h *Hub) endAll(stop bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = h.stopped || stop
	for _, clients := range h.clients {
		for c := range clients {
			close(c.events)
		}
	}
	clear(h.clients)
}
