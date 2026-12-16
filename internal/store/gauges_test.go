package store

import (
	"context"
	"testing"
	"time"
)

func TestGauges(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	old := newReg(t, s, "team-a", "nightly", 2, "")
	s.pool.Exec(ctx, `UPDATE regressions SET submitted_at=now()-interval '90 seconds' WHERE id=$1::uuid`, old)
	newReg(t, s, "team-b", "tapeout", 3, "")
	j, _ := s.ClaimDispatch(ctx, "team-b", 1)
	s.Transition(ctx, j[0].ID, "dispatched", "running", "")
	s.AcquireLease(ctx, j[0].ID, 1, "tok")
	s.AddSnapshot(ctx, Snapshot{Total: 20, InUse: 4, Ours: 1, Desk: 3})
	g, err := s.Gauges(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if g.LeasesActive != 1 || g.Running != 1 || g.OpenRegressions != 2 || g.PoolTotal != 20 || g.InUse != 4 {
		t.Fatalf("%+v", g)
	}
	if g.Pending["nightly"] != 2 || g.Pending["tapeout"] != 2 {
		t.Fatalf("pending %v", g.Pending)
	}
	if a := g.OldestPending["nightly"]; a < 89 || a > 120 {
		t.Fatalf("oldest nightly pending age %v", a)
	}
	if a := g.OldestPending["tapeout"]; a > 10 {
		t.Fatalf("tapeout pending age %v", a)
	}
	mark := time.Now()
	if _, ok, _ := s.OldestEventSince(ctx, mark); ok {
		t.Fatal("no events after mark")
	}
	s.RecordEvent(ctx, Event{JobID: j[0].ID, Attempt: 1, Type: "started"})
	if at, ok, err := s.OldestEventSince(ctx, mark.Add(-time.Second)); !ok || err != nil || time.Since(at) > 5*time.Second {
		t.Fatalf("oldest event since: %v %v %v", at, ok, err)
	}
}
