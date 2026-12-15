package main

import (
	"fmt"
	"math/rand"
	"testing"
	"time"
)

func TestSampleRuntimeStaysClipped(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, median := range []time.Duration{0, -time.Second, 3 * time.Second, time.Hour} {
		for i := 0; i < 10000; i++ {
			d := sampleRuntime(r, median, time.Second, 60*time.Second)
			if d < time.Second || d > 60*time.Second {
				t.Fatalf("median %v: out of range %v", median, d)
			}
		}
	}
}

func TestSampleRuntimeMedianNearConfigured(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	below := 0
	for i := 0; i < 10000; i++ {
		if sampleRuntime(r, 10*time.Second, time.Second, 60*time.Second) < 10*time.Second {
			below++
		}
	}
	if below < 4500 || below > 5500 {
		t.Fatalf("median off: %d/10000 below", below)
	}
}

func TestDesignFailureIsDeterministic(t *testing.T) {
	for i := 0; i < 1000; i++ {
		name := fmt.Sprintf("test_%d", i)
		first := outcome(name, 7, 3, 0, rand.New(rand.NewSource(1)))
		for j := 0; j < 20; j++ {
			if outcome(name, 7, 3, 0, rand.New(rand.NewSource(int64(j)))) != first {
				t.Fatalf("%s not deterministic", name)
			}
		}
	}
}

func TestDesignFailureRate(t *testing.T) {
	fails := 0
	for i := 0; i < 10000; i++ {
		if outcome(fmt.Sprintf("t%d", i), 1, 3, 0, rand.New(rand.NewSource(1))) {
			fails++
		}
	}
	if fails < 200 || fails > 400 {
		t.Fatalf("design fail rate off: %d/10000", fails)
	}
}

func TestFlakyBandFailsSometimes(t *testing.T) {
	// find a test in the flaky band (designPct=0 so only flaky applies)
	r := rand.New(rand.NewSource(3))
	for i := 0; i < 10000; i++ {
		name := fmt.Sprintf("t%d", i)
		if !isFlaky(name, 1, 0, 1) {
			continue
		}
		pass, fail := 0, 0
		for j := 0; j < 200; j++ {
			if outcome(name, 1, 0, 1, r) {
				fail++
			} else {
				pass++
			}
		}
		if pass == 0 || fail == 0 {
			t.Fatalf("flaky test %s gave pass=%d fail=%d", name, pass, fail)
		}
		return
	}
	t.Fatal("no flaky test found in 10000 names")
}

func TestZeroPercentsNeverFail(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	for i := 0; i < 2000; i++ {
		if outcome(fmt.Sprintf("t%d", i), 1, 0, 0, r) {
			t.Fatal("failed with 0%")
		}
	}
}
