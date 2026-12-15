// Package retry decides what happens to a failed attempt: retry with backoff, fail, or exhaust.
// It is pure so the policy can be tested without a database.
package retry

import (
	"math/rand"
	"strings"
	"time"
)

type Action int

const (
	Retry   Action = iota // re-queue as attempt+1 after Backoff
	Fail                  // a real (design) failure
	Exhaust               // infra retries are used up: notify the engineer
)

type Policy struct {
	MaxAttempts       int
	Base              time.Duration // backoff for attempt 1; doubles each attempt
	FlakeRerun        bool          // rerun a design failure once; a pass becomes "flaky"
	Budget            float64       // max fraction of recent attempts that may be retries (0 = off)
	BudgetMinAttempts int           // below this many recent attempts the budget is not enforced
}

type Input struct {
	Cause          string // classifier cause, never "pass"
	Attempt        int
	PrevCause      string // cause of the previous attempt, "" for the first
	RecentRetries  int    // retries scheduled in the budget window
	RecentAttempts int    // attempts finished in the budget window
}

type Decision struct {
	Action  Action
	Backoff time.Duration
	Cause   string // for Exhaust: the cause to report (the infra cause, or "retry_budget")
}

func (p Policy) Decide(in Input) Decision {
	if in.Cause == "design" {
		if p.FlakeRerun && in.Attempt == 1 && in.PrevCause == "" {
			return Decision{Action: Retry, Backoff: 0}
		}
		return Decision{Action: Fail}
	}
	if !strings.HasPrefix(in.Cause, "infra:") || in.Attempt >= p.MaxAttempts {
		return Decision{Action: Exhaust, Cause: in.Cause}
	}
	ratio := 0.0
	if in.RecentAttempts > 0 {
		ratio = float64(in.RecentRetries) / float64(in.RecentAttempts)
	}
	if p.Budget > 0 && in.RecentAttempts >= p.BudgetMinAttempts && ratio >= p.Budget {
		return Decision{Action: Exhaust, Cause: "retry_budget"}
	}
	d := float64(p.Base) * float64(int(1)<<(in.Attempt-1))
	if p.Budget > 0 { // stretch the backoff as the retry rate approaches the budget
		r := ratio / p.Budget
		if r > 1 {
			r = 1
		}
		d *= 1 + 2*r
	}
	jitter := 0.8 + 0.4*rand.Float64()
	return Decision{Action: Retry, Backoff: time.Duration(d * jitter)}
}
