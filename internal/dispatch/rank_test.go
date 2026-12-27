package dispatch

import (
	"testing"

	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/geo"
	"github.com/YashSejani/realtime-dispatch/internal/riders"
)

func TestRank(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	shop := geo.Point{Lat: 12.97, Lng: 77.59}
	north := geo.Trip{Pickup: shop, Drop: geo.Point{Lat: 12.99, Lng: 77.59}}
	south := geo.Trip{Pickup: shop, Drop: geo.Point{Lat: 12.95, Lng: 77.59}}
	near := []riders.Candidate{{ID: a, Km: 0.5}, {ID: b, Km: 1.8}, {ID: c, Km: 2.5}}
	all := map[uuid.UUID]bool{a: true, b: true, c: true}

	for _, x := range []struct {
		name    string
		free    map[uuid.UUID]bool
		pickups map[uuid.UUID][]geo.Trip
		first   uuid.UUID
		batched bool
		n       int
	}{
		{"nearest first", all, nil, a, false, 3},
		{"full riders are left out", map[uuid.UUID]bool{b: true, c: true}, nil, b, false, 2},
		{"same route beats 1.3 km", all, map[uuid.UUID][]geo.Trip{b: {north}}, b, true, 3},
		{"other direction doesn't", all, map[uuid.UUID][]geo.Trip{b: {south}}, a, false, 3},
		{"but it isn't worth 2 km", all, map[uuid.UUID][]geo.Trip{c: {north}}, a, false, 3},
	} {
		got := rank(north, near, x.free, x.pickups)
		if len(got) != x.n || got[0].riderID != x.first || got[0].batched != x.batched {
			t.Errorf("%s: %+v", x.name, got)
		}
	}
}
