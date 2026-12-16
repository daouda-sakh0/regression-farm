// Package api is farmd's HTTP surface: submission, progress reads and runner event ingestion.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"time"

	"regression-farm/internal/classifier"
	"regression-farm/internal/metrics"
	"regression-farm/internal/report"
	"regression-farm/internal/retry"
	"regression-farm/internal/store"
)

type Server struct {
	st     *store.Store
	policy retry.Policy
	M      *metrics.M // optional
}

func NewServer(st *store.Store, p retry.Policy) *Server { return &Server{st: st, policy: p} }

func (s *Server) SetPolicy(p retry.Policy) { s.policy = p }

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/regressions", s.submit)
	mux.HandleFunc("GET /v1/regressions/{id}", s.progress)
	mux.HandleFunc("GET /v1/regressions/{id}/failures", s.failures)
	mux.HandleFunc("GET /v1/teams/{team}/report", s.teamReport)
	mux.HandleFunc("POST /v1/events", s.event)
	mux.HandleFunc("GET /v1/check", s.check)
	mux.HandleFunc("GET /v1/notifications", s.notifications)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func bad(w http.ResponseWriter, format string, a ...any) {
	writeJSON(w, 400, map[string]string{"error": fmt.Sprintf(format, a...)})
}

type submitReq struct {
	Owner, Team, Tier, Type string
	Tests                   json.RawMessage `json:"tests"`
}

func (s *Server) submit(w http.ResponseWriter, r *http.Request) {
	var req submitReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		bad(w, "bad json")
		return
	}
	var tests []store.TestSpec
	var n int
	if err := json.Unmarshal(req.Tests, &n); err == nil {
		if n < 1 || n > 5000 {
			bad(w, "tests must be between 1 and 5000")
			return
		}
		for i := 0; i < n; i++ {
			tests = append(tests, store.TestSpec{Name: fmt.Sprintf("test_%04d", i), Seed: int64(i)})
		}
	} else if err := json.Unmarshal(req.Tests, &tests); err != nil || len(tests) < 1 || len(tests) > 5000 {
		bad(w, "tests must be a count or a list of 1..5000 {name,seed}")
		return
	}
	if req.Owner == "" {
		bad(w, "owner required")
		return
	}
	if !store.ValidTier(req.Tier) {
		bad(w, "tier must be tapeout|critical|development|nightly")
		return
	}
	if req.Type != "nightly" && req.Type != "adhoc" {
		bad(w, "type must be nightly|adhoc")
		return
	}
	if ok, err := s.st.TeamExists(r.Context(), req.Team); err != nil || !ok {
		bad(w, "unknown team %q", req.Team)
		return
	}
	id, _, err := s.st.CreateRegression(r.Context(), store.NewRegression{
		Owner: req.Owner, Team: req.Team, Tier: req.Tier, Type: req.Type,
		IdemKey: r.Header.Get("Idempotency-Key"), Tests: tests})
	if err != nil {
		log.Printf("create regression: %v", err)
		writeJSON(w, 500, map[string]string{"error": "internal"})
		return
	}
	writeJSON(w, 202, map[string]string{"id": id})
}

func (s *Server) progress(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		bad(w, "bad id")
		return
	}
	if ok, _ := s.st.RegressionExists(r.Context(), id); !ok {
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	// The aggregator's row (a second or two stale) is the read path; before its first
	// tick for a new regression, count live.
	p, ok, err := s.st.StoredProgress(r.Context(), id)
	if err == nil && !ok {
		p, err = s.st.Progress(r.Context(), id)
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "internal"})
		return
	}
	elapsed := 0.0
	if p.FinishedAt != nil {
		elapsed = p.FinishedAt.Sub(p.SubmittedAt).Seconds()
	}
	writeJSON(w, 200, map[string]any{
		"id": id, "total": p.Total, "queued": p.Queued, "running": p.Running, "passed": p.Passed,
		"failed_design": p.FailedDesign, "flaky": p.Flaky, "infra_exhausted": p.InfraExhausted,
		"pass_rate": p.PassRate, "done": p.Done, "turnaround_seconds": elapsed,
	})
}

func (s *Server) failures(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		bad(w, "bad id")
		return
	}
	if ok, _ := s.st.RegressionExists(r.Context(), id); !ok {
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	fs, err := s.st.Failures(r.Context(), id)
	if err != nil {
		log.Printf("failures %s: %v", id, err)
		writeJSON(w, 500, map[string]string{"error": "internal"})
		return
	}
	out := map[string][]store.Failure{"design": {}, "infra_exhausted": {}, "flaky": {}}
	for _, f := range fs {
		k := map[string]string{"failed_design": "design", "infra_exhausted": "infra_exhausted", "flaky": "flaky"}[f.Status]
		out[k] = append(out[k], f)
	}
	writeJSON(w, 200, out)
}

// teamReport covers regressions submitted since ?since= (a Go duration such as 24h, or an
// RFC 3339 time; default 24h).
func (s *Server) teamReport(w http.ResponseWriter, r *http.Request) {
	team := r.PathValue("team")
	since := time.Now().Add(-24 * time.Hour)
	if q := r.URL.Query().Get("since"); q != "" {
		if d, err := time.ParseDuration(q); err == nil {
			since = time.Now().Add(-d)
		} else if t, err := time.Parse(time.RFC3339, q); err == nil {
			since = t
		} else {
			bad(w, "since must be a duration (24h) or RFC 3339 time")
			return
		}
	}
	if ok, err := s.st.TeamExists(r.Context(), team); err != nil || !ok {
		writeJSON(w, 404, map[string]string{"error": "unknown team"})
		return
	}
	d, err := s.st.TeamReportData(r.Context(), team, since)
	if err != nil {
		log.Printf("report %s: %v", team, err)
		writeJSON(w, 500, map[string]string{"error": "internal"})
		return
	}
	writeJSON(w, 200, map[string]any{"team": team, "since": since.UTC().Format(time.RFC3339), "report": report.Summarize(d)})
}

func (s *Server) check(w http.ResponseWriter, r *http.Request) {
	v, err := s.st.Violations(r.Context())
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": len(v) == 0, "violations": v})
}

type EventReq struct {
	JobID    string `json:"job_id"`
	Attempt  int    `json:"attempt"`
	Type     string `json:"type"` // started | license_acquired | finished
	Pod      string `json:"pod"`
	Token    string `json:"token"`
	ExitCode *int   `json:"exit_code"`
	Signal   string `json:"signal"`
	TimedOut bool   `json:"timed_out"`
	LogTail  string `json:"log_tail"`
	Reason   string `json:"reason"` // pod reason, set by the reconciler
}

func (s *Server) event(w http.ResponseWriter, r *http.Request) {
	var e EventReq
	if err := json.NewDecoder(r.Body).Decode(&e); err != nil || !uuidRe.MatchString(e.JobID) {
		bad(w, "bad event")
		return
	}
	if e.Type != "started" && e.Type != "license_acquired" && e.Type != "finished" {
		bad(w, "bad event type")
		return
	}
	if err := s.Ingest(r.Context(), e); err != nil {
		log.Printf("ingest %s/%d/%s: %v", e.JobID, e.Attempt, e.Type, err)
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// Ingest applies a lifecycle event. It is idempotent on (job, attempt, type) and ignores
// events for attempts other than the job's current one.
func (s *Server) Ingest(ctx context.Context, e EventReq) error {
	attempt, _, lastCause, err := s.st.JobState(ctx, e.JobID)
	if err != nil {
		return err
	}
	if e.Attempt != attempt {
		return nil // stale attempt
	}
	detail := map[string]any{"pod": e.Pod, "token": e.Token, "signal": e.Signal, "timed_out": e.TimedOut, "log_tail": e.LogTail, "reason": e.Reason}
	cause := ""
	if e.Type == "finished" {
		cause = classifier.Classify(classifier.Facts{ExitCode: derefInt(e.ExitCode, -1), LogTail: e.LogTail, TimedOut: e.TimedOut, PodReason: e.Reason})
	}
	inserted, err := s.st.RecordEvent(ctx, store.Event{JobID: e.JobID, Attempt: e.Attempt, Type: e.Type, Cause: cause, ExitCode: e.ExitCode, Detail: detail})
	if err != nil || !inserted {
		return err
	}
	switch e.Type {
	case "started":
		var won bool
		if won, err = s.st.Transition(ctx, e.JobID, "dispatched", "running", ""); won && err == nil && s.M != nil {
			if tier, team, at, terr := s.st.JobTiming(ctx, e.JobID); terr == nil && at != nil {
				s.M.QueueWait.WithLabelValues(tier, team).Observe(time.Since(*at).Seconds())
			}
		}
	case "license_acquired":
		if e.Token == "" {
			return fmt.Errorf("license_acquired without token")
		}
		err = s.st.AcquireLease(ctx, e.JobID, e.Attempt, e.Token)
	case "finished":
		if err = s.st.ReleaseLease(ctx, e.JobID, e.Attempt); err != nil {
			return err
		}
		return s.finish(ctx, e, cause, lastCause)
	}
	return err
}

// finish applies the classified outcome: pass, retry, design failure, or exhaustion.
func (s *Server) finish(ctx context.Context, e EventReq, cause, prevCause string) error {
	to, c := "passed", ""
	if cause == classifier.Pass {
		if prevCause == "design" {
			to = "flaky" // failed once for design reasons, then passed on rerun
		}
	} else {
		retries, attempts, err := s.st.RetryStats(ctx, time.Minute)
		if err != nil {
			return err
		}
		d := s.policy.Decide(retry.Input{Cause: cause, Attempt: e.Attempt, PrevCause: prevCause, RecentRetries: retries, RecentAttempts: attempts})
		switch d.Action {
		case retry.Retry:
			won, err := s.st.ScheduleRetry(ctx, e.JobID, e.Attempt, cause, d.Backoff)
			if err == nil && won {
				s.observe(ctx, e, "retry", cause)
			}
			return err // if !won, someone else already moved the job
		case retry.Fail:
			to, c = "failed_design", "design"
		case retry.Exhaust:
			to, c = "infra_exhausted", d.Cause
		}
	}
	won, err := s.st.FinishAttempt(ctx, e.JobID, e.Attempt, to, c)
	if err != nil {
		return err
	}
	if won {
		oc := cause
		if to == "infra_exhausted" {
			oc = c // the recorded cause: the classified one, or retry_budget
		}
		s.observe(ctx, e, to, oc)
	}
	reg, err := s.st.RegressionOf(ctx, e.JobID)
	if err != nil {
		return err
	}
	if won && to == "infra_exhausted" {
		owner, err := s.st.OwnerOf(ctx, reg)
		if err != nil {
			return err
		}
		if err := s.st.AddNotification(ctx, owner, reg, e.JobID, c); err != nil {
			return err
		}
	}
	f, err := s.st.FinishRegressionIfDone(ctx, reg)
	if err == nil && f != nil && s.M != nil {
		s.M.Turnaround.WithLabelValues(f.Tier, f.Type).Observe(f.Turnaround.Seconds())
	}
	return err
}

// observe records a decided attempt: its outcome and cause, and its runtime if the runner
// reported starting it. Called once per attempt (only by the call whose transition won).
func (s *Server) observe(ctx context.Context, e EventReq, result, cause string) {
	if s.M == nil {
		return
	}
	s.M.Jobs.WithLabelValues(result, cause).Inc()
	switch result {
	case "retry":
		s.M.Retries.WithLabelValues(cause).Inc()
	case "infra_exhausted":
		s.M.InfraExhausted.WithLabelValues(cause).Inc()
	}
	if at, ok, err := s.st.EventAt(ctx, e.JobID, e.Attempt, "started"); err == nil && ok {
		s.M.JobRuntime.WithLabelValues(result).Observe(time.Since(at).Seconds())
	}
}

func (s *Server) notifications(w http.ResponseWriter, r *http.Request) {
	ns, err := s.st.Notifications(r.Context(), r.URL.Query().Get("owner"))
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "internal"})
		return
	}
	out := []map[string]any{}
	for _, n := range ns {
		out = append(out, map[string]any{"id": n.ID, "owner": n.Owner, "regression_id": n.RegressionID, "job_id": n.JobID, "cause": n.Cause, "at": n.At})
	}
	writeJSON(w, 200, map[string]any{"notifications": out})
}

func derefInt(p *int, d int) int {
	if p == nil {
		return d
	}
	return *p
}
