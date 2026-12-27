// Package geo has the distance maths shared by orders, dispatch and ETA.
package geo

import "math"

const earthRadiusMeters = 6_371_000

// DistanceMeters is the straight-line distance over the earth's surface (haversine).
func DistanceMeters(lat1, lng1, lat2, lng2 float64) float64 {
	const rad = math.Pi / 180
	dLat, dLng := (lat2-lat1)*rad/2, (lng2-lng1)*rad/2
	a := math.Sin(dLat)*math.Sin(dLat) +
		math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLng)*math.Sin(dLng)
	return 2 * earthRadiusMeters * math.Asin(math.Min(1, math.Sqrt(a)))
}

type Point struct{ Lat, Lng float64 }

// Bearing is the compass direction from a to b in degrees: 0 is north, 90 is east.
func Bearing(a, b Point) float64 {
	const rad = math.Pi / 180
	dLng := (b.Lng - a.Lng) * rad
	y := math.Sin(dLng) * math.Cos(b.Lat*rad)
	x := math.Cos(a.Lat*rad)*math.Sin(b.Lat*rad) - math.Sin(a.Lat*rad)*math.Cos(b.Lat*rad)*math.Cos(dLng)
	return math.Mod(math.Atan2(y, x)/rad+360, 360)
}

// Trip is one delivery, from the restaurant to the customer.
type Trip struct{ Pickup, Drop Point }

const (
	samePickupMeters = 500
	sameWayDegrees   = 45
)

// SameRoute says whether one rider can carry both orders without a real detour: the
// restaurants are next to each other, and the customers live in the same direction.
func SameRoute(a, b Trip) bool {
	if DistanceMeters(a.Pickup.Lat, a.Pickup.Lng, b.Pickup.Lat, b.Pickup.Lng) > samePickupMeters {
		return false
	}
	angle := math.Abs(Bearing(a.Pickup, a.Drop) - Bearing(b.Pickup, b.Drop))
	return min(angle, 360-angle) <= sameWayDegrees // 350° and 10° are only 20° apart
}

// Cell returns the geohash of length 5 that contains the point: a tile of the map of
// about 5 × 5 km. All points in a tile share the same text.
func Cell(lat, lng float64) string {
	const alphabet = "0123456789bcdefghjkmnpqrstuvwxyz"
	latLow, latHigh, lngLow, lngHigh := -90.0, 90.0, -180.0, 180.0
	out := make([]byte, 5)
	for i := range out {
		index := 0
		for bit := range 5 {
			// Halve the map again and again, first by longitude, then by latitude.
			index *= 2
			if (i*5+bit)%2 == 0 {
				if mid := (lngLow + lngHigh) / 2; lng >= mid {
					index, lngLow = index+1, mid
				} else {
					lngHigh = mid
				}
			} else {
				if mid := (latLow + latHigh) / 2; lat >= mid {
					index, latLow = index+1, mid
				} else {
					latHigh = mid
				}
			}
		}
		out[i] = alphabet[index]
	}
	return string(out)
}
