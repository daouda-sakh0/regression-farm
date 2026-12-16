package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv("FARM_DB_URL")
	if url == "" {
		t.Fatal("FARM_DB_URL not set: run via scripts/with-db.sh (make test does this)")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("t_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, _ := pgxpool.ParseConfig(url)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})
	s := New(pool)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

func tests(n int) []TestSpec {
	var out []TestSpec
	for i := 0; i < n; i++ {
		out = append(out, TestSpec{Name: fmt.Sprintf("t%d", i), Seed: int64(i)})
	}
	return out
}

func newReg(t *testing.T, s *Store, team, tier string, n int, key string) string {
	t.Helper()
	id, _, err := s.CreateRegression(context.Background(), NewRegression{Owner: "alice", Team: team, Tier: tier, Type: "adhoc", IdemKey: key, Tests: tests(n)})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestMigrateIsIdempotent(t *testing.T) {
	s := testStore(t)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCreateRegressionIdempotentOnKey(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	id1 := newReg(t, s, "team-a", "development", 5, "k1")
	id2, created, err := s.CreateRegression(ctx, NewRegression{Owner: "alice", Team: "team-a", Tier: "development", Type: "adhoc", IdemKey: "k1", Tests: tests(5)})
	if err != nil || created || id2 != id1 {
		t.Fatalf("id1=%s id2=%s created=%v err=%v", id1, id2, created, err)
	}
	p, _ := s.Progress(ctx, id1)
	if p.Total != 5 {
		t.Fatalf("duplicate submit created jobs: total=%d", p.Total)
	}
}

func TestLeaseIndexesRejectSecondActiveLease(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	id := newReg(t, s, "team-a", "development", 2, "")
	jobs, _ := s.ClaimDispatch(ctx, "", 10)
	if len(jobs) != 2 {
		t.Fatalf("claimed %d", len(jobs))
	}
	if err := s.AcquireLease(ctx, jobs[0].ID, 1, "tokA"); err != nil {
		t.Fatal(err)
	}
	if err := s.AcquireLease(ctx, jobs[0].ID, 2, "tokB"); err == nil {
		t.Fatal("second active lease for same job accepted")
	}
	if err := s.AcquireLease(ctx, jobs[1].ID, 1, "tokA"); err == nil {
		t.Fatal("same token held by two jobs accepted")
	}
	if err := s.ReleaseLease(ctx, jobs[0].ID, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.AcquireLease(ctx, jobs[1].ID, 1, "tokA"); err != nil {
		t.Fatalf("token reuse after release rejected: %v", err)
	}
	_ = id
}

func TestTransitionConditionalSecondLoses(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	newReg(t, s, "team-a", "development", 1, "")
	j, _ := s.ClaimDispatch(ctx, "", 1)
	won1, err := s.Transition(ctx, j[0].ID, "dispatched", "running", "")
	won2, _ := s.Transition(ctx, j[0].ID, "dispatched", "running", "")
	if err != nil || !won1 || won2 {
		t.Fatalf("won1=%v won2=%v err=%v", won1, won2, err)
	}
}

func TestRecordEventIdempotent(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	newReg(t, s, "team-a", "development", 1, "")
	j, _ := s.ClaimDispatch(ctx, "", 1)
	ev := Event{JobID: j[0].ID, Attempt: 1, Type: "started"}
	ins1, err := s.RecordEvent(ctx, ev)
	ins2, _ := s.RecordEvent(ctx, ev)
	if err != nil || !ins1 || ins2 {
		t.Fatalf("ins1=%v ins2=%v err=%v", ins1, ins2, err)
	}
}

func TestClaimDispatchOrdersByTierAndLimits(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	nightly := newReg(t, s, "team-a", "nightly", 3, "")
	time.Sleep(10 * time.Millisecond)
	tape := newReg(t, s, "team-a", "tapeout", 2, "")
	jobs, err := s.ClaimDispatch(ctx, "", 4)
	if err != nil || len(jobs) != 4 {
		t.Fatalf("n=%d err=%v", len(jobs), err)
	}
	for i := 0; i < 2; i++ {
		if jobs[i].RegressionID != tape || jobs[i].Tier != "tapeout" || jobs[i].Team != "team-a" {
			t.Fatalf("job %d not tapeout first: %+v", i, jobs[i])
		}
	}
	if jobs[2].RegressionID != nightly {
		t.Fatal("nightly not after tapeout")
	}
	again, _ := s.ClaimDispatch(ctx, "", 10)
	if len(again) != 1 {
		t.Fatalf("already-claimed jobs re-claimed: %d", len(again))
	}
}

func TestInFlightCountsDispatchedAndRunning(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	newReg(t, s, "team-a", "development", 3, "")
	j, _ := s.ClaimDispatch(ctx, "", 2)
	s.Transition(ctx, j[0].ID, "dispatched", "running", "")
	n, err := s.InFlight(ctx, "team-a")
	if err != nil || n != 2 {
		t.Fatalf("inflight=%d err=%v", n, err)
	}
}

func TestProgressCountsAddUpAndRegressionFinishes(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	id := newReg(t, s, "team-a", "development", 3, "")
	j, _ := s.ClaimDispatch(ctx, "", 3)
	s.Transition(ctx, j[0].ID, "dispatched", "passed", "")
	s.Transition(ctx, j[1].ID, "dispatched", "failed_design", "design")
	p, _ := s.Progress(ctx, id)
	if p.Queued+p.Running+p.Terminal() != p.Total || p.Done {
		t.Fatalf("%+v", p)
	}
	s.Transition(ctx, j[2].ID, "dispatched", "passed", "")
	if _, err := s.FinishRegressionIfDone(ctx, id); err != nil {
		t.Fatal(err)
	}
	p, _ = s.Progress(ctx, id)
	if !p.Done || p.Passed != 2 || p.FailedDesign != 1 || p.FinishedAt == nil {
		t.Fatalf("%+v", p)
	}
}

func TestViolationsCleanAndDetectsDoneMismatch(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	id := newReg(t, s, "team-a", "development", 1, "")
	if v, err := s.Violations(ctx); err != nil || len(v) != 0 {
		t.Fatalf("fresh store violations: %v %v", v, err)
	}
	// force finished_at while a job is still pending: invariant 5 must flag it
	s.pool.Exec(ctx, "UPDATE regressions SET finished_at=now() WHERE id=$1", id)
	v, _ := s.Violations(ctx)
	if len(v) != 1 || !strings.Contains(v[0], "done") {
		t.Fatalf("violations: %v", v)
	}
}

func TestInvariant4InfraNeverFailedDesign(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	newReg(t, s, "team-a", "development", 1, "")
	j, _ := s.ClaimDispatch(ctx, "", 1)
	s.Transition(ctx, j[0].ID, "dispatched", "failed_design", "infra:oom")
	v, _ := s.Violations(ctx)
	if len(v) != 1 || !strings.Contains(v[0], "infra") {
		t.Fatalf("violations: %v", v)
	}
}

func TestClaimDispatchPerTeam(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	newReg(t, s, "team-a", "development", 3, "")
	newReg(t, s, "team-b", "development", 3, "")
	jobs, _ := s.ClaimDispatch(ctx, "team-b", 10)
	if len(jobs) != 3 {
		t.Fatalf("claimed %d", len(jobs))
	}
	for _, j := range jobs {
		if j.Team != "team-b" {
			t.Fatalf("wrong team %s", j.Team)
		}
	}
}
