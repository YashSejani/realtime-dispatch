package eval

import (
	"testing"

	"github.com/YashSejani/realtime-dispatch/internal/geo"
)

func TestRandomNearStaysInRadius(t *testing.T) {
	for _, lat := range []float64{0, 12.9716, -60, 80} {
		for range 2000 {
			gotLat, gotLng := randomNear(lat, 77.5946, spreadMeters)
			if d := geo.DistanceMeters(lat, 77.5946, gotLat, gotLng); d > spreadMeters*1.01 {
				t.Fatalf("near lat %v: %.0f m away", lat, d)
			}
		}
	}
}
