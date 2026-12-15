package retry

import (
	"testing"
	"time"
)

func pol() Policy {
	return Policy{MaxAttempts: 3, Base: 2 * time.Second, Budget: 0.2, BudgetMinAttempts: 10}
}

func TestInfraRetriedWithExponentialBackoffUntilMax(t *testing.T) {
	p := pol()
	for attempt, want := range map[int]time.Duration{1: 2 * time.Second, 2: 4 * time.Second} {
		d := p.Decide(Input{Cause: "infra:oom", Attempt: attempt})
		if d.Action != Retry {
			t.Fatalf("attempt %d: %+v", attempt, d)
		}
		lo, hi := time.Duration(float64(want)*0.8), time.Duration(float64(want)*1.2)
		if d.Backoff < lo || d.Backoff > hi {
			t.Fatalf("attempt %d backoff %v not in [%v,%v]", attempt, d.Backoff, lo, hi)
		}
	}
	if d := p.Decide(Input{Cause: "infra:oom", Attempt: 3}); d.Action != Exhaust || d.Cause != "infra:oom" {
		t.Fatalf("attempt 3: %+v", d)
	}
}

func TestDesignNeverRetried(t *testing.T) {
	if d := pol().Decide(Input{Cause: "design", Attempt: 1}); d.Action != Fail {
		t.Fatalf("%+v", d)
	}
}

func TestFlakeRerunOnceThenFail(t *testing.T) {
	p := pol()
	p.FlakeRerun = true
	if d := p.Decide(Input{Cause: "design", Attempt: 1}); d.Action != Retry {
		t.Fatalf("first design failure should rerun: %+v", d)
	}
	if d := p.Decide(Input{Cause: "design", Attempt: 2, PrevCause: "design"}); d.Action != Fail {
		t.Fatalf("second design failure is real: %+v", d)
	}
}

func TestRetryBudgetExceededExhaustsWithBudgetCause(t *testing.T) {
	p := pol()
	d := p.Decide(Input{Cause: "infra:license", Attempt: 1, RecentRetries: 5, RecentAttempts: 20})
	if d.Action != Exhaust || d.Cause != "retry_budget" {
		t.Fatalf("%+v", d)
	}
	// below budget, or too few samples to judge: still retry
	if d := p.Decide(Input{Cause: "infra:license", Attempt: 1, RecentRetries: 1, RecentAttempts: 20}); d.Action != Retry {
		t.Fatalf("%+v", d)
	}
	if d := p.Decide(Input{Cause: "infra:license", Attempt: 1, RecentRetries: 3, RecentAttempts: 4}); d.Action != Retry {
		t.Fatalf("small sample must not trip budget: %+v", d)
	}
}

func TestBudgetStretchesBackoffNearLimit(t *testing.T) {
	p := pol()
	calm := p.Decide(Input{Cause: "infra:oom", Attempt: 1, RecentRetries: 0, RecentAttempts: 100})
	hot := p.Decide(Input{Cause: "infra:oom", Attempt: 1, RecentRetries: 19, RecentAttempts: 100})
	if hot.Backoff <= calm.Backoff*3/2 {
		t.Fatalf("backoff not stretched near budget: calm=%v hot=%v", calm.Backoff, hot.Backoff)
	}
}
