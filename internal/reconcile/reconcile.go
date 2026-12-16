// Package reconcile closes the gap when a pod dies without its runner reporting
// (OOMKilled, evicted, node lost, ...), deletes recorded Kubernetes Jobs, and
// recovers jobs whose Kubernetes Job was never created.
package reconcile

import (
	"context"
	"log"
	"strconv"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"regression-farm/internal/api"
	"regression-farm/internal/dispatch"
	"regression-farm/internal/metrics"
	"regression-farm/internal/store"
)

type Ingester interface {
	Ingest(ctx context.Context, e api.EventReq) error
}

type Reconciler struct {
	St          *store.Store
	K           kubernetes.Interface
	Ing         Ingester
	Namespace   string
	Grace       time.Duration // wait this long after a Job finishes for the runner's own report
	OrphanAfter time.Duration // a 'dispatched' job with no Kubernetes Job after this long goes back to pending
	M           *metrics.M    // optional

	observed map[string]bool // Kubernetes Jobs whose dispatch latency is recorded
}

// observeLatency records Kueue admission (the Job's startTime, set when Kueue unsuspends
// it) to the runner's started event, once per Kubernetes Job.
func (r *Reconciler) observeLatency(ctx context.Context, kj *batchv1.Job, jobID string, attempt int) {
	if r.M == nil || r.observed[kj.Name] || kj.Status.StartTime == nil {
		return
	}
	at, ok, err := r.St.EventAt(ctx, jobID, attempt, "started")
	if err != nil || !ok {
		return
	}
	d := at.Sub(kj.Status.StartTime.Time).Seconds()
	if d < 0 {
		d = 0
	}
	r.M.DispatchLatency.Observe(d)
	r.observed[kj.Name] = true
}

func finishedAt(j *batchv1.Job) (time.Time, bool) {
	for _, c := range j.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
			return c.LastTransitionTime.Time, true
		}
	}
	return time.Time{}, false
}

func (r *Reconciler) Tick(ctx context.Context) error {
	list, err := r.K.BatchV1().Jobs(r.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "farm/job"})
	if err != nil {
		return err
	}
	exists := map[string]bool{}
	if r.observed == nil {
		r.observed = map[string]bool{}
	}
	defer func() {
		for name := range r.observed {
			if !exists[name] {
				delete(r.observed, name)
			}
		}
	}()
	for i := range list.Items {
		kj := &list.Items[i]
		exists[kj.Name] = true
		jobID, attempt := kj.Labels["farm/job"], atoi(kj.Labels["farm/attempt"])
		r.observeLatency(ctx, kj, jobID, attempt)
		curAttempt, status, err := r.St.JobAttempt(ctx, jobID)
		if err != nil {
			log.Printf("reconcile: job %s: %v", jobID, err)
			continue
		}
		terminal := status == "passed" || status == "failed_design" || status == "flaky" || status == "infra_exhausted"
		fin, done := finishedAt(kj)
		if !done {
			if terminal || curAttempt != attempt {
				r.delete(ctx, kj.Name)
			}
			continue
		}
		if curAttempt == attempt && !terminal {
			if time.Since(fin) < r.Grace {
				continue
			}
			ev := r.synthesise(ctx, kj, jobID, attempt)
			if err := r.Ing.Ingest(ctx, ev); err != nil {
				log.Printf("reconcile: ingest %s: %v", jobID, err)
				continue
			}
			log.Printf("reconcile: synthesised finished for %s attempt %d (exit %d, reason %q)", jobID, attempt, *ev.ExitCode, ev.Reason)
		}
		r.delete(ctx, kj.Name)
	}

	stuck, err := r.St.DispatchedOlderThan(ctx, r.OrphanAfter)
	if err != nil {
		return err
	}
	for _, j := range stuck {
		if !exists[dispatch.JobName(j.ID, j.Attempt)] {
			if won, _ := r.St.Transition(ctx, j.ID, "dispatched", "pending", ""); won {
				log.Printf("reconcile: job %s had no Kubernetes Job; back to pending", j.ID)
			}
		}
	}
	return nil
}

func (r *Reconciler) delete(ctx context.Context, name string) {
	bg := metav1.DeletePropagationBackground
	if err := r.K.BatchV1().Jobs(r.Namespace).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil {
		log.Printf("reconcile: delete %s: %v", name, err)
	}
}

// synthesise builds a finished event from pod facts when the runner never reported.
func (r *Reconciler) synthesise(ctx context.Context, kj *batchv1.Job, jobID string, attempt int) api.EventReq {
	exit, reason := -1, "NoPod"
	pods, err := r.K.CoreV1().Pods(r.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + kj.Name})
	if err == nil && len(pods.Items) > 0 {
		p := pods.Items[0]
		reason = p.Status.Reason // e.g. Evicted
		for _, cs := range p.Status.ContainerStatuses {
			if t := cs.State.Terminated; t != nil {
				exit = int(t.ExitCode)
				if reason == "" && t.Reason != "Completed" && t.Reason != "Error" {
					reason = t.Reason // e.g. OOMKilled
				}
			}
		}
		if reason == "NoPod" {
			reason = ""
		}
	}
	if reason == "NoPod" && exit == 0 {
		reason = ""
	}
	return api.EventReq{JobID: jobID, Attempt: attempt, Type: "finished", ExitCode: &exit, Reason: reason, Pod: "reconciler"}
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// Run reconciles every interval until ctx is cancelled.
func (r *Reconciler) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := r.Tick(ctx); err != nil {
			log.Printf("reconcile tick: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
