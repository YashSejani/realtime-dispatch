package geo

import (
	"math"
	"testing"
)

func TestDistanceAndBearing(t *testing.T) {
	blr, del := Point{12.9716, 77.5946}, Point{28.6139, 77.2090}
	if d := DistanceMeters(blr.Lat, blr.Lng, del.Lat, del.Lng) / 1000; math.Abs(d-1740) > 5 {
		t.Errorf("Bengaluru to Delhi: %.0f km", d)
	}
	for _, c := range []struct {
		to   Point
		want float64
	}{{Point{13, 77.5946}, 0}, {Point{12.9716, 78}, 90}, {Point{12, 77.5946}, 180}, {Point{12.9716, 77}, 270}} {
		if b := Bearing(blr, c.to); math.Abs(b-c.want) > 0.2 {
			t.Errorf("bearing %.1f, want %.0f", b, c.want)
		}
	}
}

// Known values from geohash.org.
func TestCell(t *testing.T) {
	for want, p := range map[string]Point{"u4pru": {57.64911, 10.40744}, "ezs42": {42.605, -5.603}, "tdr1v": {12.9716, 77.5946}} {
		if got := Cell(p.Lat, p.Lng); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestSameRoute(t *testing.T) {
	shop := Point{12.97, 77.59}
	// A customer 2 km away in this direction.
	toward := func(degrees float64) Point {
		return Point{shop.Lat + 0.018*math.Cos(degrees*math.Pi/180), shop.Lng + 0.0185*math.Sin(degrees*math.Pi/180)}
	}
	trip := func(pickup Point, degrees float64) Trip { return Trip{pickup, toward(degrees)} }
	near, far := Point{12.973, 77.59}, Point{12.98, 77.59} // 330 m and 1.1 km away
	for _, c := range []struct {
		name string
		a, b Trip
		want bool
	}{
		{"same shop, same way", trip(shop, 90), trip(shop, 100), true},
		{"across north", trip(shop, 350), trip(shop, 20), true},
		{"shop next door", trip(shop, 90), trip(near, 90), true},
		{"other direction", trip(shop, 90), trip(shop, 180), false},
		{"opposite", trip(shop, 0), trip(shop, 180), false},
		{"shop too far away", trip(shop, 90), trip(far, 90), false},
	} {
		if got := SameRoute(c.a, c.b); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
