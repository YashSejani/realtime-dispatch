package riders

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/eta"
	"github.com/YashSejani/realtime-dispatch/internal/events"
)

// route is what Redis knows about an order on its way; see Delivery.
type route struct {
	PickupLat float64 `redis:"pickup_lat"`
	PickupLng float64 `redis:"pickup_lng"`
	DropLat   float64 `redis:"drop_lat"`
	DropLng   float64 `redis:"drop_lng"`
	Status    string  `redis:"status"`
	EtaAt     int64   `redis:"eta_at"` // unix ms; the arrival time shown last
}

func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// riderMoved runs only for riders carrying orders: it saves their speed and tells
// each waiting customer the new position and arrival time. Two round trips to Redis,
// none to Postgres.
func (s *Service) riderMoved(ctx context.Context, id uuid.UUID, prev reading, loc Location, at time.Time, orderIDs []string) error {
	speed := prev.Speed
	newSpeed, changed := smoothSpeed(prev, loc, at)
	if changed {
		speed = &newSpeed
	}

	routes := map[uuid.UUID]*redis.MapStringStringCmd{}
	if _, err := s.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		if changed {
			pipe.HSet(ctx, locKey(id), "speed", newSpeed)
		}
		for _, text := range orderIDs {
			if orderID, err := uuid.Parse(text); err == nil {
				routes[orderID] = pipe.HGetAll(ctx, routeKey(orderID))
			}
		}
		return nil
	}); err != nil {
		return err
	}

	_, err := s.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for orderID, cmd := range routes {
			var r route
			if err := cmd.Scan(&r); err != nil || r.Status == "" {
				continue // the delivery ended a moment ago
			}
			left, phase := eta.Estimate(eta.Input{
				Pickup: eta.Point{Lat: r.PickupLat, Lng: r.PickupLng}, Drop: eta.Point{Lat: r.DropLat, Lng: r.DropLng},
				Assigned: true, PickedUp: r.Status == "PICKED_UP",
				Rider: &eta.Point{Lat: *loc.Lat, Lng: *loc.Lng}, SpeedKmh: speed,
			})
			arrival := eta.Arrival(at, left, fromMillis(r.EtaAt))
			events.Location(ctx, pipe, orderID, id, *loc.Lat, *loc.Lng, at)
			events.ETA(ctx, pipe, orderID, arrival, eta.SecondsUntil(arrival, at), string(phase))
			saveArrival.Eval(ctx, pipe, []string{routeKey(orderID)}, arrival.UnixMilli())
		}
		return nil
	})
	return err
}

// saveArrival remembers the arrival time only while the delivery exists. A plain HSET
// could bring back a route that was deleted a moment ago.
var saveArrival = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then redis.call('HSET', KEYS[1], 'eta_at', ARGV[1]) end
return 0`)

// Fix is the last known position of a rider.
type Fix struct {
	Lat, Lng float64
	At       time.Time
	SpeedKmh *float64
}

// LastFix returns the rider's last position (nil if unknown) and the arrival time
// that was last shown for this order (zero if none).
func (s *Service) LastFix(ctx context.Context, riderID, orderID uuid.UUID) (*Fix, time.Time, error) {
	var loc *redis.SliceCmd
	var arrival *redis.StringCmd
	_, err := s.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		loc = pipe.HMGet(ctx, locKey(riderID), "lat", "lng", "ts", "speed")
		arrival = pipe.HGet(ctx, routeKey(orderID), "eta_at")
		return nil
	})
	if err != nil && err != redis.Nil { // Nil: no arrival time yet
		return nil, time.Time{}, err
	}
	var last reading
	if err := loc.Scan(&last); err != nil {
		return nil, time.Time{}, err
	}
	ms, _ := arrival.Int64()
	if last.TS == 0 {
		return nil, fromMillis(ms), nil
	}
	return &Fix{Lat: last.Lat, Lng: last.Lng, At: time.UnixMilli(last.TS), SpeedKmh: last.Speed}, fromMillis(ms), nil
}
