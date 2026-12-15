package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"regression-farm/internal/store"
)

func testServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	url := os.Getenv("FARM_DB_URL")
	if url == "" {
		t.Fatal("FARM_DB_URL not set: run via scripts/with-db.sh")
	}
	ctx := context.Background()
	admin, _ := pgxpool.New(ctx, url)
	schema := fmt.Sprintf("a_%d", time.Now().UnixNano())
	admin.Exec(ctx, "CREATE SCHEMA "+schema)
	cfg, _ := pgxpool.ParseConfig(url)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, _ := pgxpool.NewWithConfig(ctx, cfg)
	t.Cleanup(func() { pool.Close(); admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); admin.Close() })
	st := store.New(pool)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return NewServer(st), st
}

func do(h http.Handler, method, path string, body any, hdr map[string]string) (int, map[string]any) {
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(method, path, bytes.NewReader(b))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func submit(t *testing.T, h http.Handler, n int) string {
	t.Helper()
	code, out := do(h, "POST", "/v1/regressions", map[string]any{"owner": "alice", "team": "team-a", "tier": "development", "type": "adhoc", "tests": n}, nil)
	if code != 202 {
		t.Fatalf("submit: %d %v", code, out)
	}
	return out["id"].(string)
}

func TestSubmitValidation(t *testing.T) {
	s, _ := testServer(t)
	h := s.Handler()
	cases := []map[string]any{
		{"owner": "a", "team": "team-a", "tier": "bogus", "type": "adhoc", "tests": 5},
		{"owner": "a", "team": "nope", "tier": "nightly", "type": "adhoc", "tests": 5},
		{"owner": "a", "team": "team-a", "tier": "nightly", "type": "adhoc", "tests": 0},
		{"owner": "a", "team": "team-a", "tier": "nightly", "type": "adhoc", "tests": 5001},
		{"owner": "a", "team": "team-a", "tier": "nightly", "type": "weekly", "tests": 5},
		{"owner": "", "team": "team-a", "tier": "nightly", "type": "adhoc", "tests": 5},
	}
	for i, c := range cases {
		if code, _ := do(h, "POST", "/v1/regressions", c, nil); code != 400 {
			t.Errorf("case %d: want 400 got %d", i, code)
		}
	}
}

func TestSubmitIdempotencyKey(t *testing.T) {
	s, _ := testServer(t)
	h := s.Handler()
	body := map[string]any{"owner": "a", "team": "team-a", "tier": "nightly", "type": "nightly", "tests": 3}
	_, o1 := do(h, "POST", "/v1/regressions", body, map[string]string{"Idempotency-Key": "k"})
	_, o2 := do(h, "POST", "/v1/regressions", body, map[string]string{"Idempotency-Key": "k"})
	if o1["id"] != o2["id"] {
		t.Fatalf("%v vs %v", o1, o2)
	}
}

func TestEventLifecyclePassed(t *testing.T) {
	s, st := testServer(t)
	h := s.Handler()
	id := submit(t, h, 1)
	jobs, _ := st.ClaimDispatch(context.Background(), "", 5)
	j := jobs[0].ID
	ev := func(typ string, extra map[string]any) int {
		m := map[string]any{"job_id": j, "attempt": 1, "type": typ}
		for k, v := range extra {
			m[k] = v
		}
		c, _ := do(h, "POST", "/v1/events", m, nil)
		return c
	}
	if ev("started", map[string]any{"pod": "p"}) != 200 || ev("license_acquired", map[string]any{"token": "tok1"}) != 200 {
		t.Fatal("event rejected")
	}
	_, out := do(h, "GET", "/v1/regressions/"+id, nil, nil)
	if out["running"].(float64) != 1 {
		t.Fatalf("not running: %v", out)
	}
	if ev("finished", map[string]any{"exit_code": 0, "token": "tok1"}) != 200 {
		t.Fatal("finished rejected")
	}
	ev("finished", map[string]any{"exit_code": 0, "token": "tok1"}) // duplicate
	_, out = do(h, "GET", "/v1/regressions/"+id, nil, nil)
	if out["passed"].(float64) != 1 || out["done"] != true || out["total"].(float64) != 1 {
		t.Fatalf("%v", out)
	}
	if v, _ := st.Violations(context.Background()); len(v) != 0 {
		t.Fatalf("violations %v", v)
	}
}

func TestFinishedOutcomes(t *testing.T) {
	cases := []struct {
		name   string
		exit   int
		log    string
		status string
	}{
		{"pass", 0, "TEST PASSED", "passed"},
		{"design", 1, "TEST FAILED: assertion", "failed_design"},
		{"segfault is not a design failure", 139, "segfault", "infra_exhausted"},
		{"license is not a design failure", 3, "LICENSE ERROR", "infra_exhausted"},
		{"exit 1 without TEST FAILED is not design", 1, "weird", "infra_exhausted"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, st := testServer(t)
			h := s.Handler()
			submit(t, h, 1)
			jobs, _ := st.ClaimDispatch(context.Background(), "", 5)
			do(h, "POST", "/v1/events", map[string]any{"job_id": jobs[0].ID, "attempt": 1, "type": "finished", "exit_code": c.exit, "log_tail": c.log}, nil)
			_, status, _ := st.JobAttempt(context.Background(), jobs[0].ID)
			if status != c.status {
				t.Fatalf("status %s want %s", status, c.status)
			}
			if v, _ := st.Violations(context.Background()); len(v) != 0 {
				t.Fatalf("violations %v", v)
			}
		})
	}
}

func TestStaleAttemptEventIgnored(t *testing.T) {
	s, st := testServer(t)
	h := s.Handler()
	submit(t, h, 1)
	jobs, _ := st.ClaimDispatch(context.Background(), "", 5)
	do(h, "POST", "/v1/events", map[string]any{"job_id": jobs[0].ID, "attempt": 7, "type": "finished", "exit_code": 0}, nil)
	_, status, _ := st.JobAttempt(context.Background(), jobs[0].ID)
	if status != "dispatched" {
		t.Fatalf("stale event changed status to %s", status)
	}
}

func TestEventValidation(t *testing.T) {
	s, _ := testServer(t)
	h := s.Handler()
	if c, _ := do(h, "POST", "/v1/events", map[string]any{"job_id": "not-a-uuid", "attempt": 1, "type": "finished"}, nil); c != 400 {
		t.Fatalf("got %d", c)
	}
	if c, _ := do(h, "GET", "/v1/regressions/00000000-0000-0000-0000-000000000000", nil, nil); c != 404 {
		t.Fatalf("got %d", c)
	}
}
