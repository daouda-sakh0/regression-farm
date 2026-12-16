package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"regression-farm/internal/report"
)

func TestTeamReport(t *testing.T) {
	s, st := testServer(t)
	h := s.Handler()
	submit(t, h, 2) // team-a, finished below
	submit(t, h, 1) // team-a, left queued
	do(h, "POST", "/v1/regressions", map[string]any{"owner": "bob", "team": "team-b", "tier": "nightly", "type": "adhoc", "tests": 3}, nil)
	jobs, _ := st.ClaimDispatch(context.Background(), "team-a", 2)
	finish(h, jobs[0].ID, 1, 0, "TEST PASSED", nil)
	finish(h, jobs[1].ID, 1, 3, "LICENSE ERROR", nil) // infra attempt, retried
	time.Sleep(50 * time.Millisecond)                 // let the retry backoff elapse so it is claimed before the other queued job
	j := claimOne(t, st)
	if j.ID != jobs[1].ID {
		t.Fatalf("claimed %s, want the retry of %s", j.ID, jobs[1].ID)
	}
	finish(h, j.ID, 2, 1, "TEST FAILED: x", nil)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/teams/team-a/report?since=1h", nil))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var body struct {
		Team   string        `json:"team"`
		Report report.Report `json:"report"`
	}
	json.Unmarshal(w.Body.Bytes(), &body)
	r := body.Report
	if body.Team != "team-a" {
		t.Fatalf("team %q", body.Team)
	}
	if r.Regressions.Submitted != 2 || r.Regressions.Finished != 1 || r.Turnaround.Count != 1 || r.Turnaround.ByTier["development"].Count != 1 {
		t.Fatalf("regressions %+v turnaround %+v", r.Regressions, r.Turnaround)
	}
	if r.Jobs.Total != 3 || r.Jobs.Passed != 1 || r.Jobs.FailedDesign != 1 || r.PassRate != 0.5 {
		t.Fatalf("jobs %+v pass_rate %v", r.Jobs, r.PassRate)
	}
	if r.Attempts != 3 || r.InfraAttempts != 1 {
		t.Fatalf("attempts %d infra %d", r.Attempts, r.InfraAttempts)
	}

	for path, want := range map[string]int{
		"/v1/teams/nope/report":                              404,
		"/v1/teams/team-a/report?since=yesterday":            400,
		"/v1/teams/team-a/report":                            200, // default window
		"/v1/teams/team-a/report?since=2020-01-01T00:00:00Z": 200,
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Errorf("%s: %d want %d", path, w.Code, want)
		}
	}
}
