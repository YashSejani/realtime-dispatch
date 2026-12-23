package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"time"
)

// stats collects what happened. All goroutines write to it.
type stats struct {
	mu         sync.Mutex
	counts     map[string]int
	failures   map[string]int
	violations []string
	requests   []time.Duration
}

func newStats() *stats { return &stats{counts: map[string]int{}, failures: map[string]int{}} }

func (s *stats) add(name string) { s.mu.Lock(); s.counts[name]++; s.mu.Unlock() }

func (s *stats) failure(what string) { s.mu.Lock(); s.failures[what]++; s.mu.Unlock() }

func (s *stats) request(d time.Duration) {
	s.mu.Lock()
	s.requests = append(s.requests, d)
	s.mu.Unlock()
}

// violation is a broken promise, like a rider with too many orders. One is enough to
// fail the run.
func (s *stats) violation(format string, args ...any) {
	s.mu.Lock()
	s.violations = append(s.violations, fmt.Sprintf(format, args...))
	s.mu.Unlock()
}

// percentile returns the value that p percent of all values are at or below.
func percentile(values []time.Duration, p int) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(values))
	return sorted[(len(sorted)*p+99)/100-1]
}

func printCounts(w io.Writer, counts map[string]int) {
	for _, k := range slices.Sorted(maps.Keys(counts)) {
		fmt.Fprintf(w, "  %5d  %s\n", counts[k], k)
	}
}
