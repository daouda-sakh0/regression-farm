package store

import (
	"context"
	"testing"
	"time"
)

func TestAgeStarvedRaisesOldNightlyOneStepOnce(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	old := newReg(t, s, "team-a", "nightly", 2, "")
	fresh := newReg(t, s, "team-a", "nightly", 2, "")
	s.pool.Exec(ctx, `UPDATE regressions SET submitted_at=now()-interval '20 minutes' WHERE id=$1::uuid`, old)
	dev := newReg(t, s, "team-a", "development", 2, "") // submitted after old
	_ = dev

	ids, err := s.AgeStarved(ctx, 10*time.Minute)
	if err != nil || len(ids) != 1 || ids[0] != old {
		t.Fatalf("aged %v err=%v, want only %s", ids, err, old)
	}
	if ids, _ := s.AgeStarved(ctx, 10*time.Minute); len(ids) != 0 {
		t.Fatalf("raised twice: %v", ids)
	}
	jobs, _ := s.ClaimDispatch(ctx, "team-a", 6)
	if len(jobs) != 6 {
		t.Fatalf("claimed %d", len(jobs))
	}
	// the aged regression now ranks as development, and is older than dev, so it goes first
	for i, j := range jobs[:2] {
		if j.RegressionID != old || j.Tier != "development" {
			t.Fatalf("job %d: regression %s tier %s, want aged %s as development", i, j.RegressionID, j.Tier, old)
		}
	}
	for _, j := range jobs[4:] {
		if j.RegressionID != fresh || j.Tier != "nightly" {
			t.Fatalf("fresh nightly should be last and stay nightly: %+v", j)
		}
	}
}
