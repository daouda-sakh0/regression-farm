// Package aggregate turns the job event log into per-regression progress.
package aggregate

// Ev is one job_events row as the aggregator sees it. Outcome is set on "outcome"
// events: retry | passed | failed_design | flaky | infra_exhausted.
type Ev struct {
	Job     string
	Attempt int
	Type    string
	Outcome string
}

type Counts struct {
	Queued, Running, Passed, FailedDesign, Flaky, InfraExhausted int
}

// rank orders events within an attempt. Events are deduplicated and can arrive in any
// order, so each job's state is the event with the highest (attempt, rank): a late
// "started" never undoes an outcome, and a duplicate changes nothing.
func rank(typ string) int {
	switch typ {
	case "started", "license_acquired":
		return 1
	case "finished":
		return 2
	case "outcome":
		return 3
	}
	return 0
}

// Fold counts a regression of total jobs from its events. Jobs with no events are queued.
func Fold(total int, evs []Ev) Counts {
	latest := map[string]Ev{}
	for _, e := range evs {
		if rank(e.Type) == 0 {
			continue
		}
		cur, ok := latest[e.Job]
		if !ok || e.Attempt > cur.Attempt || (e.Attempt == cur.Attempt && rank(e.Type) > rank(cur.Type)) {
			latest[e.Job] = e
		}
	}
	var c Counts
	for _, e := range latest {
		switch {
		case e.Type != "outcome":
			c.Running++ // started, or finished and awaiting its outcome
		case e.Outcome == "passed":
			c.Passed++
		case e.Outcome == "failed_design":
			c.FailedDesign++
		case e.Outcome == "flaky":
			c.Flaky++
		case e.Outcome == "infra_exhausted":
			c.InfraExhausted++
		default: // retry: back in the queue for the next attempt
			c.Queued++
		}
	}
	c.Queued += total - len(latest)
	return c
}

func (c Counts) Terminal() int { return c.Passed + c.FailedDesign + c.Flaky + c.InfraExhausted }

// Done is true once every job is terminal.
func (c Counts) Done(total int) bool { return total > 0 && c.Terminal() == total }

// PassRate is passed / (passed + failed_design + flaky); infra-exhausted jobs say nothing
// about the design, so they are left out.
func (c Counts) PassRate() float64 {
	if d := c.Passed + c.FailedDesign + c.Flaky; d > 0 {
		return float64(c.Passed) / float64(d)
	}
	return 0
}
