// Package events publishes order changes to Redis Pub/Sub, where the live
// tracking gateway picks them up.
package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func Channel(orderID uuid.UUID) string { return "order:" + orderID.String() }

type Message struct {
	Event string `json:"event"`
	Data  any    `json:"data"`
}

type statusData struct {
	OrderID uuid.UUID `json:"order_id"`
	Status  string    `json:"status"`
	At      time.Time `json:"at"`
}

type Publisher struct{ rdb *redis.Client }

func NewPublisher(rdb *redis.Client) *Publisher { return &Publisher{rdb: rdb} }

// Status announces a status change. Call it only after the transaction commits,
// or a customer could see a status that was then rolled back.
//
// It returns nothing: the change is already saved, so failing the request because
// a live update was missed would be wrong. A reconnecting client gets a snapshot.
func (p *Publisher) Status(ctx context.Context, orderID uuid.UUID, status string, at time.Time) {
	p.publish(ctx, orderID, Message{Event: "status", Data: statusData{OrderID: orderID, Status: status, At: at}})
}

func (p *Publisher) publish(ctx context.Context, orderID uuid.UUID, m Message) {
	body, err := json.Marshal(m)
	if err == nil {
		// Detached from the request: a client that hangs up must not stop the update
		// from reaching everyone else.
		pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		err = p.rdb.Publish(pubCtx, Channel(orderID), body).Err()
	}
	if err != nil {
		slog.WarnContext(ctx, "publish failed", "order_id", orderID, "event", m.Event, "err", err)
	}
}
