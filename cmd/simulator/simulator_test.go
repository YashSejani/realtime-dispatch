package main

import (
	"math"
	"testing"
	"time"
)

func TestPercentile(t *testing.T) {
	var v []time.Duration
	for i := 100; i >= 1; i-- {
		v = append(v, time.Duration(i))
	}
	for p, want := range map[int]time.Duration{50: 50, 95: 95, 100: 100} {
		if got := percentile(v, p); got != want {
			t.Errorf("p%d = %d, want %d", p, got, want)
		}
	}
	if percentile(nil, 95) != 0 || percentile([]time.Duration{7}, 50) != 7 {
		t.Error("wrong for zero or one value")
	}
}

func TestMoveToward(t *testing.T) {
	from, to := point{12.97, 77.59}, point{12.98, 77.60}
	mid := moveToward(from, to, 500)
	if d := distance(from, mid); math.Abs(d-500) > 1 {
		t.Errorf("moved %.1f m, want 500", d)
	}
	if moveToward(mid, to, 1e6) != to || moveToward(to, to, 0) != to {
		t.Error("must stop at the target")
	}
}
