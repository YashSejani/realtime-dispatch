package riders

import (
	"time"

	"github.com/YashSejani/realtime-dispatch/internal/geo"
)

const (
	// speedWeight is how much a new reading counts. Low enough that one red light
	// doesn't make the ETA jump, high enough to follow a real change in under a minute.
	speedWeight = 0.3
	maxSpeedKmh = 150
	// Pings closer together than this say more about GPS error than about speed.
	minGap = time.Second
	// After a longer silence the old values say nothing about now.
	maxGap = time.Minute
)

// reading is what Redis remembers from earlier pings.
type reading struct {
	Lat   float64  `redis:"lat"`
	Lng   float64  `redis:"lng"`
	TS    int64    `redis:"ts"`    // unix ms; 0 if there was no earlier ping
	Speed *float64 `redis:"speed"` // smoothed km/h; nil if not known yet
}

// smoothSpeed returns the rider's smoothed speed in km/h: an exponentially weighted
// moving average (EWMA), where new = 0.3 × this reading + 0.7 × old. ok is false if
// this ping says nothing about speed, so the stored value should stay as it is.
func smoothSpeed(prev reading, loc Location, at time.Time) (kmh float64, ok bool) {
	gap := at.Sub(time.UnixMilli(prev.TS))
	recent := prev.TS > 0 && gap <= maxGap

	var now float64
	switch {
	case loc.Speed != nil: // the phone measured it, which beats our estimate
		now = *loc.Speed
	case recent && gap >= minGap:
		now = geo.DistanceMeters(prev.Lat, prev.Lng, *loc.Lat, *loc.Lng) / gap.Seconds() * 3.6
	default:
		return 0, false
	}
	if now > maxSpeedKmh {
		return 0, false // a GPS jump, not a very fast scooter
	}
	if !recent || prev.Speed == nil {
		return now, true
	}
	return speedWeight*now + (1-speedWeight)**prev.Speed, true
}
