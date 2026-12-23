package riders

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/auth"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

// Location is one ping from a rider's phone.
type Location struct {
	// Redis GEO only supports latitudes up to about 85 degrees.
	Lat     *float64 `json:"lat" validate:"required,gte=-85,lte=85"`
	Lng     *float64 `json:"lng" validate:"required,gte=-180,lte=180"`
	Heading *float64 `json:"heading" validate:"omitnil,gte=0,lte=360"` // degrees
	Speed   *float64 `json:"speed" validate:"omitnil,gte=0,lte=150"`   // km/h
}

func (s *Service) UpdateLocation(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	if p, _ := auth.From(r.Context()); p.ID != id {
		return apierr.ErrForbidden.WithMessage("you can only send your own location")
	}
	loc, err := httpx.Decode[Location](r)
	if err != nil {
		return err
	}
	if err := s.Ping(r.Context(), id, loc); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Ping saves a rider's position. A normal ping is one round trip to Redis and
// never touches Postgres.
func (s *Service) Ping(ctx context.Context, id uuid.UUID, loc Location) error {
	at := s.Now()
	var (
		before *redis.SliceCmd
		added  *redis.IntCmd
		active *redis.StringSliceCmd
	)
	_, err := s.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		// Read before writing: the old position is needed to work out the speed.
		before = pipe.HMGet(ctx, locKey(id), "lat", "lng", "ts", "speed")
		added = setPosition(ctx, pipe, Position{RiderID: id, Lat: *loc.Lat, Lng: *loc.Lng}, at)
		if loc.Heading != nil {
			pipe.HSet(ctx, locKey(id), "heading", *loc.Heading)
		}
		active = pipe.SMembers(ctx, ordersKey(id))
		return nil
	})
	if err != nil {
		return err
	}
	if added.Val() == 1 {
		if err := s.comeOnline(ctx, id, at); err != nil {
			return err
		}
	}
	if len(active.Val()) == 0 {
		return nil // no order depends on this rider, so there's nothing more to do
	}
	var prev reading
	if err := before.Scan(&prev); err != nil {
		return err
	}
	return s.riderMoved(ctx, id, prev, loc, at)
}

// comeOnline saves the change from offline to online in Postgres.
//
// Redis already lists the rider, so the next ping would look like any other and
// never try this again. If the save fails, undo the Redis part, so it does.
func (s *Service) comeOnline(ctx context.Context, id uuid.UUID, at time.Time) error {
	// Detached from the request: a phone that hangs up must not stop this halfway.
	ctx = context.WithoutCancel(ctx)
	saveCtx, cancel := context.WithTimeout(ctx, 10*time.Second) // Neon may have to wake up
	defer cancel()
	rows, err := s.store.MarkRiderOnline(saveCtx, db.MarkRiderOnlineParams{ID: id, Seen: at})
	if err == nil && rows == 1 {
		return nil
	}
	undoCtx, cancelUndo := context.WithTimeout(ctx, 2*time.Second)
	defer cancelUndo()
	if undoErr := s.takeOffMap(undoCtx, id.String()); err == nil {
		err = undoErr
	}
	if err != nil {
		return err
	}
	return apierr.ErrUnauthenticated // valid token, but the account is gone
}

func (s *Service) takeOffMap(ctx context.Context, ids ...any) error {
	_, err := s.rdb.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.ZRem(ctx, lastSeenKey, ids...)
		pipe.ZRem(ctx, geoKey, ids...) // a GEO key is a sorted set inside
		return nil
	})
	return err
}

// riderMoved runs only for riders carrying orders. Phase 6 will also publish the
// new position and ETA to those orders from here.
func (s *Service) riderMoved(ctx context.Context, id uuid.UUID, prev reading, loc Location, at time.Time) error {
	speed, ok := smoothSpeed(prev, loc, at)
	if !ok {
		return nil
	}
	return s.rdb.HSet(ctx, locKey(id), "speed", speed).Err()
}
