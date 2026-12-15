package aggregate_test

import (
	"context"
	"fmt"
	"testing"

	"regression-farm/internal/aggregate"
	"regression-farm/internal/store"
	"regression-farm/internal/store/storetest"
)

func progress(t *testing.T, st *store.Store, reg string) store.Progress {
	t.Helper()
	p, ok, err := st.StoredProgress(context.Background(), reg)
	if err != nil || !ok {
		t.Fatalf("no progress row: ok=%v err=%v", ok, err)
	}
	return p
}

func TestTickWritesProgressAsTheRunAdvances(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	var tests []store.TestSpec
	for i := 0; i < 3; i++ {
		tests = append(tests, store.TestSpec{Name: fmt.Sprint("t", i), Seed: int64(i)})
	}
	reg, _, err := st.CreateRegression(ctx, store.NewRegression{Owner: "o", Team: "team-a", Tier: "nightly", Type: "nightly", Tests: tests})
	if err != nil {
		t.Fatal(err)
	}
	a := &aggregate.Aggregator{St: st}
	if err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if p := progress(t, st, reg); p.Queued != 3 || p.Total != 3 || p.Done {
		t.Fatalf("after submit: %+v", p)
	}
	jobs, _ := st.ClaimDispatch(ctx, "", 3)
	st.RecordEvent(ctx, store.Event{JobID: jobs[0].ID, Attempt: 1, Type: "started"})
	st.RecordEvent(ctx, store.Event{JobID: jobs[0].ID, Attempt: 1, Type: "started"}) // duplicate
	a.Tick(ctx)
	if p := progress(t, st, reg); p.Running != 1 || p.Queued != 2 {
		t.Fatalf("after start: %+v", p)
	}
	for _, j := range jobs {
		if won, err := st.FinishAttempt(ctx, j.ID, 1, "passed", ""); !won || err != nil {
			t.Fatal(won, err)
		}
	}
	a.Tick(ctx)
	if p := progress(t, st, reg); p.Passed != 3 || !p.Done || p.PassRate != 1 {
		t.Fatalf("after finish: %+v", p)
	}
	if v, _ := st.Violations(ctx); len(v) != 0 {
		t.Fatal(v)
	}
}
