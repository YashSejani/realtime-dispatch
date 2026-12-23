package riders

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Rebuild makes Redis and Postgres agree again. It runs once on boot, because the
// free Redis keeps nothing across restarts and a crash can leave one side behind.
func (s *Service) Rebuild(ctx context.Context) error {
	if err := s.reconcilePresence(ctx); err != nil {
		return err
	}
	return s.rebuildDeliveries(ctx)
}

// reconcilePresence fixes riders that only one side thinks are online. In both
// cases they end up offline, and their next ping brings them back properly.
func (s *Service) reconcilePresence(ctx context.Context) error {
	// During a deploy the old instance is still serving. Leave the last few seconds
	// alone, so a rider it is bringing online right now isn't marked offline.
	before := s.Now().Add(-5 * time.Second)

	// Redis first: a new rider is saved to Postgres before Redis, so everyone in
	// this list is already in the next one.
	ids, err := s.rdb.ZRange(ctx, lastSeenKey, 0, -1).Result()
	if err != nil {
		return err
	}
	online, err := s.store.ListOnlineRiders(ctx)
	if err != nil {
		return err
	}
	inRedis := make(map[string]bool, len(ids))
	for _, id := range ids {
		inRedis[id] = true
	}
	var onlyPostgres []goneRider
	for _, id := range online {
		if inRedis[id.String()] {
			delete(inRedis, id.String())
		} else {
			onlyPostgres = append(onlyPostgres, goneRider{id: id, seen: before})
		}
	}
	if len(onlyPostgres) > 0 {
		if err := s.saveOffline(ctx, onlyPostgres); err != nil {
			return err
		}
	}
	if len(inRedis) == 0 {
		return nil
	}
	onlyRedis := make([]any, 0, len(inRedis))
	for id := range inRedis {
		onlyRedis = append(onlyRedis, id)
	}
	return s.takeOffMap(ctx, onlyRedis...)
}

// rebuildDeliveries restores which orders each rider carries, and where they go.
func (s *Service) rebuildDeliveries(ctx context.Context) error {
	active, err := s.store.ListActiveDeliveries(ctx)
	if err != nil || len(active) == 0 {
		return err
	}
	_, err = s.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for _, o := range active {
			d := Delivery{OrderID: o.ID, RiderID: *o.RiderID, Status: o.Status, ReadyAt: o.ReadyAt,
				PickupLat: o.PickupLat, PickupLng: o.PickupLng, DropLat: o.DropLat, DropLng: o.DropLng}
			d.save(ctx, pipe)
		}
		return nil
	})
	return err
}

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
	route := []any{"pickup_lat", d.PickupLat, "pickup_lng", d.PickupLng,
		"drop_lat", d.DropLat, "drop_lng", d.DropLng, "status", d.Status}
	if d.ReadyAt != nil {
		route = append(route, "ready_at", d.ReadyAt.UnixMilli())
	}
	pipe.HSet(ctx, routeKey(d.OrderID), route...)
}
