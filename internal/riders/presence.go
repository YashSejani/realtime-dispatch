// Package riders tracks where riders are and whether they are online.
package riders

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	geoKey      = "riders:geo"      // GEO: positions of online riders
	lastSeenKey = "riders:lastseen" // ZSET: rider id → unix ms of the last ping
)

func locKey(id uuid.UUID) string { return "rider:" + id.String() + ":loc" }

type Position struct {
	RiderID  uuid.UUID
	Lat, Lng float64
}

type Presence struct{ rdb *redis.Client }

func NewPresence(rdb *redis.Client) *Presence { return &Presence{rdb: rdb} }

// SeedOnline puts riders on the map as if each had just sent a ping. All writes
// go out in one round trip.
func (p *Presence) SeedOnline(ctx context.Context, at time.Time, positions []Position) error {
	if len(positions) == 0 {
		return nil
	}
	ms := at.UnixMilli()
	_, err := p.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for _, pos := range positions {
			id := pos.RiderID.String()
			pipe.GeoAdd(ctx, geoKey, &redis.GeoLocation{Name: id, Longitude: pos.Lng, Latitude: pos.Lat})
			pipe.ZAdd(ctx, lastSeenKey, redis.Z{Score: float64(ms), Member: id})
			pipe.HSet(ctx, locKey(pos.RiderID), "lat", pos.Lat, "lng", pos.Lng, "ts", ms)
		}
		return nil
	})
	return err
}
