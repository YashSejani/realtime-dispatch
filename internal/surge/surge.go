// Package surge notices where there are more orders than riders. There, delivery
// costs more and the search starts wider.
package surge

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/YashSejani/realtime-dispatch/internal/events"
	"github.com/YashSejani/realtime-dispatch/internal/geo"
	"github.com/YashSejani/realtime-dispatch/internal/httpx"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
	"github.com/YashSejani/realtime-dispatch/internal/store"
)

const (
	cellsKey = "surge:cells" // HASH: cell → Cell as JSON
	every    = 10 * time.Second
	// Without fresh numbers there is no surge: charging extra needs a reason.
	cellsTTL = time.Minute

	// One or two waiting orders are not a rush.
	minWaiting = 3
)

// Cell is one map tile of about 5 × 5 km.
type Cell struct {
	Cell       string  `json:"cell"`
	Waiting    int     `json:"waiting_orders"`
	FreeRiders int     `json:"free_riders"`
	Multiplier float64 `json:"multiplier"`
}

// multiplier is what the delivery fee is multiplied with.
func multiplier(waiting, freeRiders int) float64 {
	ratio := float64(waiting) / float64(max(1, freeRiders))
	switch {
	case waiting < minWaiting || ratio <= 1.5:
		return 1
	case ratio <= 3:
		return 1.25
	default:
		return 1.5
	}
}

type Service struct {
	store  *store.Store
	rdb    *redis.Client
	riders *riders.Service
	events *events.Publisher
}

func NewService(s *store.Store, rdb *redis.Client, rs *riders.Service, e *events.Publisher) *Service {
	return &Service{store: s, rdb: rdb, riders: rs, events: e}
}

// At returns the multiplier for a place. It's one fast Redis read, because every new
// order asks. If anything goes wrong it's 1: nobody pays more because of our problem.
func (s *Service) At(ctx context.Context, lat, lng float64) float64 {
	raw, err := s.rdb.HGet(ctx, cellsKey, geo.Cell(lat, lng)).Bytes()
	if err != nil {
		if err != redis.Nil {
			slog.WarnContext(ctx, "surge not available", "err", err)
		}
		return 1
	}
	var c Cell
	if json.Unmarshal(raw, &c) != nil || c.Multiplier < 1 {
		return 1
	}
	return c.Multiplier
}

// Refresh counts waiting orders and free riders per cell.
func (s *Service) Refresh(ctx context.Context) ([]Cell, error) {
	byCell := map[string]*Cell{}
	at := func(lat, lng float64) *Cell {
		name := geo.Cell(lat, lng)
		if byCell[name] == nil {
			byCell[name] = &Cell{Cell: name}
		}
		return byCell[name]
	}
	waiting, err := s.store.ListWaitingOrderPlaces(ctx)
	if err != nil {
		return nil, err
	}
	for _, o := range waiting {
		at(o.Lat, o.Lng).Waiting++
	}
	free, err := s.store.ListFreeRiders(ctx)
	if err != nil {
		return nil, err
	}
	places, err := s.riders.Positions(ctx, free)
	if err != nil {
		return nil, err
	}
	for _, p := range places {
		at(p.Lat, p.Lng).FreeRiders++
	}

	cells := make([]Cell, 0, len(byCell))
	fields := make([]any, 0, 2*len(byCell))
	for _, c := range byCell {
		c.Multiplier = multiplier(c.Waiting, c.FreeRiders)
		raw, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		cells = append(cells, *c)
		fields = append(fields, c.Cell, raw)
	}
	slices.SortFunc(cells, func(a, b Cell) int {
		if a.Waiting != b.Waiting {
			return b.Waiting - a.Waiting
		}
		return strings.Compare(a.Cell, b.Cell)
	})
	// Replaced in one MULTI, so nobody reads a half-written map.
	_, err = s.rdb.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Del(ctx, cellsKey)
		if len(fields) > 0 {
			pipe.HSet(ctx, cellsKey, fields...)
			pipe.Expire(ctx, cellsKey, cellsTTL)
		}
		return nil
	})
	return cells, err
}

// Run keeps the numbers fresh while something is going on.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			busy, err := s.events.RecentChanges(ctx)
			if err == nil && busy {
				_, err = s.Refresh(ctx)
			}
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "surge refresh failed", "err", err)
			}
		}
	}
}

// List shows ops the current numbers.
func (s *Service) List(w http.ResponseWriter, r *http.Request) error {
	cells, err := s.Refresh(r.Context())
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"cells": cells})
}
