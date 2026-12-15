package main

import (
	"hash/fnv"
	"math"
	"math/rand"
	"time"
)

const sigma = 0.8

// sampleRuntime draws a lognormal runtime with the given median, clipped to [lo, hi].
func sampleRuntime(r *rand.Rand, median, lo, hi time.Duration) time.Duration {
	if median <= 0 {
		return lo
	}
	d := time.Duration(float64(median) * math.Exp(sigma*r.NormFloat64()))
	if d < lo || math.IsNaN(float64(d)) {
		return lo
	}
	if d > hi {
		return hi
	}
	return d
}

func bucket(test string, seed int64) int {
	h := fnv.New32a()
	h.Write([]byte(test))
	var b [8]byte
	for i := range b {
		b[i] = byte(seed >> (8 * i))
	}
	h.Write(b[:])
	return int(h.Sum32() % 100)
}

// isFlaky reports whether (test, seed) falls in the flaky band just above the design-failure band.
func isFlaky(test string, seed int64, designPct, flakyPct int) bool {
	b := bucket(test, seed)
	return b >= designPct && b < designPct+flakyPct
}

// outcome reports whether the test fails. Design failures are deterministic per (test, seed);
// flaky tests fail half the time.
func outcome(test string, seed int64, designPct, flakyPct int, r *rand.Rand) bool {
	if bucket(test, seed) < designPct {
		return true
	}
	if isFlaky(test, seed, designPct, flakyPct) {
		return r.Intn(2) == 0
	}
	return false
}
