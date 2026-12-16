// Package metrics defines farmd's Prometheus metrics (spec section 9). Labels stay
// low-cardinality: tier, team, result, cause, loop.
package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

type M struct {
	Reg *prometheus.Registry

	QueueWait       *prometheus.HistogramVec // {tier, team}: Kubernetes Job created -> runner started
	DispatchLatency prometheus.Histogram     // Kueue admission (Job unsuspended) -> runner started
	JobRuntime      *prometheus.HistogramVec // {result}: runner started -> finished
	Turnaround      *prometheus.HistogramVec // {tier, type}: submission -> last job terminal
	Jobs            *prometheus.CounterVec   // {result, cause}: per finished attempt
	Retries         *prometheus.CounterVec   // {cause}
	InfraExhausted  *prometheus.CounterVec   // {cause}

	LeasesActive     prometheus.Gauge
	LicenseTotal     prometheus.Gauge
	LicenseInUse     prometheus.Gauge
	DeskEstimate     prometheus.Gauge
	Quota            *prometheus.GaugeVec // {team}
	OldestPending    *prometheus.GaugeVec // {tier}
	Pending          *prometheus.GaugeVec // {tier}
	Running          prometheus.Gauge
	BacklogAge       prometheus.Gauge
	LoopLastRun      *prometheus.GaugeVec // {loop}
	LicenseHealthy   prometheus.Gauge
	LicenseErrorRate prometheus.Gauge
	RegressionsOpen  prometheus.Gauge
}

var waitBuckets = []float64{0.5, 1, 2, 3, 5, 10, 20, 30, 60, 120, 300, 600, 1200, 1800, 3600}

func New() *M {
	m := &M{
		Reg: prometheus.NewRegistry(),
		QueueWait: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "farm_queue_wait_seconds",
			Help: "Kubernetes Job created to runner started.", Buckets: waitBuckets}, []string{"tier", "team"}),
		DispatchLatency: prometheus.NewHistogram(prometheus.HistogramOpts{Name: "farm_dispatch_latency_seconds",
			Help: "Kueue admission (Job unsuspended) to runner started: the pod-startup cost a 3 s job pays.", Buckets: []float64{0.25, 0.5, 1, 1.5, 2, 3, 5, 10, 20, 30, 60}}),
		JobRuntime: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "farm_job_runtime_seconds",
			Help: "Runner started to finished, per attempt.", Buckets: []float64{0.5, 1, 2, 3, 5, 8, 13, 21, 34, 60, 120}}, []string{"result"}),
		Turnaround: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "farm_regression_turnaround_seconds",
			Help: "Regression submission to last job terminal.", Buckets: []float64{10, 30, 60, 90, 120, 180, 240, 300, 450, 600, 900, 1800, 3600}}, []string{"tier", "type"}),
		Jobs:           prometheus.NewCounterVec(prometheus.CounterOpts{Name: "farm_jobs_total", Help: "Finished attempts by outcome and classified cause."}, []string{"result", "cause"}),
		Retries:        prometheus.NewCounterVec(prometheus.CounterOpts{Name: "farm_retries_total", Help: "Attempts scheduled for retry, by cause."}, []string{"cause"}),
		InfraExhausted: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "farm_infra_exhausted_total", Help: "Jobs given up on for infra reasons, by cause."}, []string{"cause"}),

		LeasesActive:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "farm_license_leases_active", Help: "Licenses the farm holds (active leases)."}),
		LicenseTotal:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "farm_license_pool_total", Help: "License pool size per the latest snapshot."}),
		LicenseInUse:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "farm_license_in_use", Help: "Licenses checked out (farm + desk) per the latest snapshot."}),
		DeskEstimate:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "farm_license_desk_estimate", Help: "Licenses held outside the farm (median of recent snapshots)."}),
		Quota:            prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "farm_license_quota", Help: "License nominalQuota applied per team ClusterQueue."}, []string{"team"}),
		OldestPending:    prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "farm_oldest_pending_age_seconds", Help: "Age of the oldest pending job's regression, by tier."}, []string{"tier"}),
		Pending:          prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "farm_jobs_pending", Help: "Jobs pending or dispatched (not yet running), by tier."}, []string{"tier"}),
		Running:          prometheus.NewGauge(prometheus.GaugeOpts{Name: "farm_jobs_running", Help: "Jobs whose runner has started."}),
		BacklogAge:       prometheus.NewGauge(prometheus.GaugeOpts{Name: "farm_event_backlog_age_seconds", Help: "Age of the oldest event not yet aggregated."}),
		LoopLastRun:      prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "farm_loop_last_run_timestamp", Help: "Unix time each background loop last completed a tick."}, []string{"loop"}),
		LicenseHealthy:   prometheus.NewGauge(prometheus.GaugeOpts{Name: "farm_license_server_healthy", Help: "1 while dispatch is open, 0 while paused for license-server health."}),
		LicenseErrorRate: prometheus.NewGauge(prometheus.GaugeOpts{Name: "farm_license_probe_error_ratio", Help: "Error ratio over the license-health probe window."}),
		RegressionsOpen:  prometheus.NewGauge(prometheus.GaugeOpts{Name: "farm_regressions_open", Help: "Regressions not yet finished."}),
	}
	m.Reg.MustRegister(m.QueueWait, m.DispatchLatency, m.JobRuntime, m.Turnaround, m.Jobs, m.Retries, m.InfraExhausted,
		m.LeasesActive, m.LicenseTotal, m.LicenseInUse, m.DeskEstimate, m.Quota, m.OldestPending, m.Pending, m.Running,
		m.BacklogAge, m.LoopLastRun, m.LicenseHealthy, m.LicenseErrorRate, m.RegressionsOpen,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

// Ran records that a loop completed a tick.
func (m *M) Ran(loop string) {
	if m != nil {
		m.LoopLastRun.WithLabelValues(loop).Set(float64(time.Now().Unix()))
	}
}
