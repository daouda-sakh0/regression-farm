package aggregate

import (
	"math/rand"
	"testing"
)

func ev(job string, attempt int, typ, outcome string) Ev {
	return Ev{Job: job, Attempt: attempt, Type: typ, Outcome: outcome}
}

func TestFoldCountsEachJobOnceByLatestState(t *testing.T) {
	evs := []Ev{
		ev("a", 1, "started", ""), ev("a", 1, "license_acquired", ""), // running
		ev("b", 1, "started", ""), ev("b", 1, "finished", ""), ev("b", 1, "outcome", "passed"),
		ev("c", 1, "started", ""), ev("c", 1, "finished", ""), ev("c", 1, "outcome", "failed_design"),
		ev("d", 1, "finished", ""), ev("d", 1, "outcome", "retry"), // back in queue as attempt 2
		ev("e", 1, "outcome", "retry"), ev("e", 2, "started", ""), ev("e", 2, "outcome", "infra_exhausted"),
		ev("f", 1, "outcome", "flaky"),
	}
	got := Fold(8, evs) // g and h have no events: queued
	want := Counts{Queued: 3, Running: 1, Passed: 1, FailedDesign: 1, Flaky: 1, InfraExhausted: 1}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestFoldIgnoresDuplicates(t *testing.T) {
	evs := []Ev{
		ev("a", 1, "started", ""), ev("a", 1, "started", ""),
		ev("a", 1, "outcome", "passed"), ev("a", 1, "outcome", "passed"),
	}
	if got := Fold(1, evs); got != (Counts{Passed: 1}) {
		t.Fatalf("got %+v", got)
	}
}

func TestFoldOrderIndependent(t *testing.T) {
	base := []Ev{
		ev("a", 1, "started", ""), ev("a", 1, "finished", ""), ev("a", 1, "outcome", "retry"),
		ev("a", 2, "started", ""), ev("a", 2, "license_acquired", ""), ev("a", 2, "finished", ""), ev("a", 2, "outcome", "passed"),
		ev("b", 1, "started", ""), ev("b", 1, "license_acquired", ""),
		ev("c", 1, "outcome", "retry"),
	}
	want := Counts{Queued: 1, Running: 1, Passed: 1}
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 200; i++ {
		evs := append([]Ev(nil), base...)
		r.Shuffle(len(evs), func(i, j int) { evs[i], evs[j] = evs[j], evs[i] })
		if got := Fold(3, evs); got != want {
			t.Fatalf("order %v: got %+v want %+v", evs, got, want)
		}
	}
}

func TestFoldDoneAndPassRate(t *testing.T) {
	c := Fold(4, []Ev{ev("a", 1, "outcome", "passed"), ev("b", 1, "outcome", "passed"), ev("c", 1, "outcome", "failed_design"), ev("d", 1, "outcome", "infra_exhausted")})
	if !c.Done(4) {
		t.Fatal("all terminal should be done")
	}
	if pr := c.PassRate(); pr < 0.666 || pr > 0.667 {
		t.Fatalf("pass rate %v want 2/3 (infra_exhausted excluded)", pr)
	}
	if Fold(2, []Ev{ev("a", 1, "outcome", "passed")}).Done(2) {
		t.Fatal("queued job remains: not done")
	}
}
