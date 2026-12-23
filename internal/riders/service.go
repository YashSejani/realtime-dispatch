// Package riders tracks where riders are and whether they are online.
//
// Pings are the hottest path in the system, so they go to Redis only. Postgres is
// written just when a rider comes online or goes offline.
package riders

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/store"
)

const (
	geoKey      = "riders:geo"      // GEO: positions of online riders
	lastSeenKey = "riders:lastseen" // ZSET: rider id → unix ms of the last ping

	// locTTL clears the details of riders who stopped working, to save memory.
	locTTL = time.Hour
)

func locKey(id uuid.UUID) string    { return "rider:" + id.String() + ":loc" }    // HASH: last position and speed
func ordersKey(id uuid.UUID) string { return "rider:" + id.String() + ":orders" } // SET: orders being delivered
func routeKey(id uuid.UUID) string  { return "order:" + id.String() + ":route" }  // HASH: pickup and drop points

type Service struct {
	store *store.Store
	rdb   *redis.Client
	// Now is the clock. Tests move it forward instead of waiting for a minute.
	Now func() time.Time

	// unsaved holds riders removed from Redis whose Postgres write failed. Only the
	// sweep uses it.
	unsaved []goneRider
}

func NewService(s *store.Store, rdb *redis.Client) *Service {
	return &Service{store: s, rdb: rdb, Now: time.Now}
}

type Position struct {
	RiderID  uuid.UUID
	Lat, Lng float64
}

// SeedOnline puts riders on the map as if each had just sent a ping. All writes
// go out in one round trip.
func (s *Service) SeedOnline(ctx context.Context, at time.Time, positions []Position) error {
	if len(positions) == 0 {
		return nil
	}
	_, err := s.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for _, p := range positions {
			setPosition(ctx, pipe, p, at)
		}
		return nil
	})
	return err
}

// setPosition queues the writes for one position. The returned command's result
// is 1 if the rider was not online before.
//
// ZADD must come first. The sweep removes riders whose lastseen is old; if it runs
// between our commands, it already sees the fresh time and leaves the rider alone.
func setPosition(ctx context.Context, pipe redis.Pipeliner, p Position, at time.Time) *redis.IntCmd {
	id, ms := p.RiderID.String(), at.UnixMilli()
	added := pipe.ZAdd(ctx, lastSeenKey, redis.Z{Score: float64(ms), Member: id})
	pipe.GeoAdd(ctx, geoKey, &redis.GeoLocation{Name: id, Longitude: p.Lng, Latitude: p.Lat})
	pipe.HSet(ctx, locKey(p.RiderID), "lat", p.Lat, "lng", p.Lng, "ts", ms)
	pipe.Expire(ctx, locKey(p.RiderID), locTTL)
	return added
}
