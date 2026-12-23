package riders

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/store/db"
)

const (
	offlineAfter = 60 * time.Second
	sweepEvery   = 5 * time.Second
	sweepBatch   = 500
)

// removeSilent finds riders whose last ping is older than ARGV[1] and takes them
// off the map. Redis runs a script without interruption, so no ping can land
// between finding a rider and removing them. It returns id, last ping, id, ...
var removeSilent = redis.NewScript(`
local silent = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', '(' .. ARGV[1], 'WITHSCORES', 'LIMIT', 0, ARGV[2])
for i = 1, #silent, 2 do
  redis.call('ZREM', KEYS[1], silent[i])
  redis.call('ZREM', KEYS[2], silent[i])
end
return silent`)

type goneRider struct {
	id   uuid.UUID
	seen time.Time // their last ping
}

// Run marks silent riders offline until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(sweepEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "offline sweep failed", "err", err)
			}
		}
	}
}

// Sweep marks every rider offline who has been silent for a minute. If there are
// none it only asks Redis, so an idle system lets Postgres sleep.
func (s *Service) Sweep(ctx context.Context) error {
	for {
		gone, err := s.removeSilent(ctx)
		if err != nil {
			return err
		}
		// They're gone from Redis, so no later sweep would find them again. Keep
		// them here until Postgres has them too.
		s.unsaved = append(s.unsaved, gone...)
		if len(s.unsaved) == 0 {
			return nil
		}
		if err := s.saveOffline(ctx, s.unsaved); err != nil {
			return err
		}
		s.unsaved = nil
		if len(gone) < sweepBatch {
			return nil
		}
	}
}

func (s *Service) removeSilent(ctx context.Context) ([]goneRider, error) {
	cutoff := s.Now().Add(-offlineAfter).UnixMilli()
	res, err := removeSilent.Run(ctx, s.rdb, []string{lastSeenKey, geoKey}, cutoff, sweepBatch).StringSlice()
	if err != nil {
		return nil, err
	}
	gone := make([]goneRider, 0, len(res)/2)
	for i := 0; i+1 < len(res); i += 2 {
		id, err := uuid.Parse(res[i])
		ms, err2 := strconv.ParseFloat(res[i+1], 64)
		if err != nil || err2 != nil {
			slog.ErrorContext(ctx, "unexpected entry in "+lastSeenKey, "member", res[i], "score", res[i+1])
			continue
		}
		gone = append(gone, goneRider{id: id, seen: time.UnixMilli(int64(ms))})
	}
	return gone, nil
}

func (s *Service) saveOffline(ctx context.Context, gone []goneRider) error {
	params := db.MarkRidersOfflineParams{Ids: make([]uuid.UUID, len(gone)), Seen: make([]time.Time, len(gone))}
	for i, g := range gone {
		params.Ids[i], params.Seen[i] = g.id, g.seen
	}
	n, err := s.store.MarkRidersOffline(ctx, params)
	if err == nil && n > 0 {
		slog.InfoContext(ctx, "riders went offline", "count", n)
	}
	return err
}
