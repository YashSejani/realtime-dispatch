package eval

import (
	"math"
	"testing"
)

func TestRandomNearStaysInRadius(t *testing.T) {
	for _, lat := range []float64{0, 12.9716, -60, 80} {
		for range 2000 {
			gotLat, gotLng := randomNear(lat, 77.5946, spreadMeters)
			if d := haversineMeters(lat, 77.5946, gotLat, gotLng); d > spreadMeters*1.01 {
				t.Fatalf("near lat %v: %.0f m away", lat, d)
			}
		}
	}
}

func haversineMeters(lat1, lng1, lat2, lng2 float64) float64 {
	rad := math.Pi / 180
	a := math.Pow(math.Sin((lat2-lat1)*rad/2), 2) +
		math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Pow(math.Sin((lng2-lng1)*rad/2), 2)
	return 2 * 6_371_000 * math.Asin(math.Sqrt(a))
}
