package reconcile

import (
	"context"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"regression-farm/internal/api"
	"regression-farm/internal/dispatch"
	"regression-farm/internal/metrics"
	"regression-farm/internal/retry"
	"regression-farm/internal/store"
	"regression-farm/internal/store/storetest"
)

const ns = "farm-jobs"

func setup(t *testing.T) (*Reconciler, *store.Store, *fake.Clientset, store.Job) {
	t.Helper()
	s := storetest.New(t)
	k := fake.NewSimpleClientset()
	if _, _, err := s.CreateRegression(context.Background(), store.NewRegression{Owner: "o", Team: "team-a", Tier: "development", Type: "adhoc", Tests: []store.TestSpec{{Name: "t", Seed: 1}}}); err != nil {
		t.Fatal(err)
	}
	jobs, _ := s.ClaimDispatch(context.Background(), "", 1)
	j := jobs[0]
	cfg := dispatch.Config{Namespace: ns}
	if _, err := k.BatchV1().Jobs(ns).Create(context.Background(), dispatch.BuildJob(cfg, j), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	r := &Reconciler{St: s, K: k, Ing: api.NewServer(s, retry.Policy{MaxAttempts: 3, Base: time.Hour}), Namespace: ns, Grace: 0, OrphanAfter: time.Hour}
	return r, s, k, j
}

func finishK8s(t *testing.T, k *fake.Clientset, j store.Job, cond batchv1.JobConditionType) {
	t.Helper()
	name := dispatch.JobName(j.ID, j.Attempt)
	kj, _ := k.BatchV1().Jobs(ns).Get(context.Background(), name, metav1.GetOptions{})
	kj.Status.Conditions = []batchv1.JobCondition{{Type: cond, Status: corev1.ConditionTrue}}
	k.BatchV1().Jobs(ns).UpdateStatus(context.Background(), kj, metav1.UpdateOptions{})
}

func addPod(t *testing.T, k *fake.Clientset, j store.Job, exit int32, reason string) {
	t.Helper()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod-1", Namespace: ns, Labels: map[string]string{"job-name": dispatch.JobName(j.ID, j.Attempt)}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exit, Reason: reason}}}}}}
	k.CoreV1().Pods(ns).Create(context.Background(), p, metav1.CreateOptions{})
}

func TestOOMKilledPodWithoutRunnerReportBecomesInfraFailure(t *testing.T) {
	r, s, k, j := setup(t)
	addPod(t, k, j, 137, "OOMKilled")
	finishK8s(t, k, j, batchv1.JobFailed)
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	attempt, status, _ := s.JobAttempt(context.Background(), j.ID)
	if status != "pending" || attempt != 2 {
		t.Fatalf("status=%s attempt=%d (an OOM must be retried, never a design failure)", status, attempt)
	}
	if v, _ := s.Violations(context.Background()); len(v) != 0 {
		t.Fatal(v)
	}
}

func TestActiveJobUntouched(t *testing.T) {
	r, s, k, j := setup(t)
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, status, _ := s.JobAttempt(context.Background(), j.ID)
	list, _ := k.BatchV1().Jobs(ns).List(context.Background(), metav1.ListOptions{})
	if status != "dispatched" || len(list.Items) != 1 {
		t.Fatalf("status=%s jobs=%d", status, len(list.Items))
	}
}

func TestRecordedFinishedJobsAreDeleted(t *testing.T) {
	r, s, k, j := setup(t)
	s.Transition(context.Background(), j.ID, "dispatched", "passed", "")
	finishK8s(t, k, j, batchv1.JobComplete)
	r.Tick(context.Background())
	list, _ := k.BatchV1().Jobs(ns).List(context.Background(), metav1.ListOptions{})
	if len(list.Items) != 0 {
		t.Fatalf("k8s job not deleted: %d", len(list.Items))
	}
}

func TestGraceDelaysSynthesis(t *testing.T) {
	r, s, k, j := setup(t)
	r.Grace = time.Hour
	kj, _ := k.BatchV1().Jobs(ns).Get(context.Background(), dispatch.JobName(j.ID, j.Attempt), metav1.GetOptions{})
	now := metav1.Now()
	kj.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, LastTransitionTime: now}}
	k.BatchV1().Jobs(ns).UpdateStatus(context.Background(), kj, metav1.UpdateOptions{})
	r.Tick(context.Background())
	_, status, _ := s.JobAttempt(context.Background(), j.ID)
	if status != "dispatched" {
		t.Fatalf("synthesised inside grace: %s", status)
	}
}

func TestOrphanedDispatchedJobReturnsToPending(t *testing.T) {
	r, s, k, j := setup(t)
	k.BatchV1().Jobs(ns).Delete(context.Background(), dispatch.JobName(j.ID, j.Attempt), metav1.DeleteOptions{})
	r.OrphanAfter = 0
	time.Sleep(5 * time.Millisecond)
	r.Tick(context.Background())
	_, status, _ := s.JobAttempt(context.Background(), j.ID)
	if status != "pending" {
		t.Fatalf("orphan status=%s", status)
	}
}

func TestDispatchLatencyObservedOncePerAttempt(t *testing.T) {
	r, s, k, j := setup(t)
	m := metrics.New()
	r.M = m
	name := dispatch.JobName(j.ID, j.Attempt)
	kj, _ := k.BatchV1().Jobs(ns).Get(context.Background(), name, metav1.GetOptions{})
	admitted := metav1.NewTime(time.Now().Add(-2 * time.Second))
	kj.Status.StartTime = &admitted
	k.BatchV1().Jobs(ns).UpdateStatus(context.Background(), kj, metav1.UpdateOptions{})
	r.Tick(context.Background()) // not started yet: nothing to observe
	if n := sampleCount(t, m); n != 0 {
		t.Fatalf("observed %d before the runner started", n)
	}
	s.RecordEvent(context.Background(), store.Event{JobID: j.ID, Attempt: j.Attempt, Type: "started"})
	r.Tick(context.Background())
	r.Tick(context.Background())
	if n := sampleCount(t, m); n != 1 {
		t.Fatalf("observed %d, want exactly 1", n)
	}
}

func sampleCount(t *testing.T, m *metrics.M) uint64 {
	t.Helper()
	mfs, _ := m.Reg.Gather()
	for _, mf := range mfs {
		if mf.GetName() == "farm_dispatch_latency_seconds" {
			return mf.GetMetric()[0].GetHistogram().GetSampleCount()
		}
	}
	return 0
}
