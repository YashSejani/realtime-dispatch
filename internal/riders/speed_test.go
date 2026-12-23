package riders

import (
	"math"
	"testing"
	"time"
)

func ptr(v float64) *float64 { return &v }

func TestSmoothSpeed(t *testing.T) {
	now := time.UnixMilli(1_766_400_000_000)
	ago := func(d time.Duration, speed *float64) reading {
		return reading{Lat: 12.97, Lng: 77.59, TS: now.Add(-d).UnixMilli(), Speed: speed}
	}
	// 0.0005 degrees of latitude is 55.6 m: in 10 s, that's 20 km/h.
	moved := Location{Lat: ptr(12.9705), Lng: ptr(77.59)}
	still := Location{Lat: ptr(12.97), Lng: ptr(77.59)}
	measured := func(kmh float64) Location { return Location{Lat: ptr(12.97), Lng: ptr(77.59), Speed: ptr(kmh)} }

	for _, c := range []struct {
		name string
		prev reading
		loc  Location
		want float64 // -1: the ping says nothing about speed
	}{
		{"first ping", reading{}, moved, -1},
		{"first ping with a measured speed", reading{}, measured(25), 25},
		{"second ping", ago(10*time.Second, nil), moved, 20},
		{"new reading counts 30%", ago(10*time.Second, ptr(30)), moved, 0.3*20 + 0.7*30},
		{"standing still slows it down", ago(10*time.Second, ptr(30)), still, 21},
		{"measured beats estimated", ago(10*time.Second, ptr(10)), measured(20), 13},
		{"zero is a real speed", ago(10*time.Second, ptr(0)), measured(20), 6},
		{"pings too close together", ago(200*time.Millisecond, ptr(30)), moved, -1},
		{"after a long silence, start again", ago(2*time.Minute, ptr(30)), measured(12), 12},
		{"after a long silence, no guess", ago(2*time.Minute, ptr(30)), moved, -1},
		{"GPS jump", ago(5*time.Second, ptr(30)), Location{Lat: ptr(13.5), Lng: ptr(77.59)}, -1},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := smoothSpeed(c.prev, c.loc, now)
			if ok != (c.want >= 0) || (ok && math.Abs(got-c.want) > 0.1) {
				t.Errorf("got %.2f %v, want %.2f", got, ok, c.want)
			}
		})
	}
}
