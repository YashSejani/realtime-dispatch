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

type Candidate struct {
	ID uuid.UUID
	Km float64 // straight-line distance
}

// Nearby returns the online riders within radiusKm, nearest first.
func (s *Service) Nearby(ctx context.Context, lat, lng, radiusKm float64) ([]Candidate, error) {
	found, err := s.rdb.GeoSearchLocation(ctx, geoKey, &redis.GeoSearchLocationQuery{
		GeoSearchQuery: redis.GeoSearchQuery{
			Latitude: lat, Longitude: lng, Radius: radiusKm, RadiusUnit: "km", Sort: "ASC", Count: maxNearby,
		},
		WithDist: true,
	}).Result()
	if err != nil || len(found) == 0 {
		return nil, err
	}
	ids := make([]string, len(found))
	for i, f := range found {
		ids[i] = f.Name
	}
	seen, err := s.rdb.ZMScore(ctx, lastSeenKey, ids...).Result()
	if err != nil {
		return nil, err
	}
	// The sweep runs every few seconds, so someone who just went silent can still be
	// on the map.
	cutoff := float64(s.Now().Add(-offlineAfter).UnixMilli())
	near := make([]Candidate, 0, len(found))
	for i, f := range found {
		if id, err := uuid.Parse(f.Name); err == nil && seen[i] >= cutoff {
			near = append(near, Candidate{ID: id, Km: f.Dist})
		}
	}
	return near, nil
}

// Positions returns where these riders are, without those who aren't on the map.
func (s *Service) Positions(ctx context.Context, ids []uuid.UUID) ([]Position, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = id.String()
	}
	found, err := s.rdb.GeoPos(ctx, geoKey, names...).Result()
	if err != nil {
		return nil, err
	}
	var out []Position
	for i, p := range found {
		if p != nil {
			out = append(out, Position{RiderID: ids[i], Lat: p.Latitude, Lng: p.Longitude})
		}
	}
	return out, nil
}

// AnyOnline asks only Redis, so it's cheap enough to call every second.
func (s *Service) AnyOnline(ctx context.Context) (bool, error) {
	n, err := s.rdb.Exists(ctx, geoKey).Result()
	return n > 0, err
}
