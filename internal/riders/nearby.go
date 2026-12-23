package riders

import (
	"context"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// maxNearby must be larger than the number of busy riders around a restaurant.
// Otherwise the nearest ones could all be full while a free rider further away is
// never considered.
const maxNearby = 500

// Nearby returns the online riders within radiusKm, nearest first.
func (s *Service) Nearby(ctx context.Context, lat, lng, radiusKm float64) ([]uuid.UUID, error) {
	ids, err := s.rdb.GeoSearch(ctx, geoKey, &redis.GeoSearchQuery{
		Latitude: lat, Longitude: lng, Radius: radiusKm, RadiusUnit: "km", Sort: "ASC", Count: maxNearby,
	}).Result()
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	seen, err := s.rdb.ZMScore(ctx, lastSeenKey, ids...).Result()
	if err != nil {
		return nil, err
	}
	// The sweep runs every few seconds, so someone who just went silent can still be
	// on the map.
	cutoff := float64(s.Now().Add(-offlineAfter).UnixMilli())
	near := make([]uuid.UUID, 0, len(ids))
	for i, id := range ids {
		if parsed, err := uuid.Parse(id); err == nil && seen[i] >= cutoff {
			near = append(near, parsed)
		}
	}
	return near, nil
}

// AnyOnline asks only Redis, so it's cheap enough to call every second.
func (s *Service) AnyOnline(ctx context.Context) (bool, error) {
	n, err := s.rdb.Exists(ctx, geoKey).Result()
	return n > 0, err
}
