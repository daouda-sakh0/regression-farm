package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"regression-farm/internal/retry"
)

type failure struct {
	Test     string `json:"test"`
	Attempts int    `json:"attempts"`
	Cause    string `json:"cause"`
	ExitCode *int   `json:"exit_code"`
	LogTail  string `json:"log_tail"`
}

func TestFailuresEndpointListsDesignInfraAndFlakySeparately(t *testing.T) {
	s, st := testServer(t)
	s.SetPolicy(retry.Policy{MaxAttempts: 1, Base: time.Millisecond, FlakeRerun: true})
	h := s.Handler()
	id := submit(t, h, 4)
	jobs, _ := st.ClaimDispatch(context.Background(), "", 4)
	finish(h, jobs[0].ID, 1, 0, "TEST PASSED", nil)
	finish(h, jobs[1].ID, 1, 1, "TEST FAILED: assert x", nil)
	finish(h, jobs[2].ID, 1, 3, "LICENSE ERROR: none free", nil)
	finish(h, jobs[3].ID, 1, 1, "TEST FAILED: flake", nil)
	again, _ := st.ClaimDispatch(context.Background(), "", 4)
	if len(again) != 2 {
		t.Fatalf("want 2 reruns, got %d", len(again))
	}
	finish(h, jobs[1].ID, 2, 1, "TEST FAILED: assert y", nil)
	finish(h, jobs[3].ID, 2, 0, "TEST PASSED", nil)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/regressions/"+id+"/failures", nil))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var out struct {
		Design, InfraExhausted, Flaky []failure
	}
	var raw map[string][]failure
	json.Unmarshal(w.Body.Bytes(), &raw)
	out.Design, out.InfraExhausted, out.Flaky = raw["design"], raw["infra_exhausted"], raw["flaky"]
	if len(out.Design) != 1 || out.Design[0].Test != jobs[1].TestName || out.Design[0].LogTail != "TEST FAILED: assert y" ||
		out.Design[0].Attempts != 2 || out.Design[0].ExitCode == nil || *out.Design[0].ExitCode != 1 {
		t.Fatalf("design %+v (body %s)", out.Design, w.Body)
	}
	if len(out.InfraExhausted) != 1 || out.InfraExhausted[0].Cause != "infra:license" || out.InfraExhausted[0].LogTail != "LICENSE ERROR: none free" {
		t.Fatalf("infra %+v", out.InfraExhausted)
	}
	if len(out.Flaky) != 1 || out.Flaky[0].Test != jobs[3].TestName || out.Flaky[0].LogTail != "TEST FAILED: flake" {
		t.Fatalf("flaky %+v", out.Flaky)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/regressions/00000000-0000-0000-0000-000000000000/failures", nil))
	if w.Code != 404 {
		t.Fatalf("unknown regression: %d", w.Code)
	}
}
