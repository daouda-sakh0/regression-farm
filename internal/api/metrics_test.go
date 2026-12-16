package api

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"regression-farm/internal/metrics"
	"regression-farm/internal/retry"
)

func TestIngestRecordsJobMetrics(t *testing.T) {
	s, st := testServer(t)
	m := metrics.New()
	s.M = m
	s.SetPolicy(retry.Policy{MaxAttempts: 2, Base: time.Millisecond})
	h := s.Handler()
	submit(t, h, 2)
	jobs, _ := st.ClaimDispatch(context.Background(), "", 2)
	for _, j := range jobs {
		do(h, "POST", "/v1/events", map[string]any{"job_id": j.ID, "attempt": 1, "type": "started"}, nil)
		do(h, "POST", "/v1/events", map[string]any{"job_id": j.ID, "attempt": 1, "type": "started"}, nil) // duplicate
	}
	if n := testutil.CollectAndCount(m.QueueWait); n != 1 { // one {tier,team} series
		t.Fatalf("queue wait series %d", n)
	}
	if c := histCount(t, m, "farm_queue_wait_seconds"); c != 2 {
		t.Fatalf("queue wait observations %d want 2 (duplicates ignored)", c)
	}
	finish(h, jobs[0].ID, 1, 0, "TEST PASSED", nil)
	finish(h, jobs[1].ID, 1, 3, "LICENSE ERROR", nil) // retry
	j := claimOne(t, st)
	finish(h, j.ID, 2, 3, "LICENSE ERROR", nil) // exhausted
	if v := testutil.ToFloat64(m.Jobs.WithLabelValues("passed", "pass")); v != 1 {
		t.Fatalf("jobs passed %v", v)
	}
	if v := testutil.ToFloat64(m.Jobs.WithLabelValues("retry", "infra:license")); v != 1 {
		t.Fatalf("jobs retry %v", v)
	}
	if v := testutil.ToFloat64(m.Retries.WithLabelValues("infra:license")); v != 1 {
		t.Fatalf("retries %v", v)
	}
	if v := testutil.ToFloat64(m.InfraExhausted.WithLabelValues("infra:license")); v != 1 {
		t.Fatalf("exhausted %v", v)
	}
	if c := histCount(t, m, "farm_job_runtime_seconds"); c != 2 { // the two attempts that had a started event
		t.Fatalf("runtime observations %d", c)
	}
	if c := histCount(t, m, "farm_regression_turnaround_seconds"); c != 1 {
		t.Fatalf("turnaround observations %d", c)
	}
}

func histCount(t *testing.T, m *metrics.M, name string) uint64 {
	t.Helper()
	mfs, err := m.Reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var n uint64
	for _, mf := range mfs {
		if mf.GetName() == name {
			for _, x := range mf.GetMetric() {
				n += x.GetHistogram().GetSampleCount()
			}
		}
	}
	return n
}
