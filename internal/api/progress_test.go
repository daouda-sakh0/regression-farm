package api

import (
	"context"
	"testing"

	"regression-farm/internal/aggregate"
)

func TestFinishRecordsOneOutcomePerAttempt(t *testing.T) {
	s, st := testServer(t)
	h := s.Handler()
	id := submit(t, h, 2)
	a := claimOne(t, st)
	finish(h, a.ID, 1, 0, "TEST PASSED", nil)
	b := claimOne(t, st)
	finish(h, b.ID, 1, 3, "LICENSE ERROR", nil) // infra: retried
	finish(h, b.ID, 1, 3, "LICENSE ERROR", nil) // duplicate
	b2 := claimOne(t, st)
	finish(h, b2.ID, 2, 1, "TEST FAILED: x", nil)
	total, evs, err := st.RegressionEvents(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, e := range evs {
		if e.Type == "outcome" {
			got[e.Outcome]++
		}
	}
	if got["passed"] != 1 || got["retry"] != 1 || got["failed_design"] != 1 || len(got) != 3 {
		t.Fatalf("outcome events %v", got)
	}
	if c := aggregate.Fold(total, evs); c != (aggregate.Counts{Passed: 1, FailedDesign: 1}) {
		t.Fatalf("fold %+v", c)
	}
}

func TestProgressEndpointReadsAggregatedRow(t *testing.T) {
	s, st := testServer(t)
	h := s.Handler()
	id := submit(t, h, 4)
	_, out := do(h, "GET", "/v1/regressions/"+id, nil, nil)
	if out["queued"].(float64) != 4 {
		t.Fatalf("before the first aggregation the endpoint counts live: %v", out)
	}
	// A row that disagrees with the live jobs table proves which one the endpoint reads.
	st.UpsertProgress(context.Background(), id, 4, aggregate.Counts{Queued: 1, Running: 3})
	_, out = do(h, "GET", "/v1/regressions/"+id, nil, nil)
	if out["running"].(float64) != 3 || out["queued"].(float64) != 1 || out["total"].(float64) != 4 {
		t.Fatalf("want the aggregated row: %v", out)
	}
}
