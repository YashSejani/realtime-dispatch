package surge

import "testing"

func TestMultiplier(t *testing.T) {
	for _, c := range []struct {
		waiting, riders int
		want            float64
	}{
		{0, 0, 1}, {2, 0, 1}, // too few orders to call it a rush
		{3, 2, 1}, {3, 0, 1.25}, {4, 2, 1.25}, {6, 2, 1.25}, {7, 2, 1.5}, {10, 0, 1.5}, {100, 100, 1},
	} {
		if got := multiplier(c.waiting, c.riders); got != c.want {
			t.Errorf("%d orders, %d riders: %v, want %v", c.waiting, c.riders, got, c.want)
		}
	}
}
