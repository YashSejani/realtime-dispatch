package riders

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// deliveryTTL removes what a crash left behind. No delivery takes this long.
const deliveryTTL = 6 * time.Hour

// Delivery is what a ping needs to know about an order, kept in Redis so that
// pings never have to read Postgres.
type Delivery struct {
	OrderID, RiderID     uuid.UUID
	Status               string
	ReadyAt              *time.Time
	PickupLat, PickupLng float64
	DropLat, DropLng     float64
}

func (d Delivery) save(ctx context.Context, pipe redis.Pipeliner) {
	pipe.SAdd(ctx, ordersKey(d.RiderID), d.OrderID.String())
	pipe.Expire(ctx, ordersKey(d.RiderID), deliveryTTL)
	route := []any{"pickup_lat", d.PickupLat, "pickup_lng", d.PickupLng,
		"drop_lat", d.DropLat, "drop_lng", d.DropLng, "status", d.Status}
	if d.ReadyAt != nil {
		route = append(route, "ready_at", d.ReadyAt.UnixMilli())
	}
	pipe.HSet(ctx, routeKey(d.OrderID), route...)
	pipe.Expire(ctx, routeKey(d.OrderID), deliveryTTL)
}

// The three functions below follow a delivery in Redis. Call them after commit.
// They only log failures: the change itself is safe in Postgres, and all that
// suffers is live tracking of this one order.

func (s *Service) StartDelivery(ctx context.Context, d Delivery) {
	s.updateDelivery(ctx, d.OrderID, func(ctx context.Context, pipe redis.Pipeliner) { d.save(ctx, pipe) })
}

func (s *Service) PickedUp(ctx context.Context, orderID uuid.UUID) {
	s.updateDelivery(ctx, orderID, func(ctx context.Context, pipe redis.Pipeliner) {
		pipe.HSet(ctx, routeKey(orderID), "status", "PICKED_UP")
		pipe.Expire(ctx, routeKey(orderID), deliveryTTL)
	})
}

func (s *Service) EndDelivery(ctx context.Context, riderID, orderID uuid.UUID) {
	s.updateDelivery(ctx, orderID, func(ctx context.Context, pipe redis.Pipeliner) {
		pipe.SRem(ctx, ordersKey(riderID), orderID.String())
		pipe.Del(ctx, routeKey(orderID))
	})
}

func (s *Service) updateDelivery(ctx context.Context, orderID uuid.UUID, fn func(context.Context, redis.Pipeliner)) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if _, err := s.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error { fn(ctx, pipe); return nil }); err != nil {
		slog.WarnContext(ctx, "delivery not updated in redis", "order_id", orderID, "err", err)
	}
}
