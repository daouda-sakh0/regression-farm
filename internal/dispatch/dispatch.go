// Package dispatch turns pending jobs into suspended Kubernetes Jobs that Kueue admits.
package dispatch

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"regression-farm/internal/store"
)

type Config struct {
	Namespace         string
	Window            int // max unfinished Kubernetes Jobs per team (ClusterQueue)
	Teams             []string
	RunnerImage       string
	FarmdURL          string
	LicenseURL        string
	Ungated           bool            // GATING=off: bypass the license quota (the "before" demo)
	ExtraEnv          []corev1.EnvVar // passed to every pod (SIM_* settings for fakesim fault injection)
	JobTimeoutSeconds int             // runner JOB_TIMEOUT; 0 keeps the runner default
}

type Dispatcher struct {
	St  *store.Store
	K   kubernetes.Interface
	Cfg Config
	// Gate, if set, must return true for a tick to dispatch anything. farmd closes it while
	// the license server is sick, so no new pods start only to fail their checkout; jobs
	// (including retries) simply wait in pending.
	Gate func() bool
}

const LicenseResource = corev1.ResourceName("example.com/vcs-license")

func JobName(id string, attempt int) string { return fmt.Sprintf("j-%s-a%d", id[:8], attempt) }

// BuildJob renders the Kubernetes Job for one attempt. It is created suspended; Kueue un-suspends on admission.
func BuildJob(cfg Config, j store.Job) *batchv1.Job {
	labels := map[string]string{
		"farm/job": j.ID, "farm/attempt": strconv.Itoa(j.Attempt), "farm/team": j.Team,
		"farm/tier": j.Tier, "farm/regression": j.RegressionID,
		"kueue.x-k8s.io/queue-name": j.Team, "kueue.x-k8s.io/priority-class": j.Tier,
	}
	if cfg.Ungated {
		labels["kueue.x-k8s.io/queue-name"] = "ungated"
	}
	suspend, backoff, ttl := true, int32(0), int32(300)
	env := []corev1.EnvVar{
		{Name: "FARMD_URL", Value: cfg.FarmdURL}, {Name: "LICENSE_SERVER", Value: cfg.LicenseURL},
		{Name: "JOB_ID", Value: j.ID}, {Name: "ATTEMPT", Value: strconv.Itoa(j.Attempt)},
		{Name: "POD_NAME", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}},
	}
	env = append(env, cfg.ExtraEnv...)
	if cfg.JobTimeoutSeconds > 0 {
		env = append(env, corev1.EnvVar{Name: "JOB_TIMEOUT", Value: strconv.Itoa(cfg.JobTimeoutSeconds)})
	}
	res := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m"), corev1.ResourceMemory: resource.MustParse("128Mi"), LicenseResource: resource.MustParse("1")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi"), LicenseResource: resource.MustParse("1")},
	}
	if cfg.Ungated {
		delete(res.Requests, LicenseResource)
		delete(res.Limits, LicenseResource)
		// The "before" demo models plentiful cores: light requests so CPU never limits concurrency.
		res.Requests[corev1.ResourceCPU] = resource.MustParse("50m")
		res.Requests[corev1.ResourceMemory] = resource.MustParse("32Mi")
	}
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: JobName(j.ID, j.Attempt), Namespace: cfg.Namespace, Labels: labels},
		Spec: batchv1.JobSpec{
			Suspend: &suspend, BackoffLimit: &backoff, TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Containers: []corev1.Container{{
						Name: "runner", Image: cfg.RunnerImage, ImagePullPolicy: corev1.PullIfNotPresent, Env: env, Resources: res,
						Args: []string{"--", "/fakesim", "--test", j.TestName, "--seed", strconv.FormatInt(j.Seed, 10), "--license-server", cfg.LicenseURL},
					}},
				},
			},
		},
	}
}

// Tick claims pending jobs for each team up to its window and creates their Kubernetes Jobs.
func (d *Dispatcher) Tick(ctx context.Context) error {
	if d.Gate != nil && !d.Gate() {
		return nil
	}
	var firstErr error
	for _, team := range d.Cfg.Teams {
		inflight, err := d.St.InFlight(ctx, team)
		if err != nil {
			return err
		}
		room := d.Cfg.Window - inflight
		if room <= 0 {
			continue
		}
		jobs, err := d.St.ClaimDispatch(ctx, team, room)
		if err != nil {
			return err
		}
		for _, j := range jobs {
			if _, err := d.K.BatchV1().Jobs(d.Cfg.Namespace).Create(ctx, BuildJob(d.Cfg, j), metav1.CreateOptions{}); err != nil {
				log.Printf("dispatch: create %s: %v", j.ID, err)
				if _, terr := d.St.Transition(ctx, j.ID, "dispatched", "pending", ""); terr != nil {
					log.Printf("dispatch: revert %s: %v", j.ID, terr)
				}
				if firstErr == nil {
					firstErr = err
				}
			}
		}
	}
	return firstErr
}

// Run ticks every interval until ctx is cancelled.
func (d *Dispatcher) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := d.Tick(ctx); err != nil {
			log.Printf("dispatch tick: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
