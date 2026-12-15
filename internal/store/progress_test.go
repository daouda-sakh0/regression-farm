package store

import (
	"context"
	"testing"
	"time"

	"regression-farm/internal/aggregate"
)

func outcomes(t *testing.T, s *Store, regID string) map[string]string {
	t.Helper()
	_, evs, err := s.RegressionEvents(context.Background(), regID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range evs {
		if e.Type == "outcome" {
			out[e.Job] = e.Outcome
		}
	}
	return out
}

func TestFinishAttemptRecordsOutcomeOnlyWhenItWins(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	reg := newReg(t, s, "team-a", "development", 1, "")
	j, _ := s.ClaimDispatch(ctx, "", 1)
	won, err := s.FinishAttempt(ctx, j[0].ID, 1, "passed", "")
	if err != nil || !won {
		t.Fatalf("won=%v err=%v", won, err)
	}
	won, err = s.FinishAttempt(ctx, j[0].ID, 1, "failed_design", "design")
	if err != nil || won {
		t.Fatalf("second finish must lose: won=%v err=%v", won, err)
	}
	if got := outcomes(t, s, reg); got[j[0].ID] != "passed" || len(got) != 1 {
		t.Fatalf("outcomes %v", got)
	}
	if _, st, _ := s.JobAttempt(ctx, j[0].ID); st != "passed" {
		t.Fatal(st)
	}
}

func TestScheduleRetryRecordsRetryOutcome(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	reg := newReg(t, s, "team-a", "development", 1, "")
	j, _ := s.ClaimDispatch(ctx, "", 1)
	if won, err := s.ScheduleRetry(ctx, j[0].ID, 1, "infra:oom", time.Millisecond); err != nil || !won {
		t.Fatalf("won=%v err=%v", won, err)
	}
	if got := outcomes(t, s, reg); got[j[0].ID] != "retry" {
		t.Fatalf("outcomes %v", got)
	}
}

func TestProgressRowRoundTripAndTouched(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	reg := newReg(t, s, "team-a", "development", 3, "")
	touched, err := s.TouchedRegressions(ctx, time.Now().Add(time.Hour))
	if err != nil || len(touched) != 1 || touched[0] != reg {
		t.Fatalf("a regression without a progress row is always touched: %v %v", touched, err)
	}
	c := aggregate.Counts{Queued: 1, Running: 1, Passed: 1}
	if err := s.UpsertProgress(ctx, reg, 3, c); err != nil {
		t.Fatal(err)
	}
	p, ok, err := s.StoredProgress(ctx, reg)
	if err != nil || !ok || p.Total != 3 || p.Queued != 1 || p.Running != 1 || p.Passed != 1 || p.Done || p.PassRate != 1 {
		t.Fatalf("%+v ok=%v err=%v", p, ok, err)
	}
	if touched, _ := s.TouchedRegressions(ctx, time.Now().Add(time.Hour)); len(touched) != 0 {
		t.Fatalf("no events since: want none, got %v", touched)
	}
	if touched, _ := s.TouchedRegressions(ctx, time.Now().Add(-time.Hour)); len(touched) != 0 {
		t.Fatalf("no events at all: want none, got %v", touched)
	}
	j, _ := s.ClaimDispatch(ctx, "", 1)
	s.RecordEvent(ctx, Event{JobID: j[0].ID, Attempt: 1, Type: "started"})
	if touched, _ := s.TouchedRegressions(ctx, time.Now().Add(-time.Minute)); len(touched) != 1 {
		t.Fatalf("event since: want 1, got %v", touched)
	}
	c = aggregate.Counts{Passed: 2, InfraExhausted: 1}
	s.UpsertProgress(ctx, reg, 3, c)
	if p, _, _ := s.StoredProgress(ctx, reg); !p.Done || p.InfraExhausted != 1 || p.Queued != 0 {
		t.Fatalf("upsert must overwrite: %+v", p)
	}
}

func TestViolationsProgressRowDisagreesWithJobs(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	reg := newReg(t, s, "team-a", "development", 2, "")
	s.UpsertProgress(ctx, reg, 2, aggregate.Counts{Passed: 2}) // claims done; jobs are pending
	v, _ := s.Violations(ctx)
	if !containsAll(v, "invariant 5: progress done but non-terminal jobs remain") {
		t.Fatalf("violations %v", v)
	}
	s.UpsertProgress(ctx, reg, 2, aggregate.Counts{Queued: 1}) // adds to 1, regression has 2 jobs
	v, _ = s.Violations(ctx)
	if !containsAll(v, "invariant 6: progress counts do not add up") {
		t.Fatalf("violations %v", v)
	}
}

func containsAll(vs []string, prefix string) bool {
	for _, v := range vs {
		if len(v) >= len(prefix) && v[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

// Jobs finished before outcome events existed (pre-M5 data) have none; the fold would count
// them as running forever. BackfillOutcomes writes the missing ones, once.
func TestBackfillOutcomesForPreOutcomeData(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	reg := newReg(t, s, "team-a", "development", 3, "")
	j, _ := s.ClaimDispatch(ctx, "", 3)
	// the pre-M5 paths: plain transitions and a retry with no outcome event
	s.RecordEvent(ctx, Event{JobID: j[0].ID, Attempt: 1, Type: "finished"})
	s.Transition(ctx, j[0].ID, "dispatched", "passed", "")
	s.RecordEvent(ctx, Event{JobID: j[1].ID, Attempt: 1, Type: "finished"})
	s.pool.Exec(ctx, `UPDATE jobs SET status='pending', attempt=2 WHERE id=$1::uuid`, j[1].ID)
	s.FinishAttempt(ctx, j[2].ID, 1, "failed_design", "design") // already has its outcome

	n, err := s.BackfillOutcomes(ctx)
	if err != nil || n != 2 {
		t.Fatalf("backfilled %d err=%v, want 2", n, err)
	}
	if n, _ := s.BackfillOutcomes(ctx); n != 0 {
		t.Fatalf("second backfill wrote %d, want 0", n)
	}
	total, evs, _ := s.RegressionEvents(ctx, reg)
	if c := aggregate.Fold(total, evs); c != (aggregate.Counts{Queued: 1, Passed: 1, FailedDesign: 1}) {
		t.Fatalf("fold after backfill %+v", c)
	}
}
