package dispatch

import (
	"context"
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"regression-farm/internal/store"
	"regression-farm/internal/store/storetest"
)

func cfg() Config {
	return Config{Namespace: "farm-jobs", Window: 5, Teams: []string{"team-a", "team-b"},
		RunnerImage: "farm/runner:dev", FarmdURL: "http://farmd:8080", LicenseURL: "http://licensed:8080"}
}

func TestBuildJobShape(t *testing.T) {
	j := BuildJob(cfg(), store.Job{ID: "11111111-2222-3333-4444-555555555555", RegressionID: "r1", Team: "team-a", Tier: "tapeout", TestName: "test_0001", Seed: 7, Attempt: 2})
	if j.Name != "j-11111111-a2" {
		t.Fatalf("name %s", j.Name)
	}
	if j.Spec.Suspend == nil || !*j.Spec.Suspend || *j.Spec.BackoffLimit != 0 || *j.Spec.TTLSecondsAfterFinished != 300 {
		t.Fatalf("spec %+v", j.Spec)
	}
	want := map[string]string{"farm/job": "11111111-2222-3333-4444-555555555555", "farm/attempt": "2", "farm/team": "team-a",
		"farm/tier": "tapeout", "farm/regression": "r1", "kueue.x-k8s.io/queue-name": "team-a", "kueue.x-k8s.io/priority-class": "tapeout"}
	for k, v := range want {
		if j.Labels[k] != v {
			t.Errorf("label %s=%q want %q", k, j.Labels[k], v)
		}
	}
	c := j.Spec.Template.Spec.Containers[0]
	lic := corev1.ResourceName("example.com/vcs-license")
	if q := c.Resources.Requests[lic]; q.Value() != 1 {
		t.Fatal("license request must be 1")
	}
	if q := c.Resources.Limits[lic]; q.Value() != 1 {
		t.Fatal("license limit must equal request")
	}
	if c.Resources.Requests.Cpu().MilliValue() != 250 || c.Resources.Limits.Memory().Value() != 256<<20 {
		t.Fatalf("resources %+v", c.Resources)
	}
	if j.Spec.Template.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Fatal("restart policy")
	}
	got := fmt.Sprint(c.Args)
	if got != "[-- /fakesim --test test_0001 --seed 7 --license-server http://licensed:8080]" {
		t.Fatalf("args %s", got)
	}
}

func seed(t *testing.T, s *store.Store, team, tier string, n int) {
	t.Helper()
	var ts []store.TestSpec
	for i := 0; i < n; i++ {
		ts = append(ts, store.TestSpec{Name: fmt.Sprintf("%s_%s_%d", team, tier, i), Seed: int64(i)})
	}
	if _, _, err := s.CreateRegression(context.Background(), store.NewRegression{Owner: "o", Team: team, Tier: tier, Type: "adhoc", Tests: ts}); err != nil {
		t.Fatal(err)
	}
}

func TestTickRespectsWindowPerTeam(t *testing.T) {
	s := storetest.New(t)
	k := fake.NewSimpleClientset()
	seed(t, s, "team-a", "development", 20)
	seed(t, s, "team-b", "development", 3)
	d := &Dispatcher{St: s, K: k, Cfg: cfg()}
	if err := d.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	jobs, _ := k.BatchV1().Jobs("farm-jobs").List(context.Background(), metav1.ListOptions{LabelSelector: "farm/team=team-a"})
	if len(jobs.Items) != 5 {
		t.Fatalf("team-a got %d jobs, want window 5", len(jobs.Items))
	}
	b, _ := k.BatchV1().Jobs("farm-jobs").List(context.Background(), metav1.ListOptions{LabelSelector: "farm/team=team-b"})
	if len(b.Items) != 3 {
		t.Fatalf("team-b starved by team-a backlog: %d", len(b.Items))
	}
	d.Tick(context.Background()) // window still full: nothing new
	jobs, _ = k.BatchV1().Jobs("farm-jobs").List(context.Background(), metav1.ListOptions{LabelSelector: "farm/team=team-a"})
	if len(jobs.Items) != 5 {
		t.Fatalf("window exceeded: %d", len(jobs.Items))
	}
}

func TestTickCreatesHigherTierFirst(t *testing.T) {
	s := storetest.New(t)
	k := fake.NewSimpleClientset()
	seed(t, s, "team-a", "nightly", 10)
	seed(t, s, "team-a", "tapeout", 3)
	d := &Dispatcher{St: s, K: k, Cfg: cfg()}
	d.Tick(context.Background())
	tape, _ := k.BatchV1().Jobs("farm-jobs").List(context.Background(), metav1.ListOptions{LabelSelector: "farm/tier=tapeout"})
	if len(tape.Items) != 3 {
		t.Fatalf("tapeout jobs created: %d", len(tape.Items))
	}
}

func TestCreateFailureReturnsJobToPending(t *testing.T) {
	s := storetest.New(t)
	k := fake.NewSimpleClientset()
	k.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("etcd down")
	})
	seed(t, s, "team-a", "development", 2)
	d := &Dispatcher{St: s, K: k, Cfg: cfg()}
	if err := d.Tick(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	n, _ := s.InFlight(context.Background(), "team-a")
	if n != 0 {
		t.Fatalf("failed creates still count in flight: %d", n)
	}
	again, _ := s.ClaimDispatch(context.Background(), "", 10)
	if len(again) != 2 {
		t.Fatalf("jobs not back to pending: %d", len(again))
	}
}

var _ = batchv1.Job{}

func TestUngatedJobUsesUnlimitedQueueAndRequestsNoLicense(t *testing.T) {
	c := cfg()
	c.Ungated = true
	j := BuildJob(c, store.Job{ID: "11111111-2222-3333-4444-555555555555", RegressionID: "r1", Team: "team-a", Tier: "development", TestName: "t", Attempt: 1})
	if j.Labels["kueue.x-k8s.io/queue-name"] != "ungated" {
		t.Fatalf("queue %s", j.Labels["kueue.x-k8s.io/queue-name"])
	}
	res := j.Spec.Template.Spec.Containers[0].Resources
	if _, ok := res.Requests[LicenseResource]; ok {
		t.Fatal("ungated pod must not request the license resource")
	}
	if res.Requests.Cpu().MilliValue() != 50 {
		t.Fatalf("ungated demo models plentiful cores; cpu request %v", res.Requests.Cpu())
	}
	if j.Labels["farm/team"] != "team-a" {
		t.Fatal("team label must survive for accounting")
	}
}

func TestTickCreatesNothingWhileGateClosed(t *testing.T) {
	s := storetest.New(t)
	k := fake.NewSimpleClientset()
	seed(t, s, "team-a", "development", 3)
	open := false
	d := &Dispatcher{St: s, K: k, Cfg: cfg(), Gate: func() bool { return open }}
	d.Tick(context.Background())
	jobs, _ := k.BatchV1().Jobs("farm-jobs").List(context.Background(), metav1.ListOptions{})
	if len(jobs.Items) != 0 {
		t.Fatalf("created %d jobs while paused", len(jobs.Items))
	}
	if n, _ := s.InFlight(context.Background(), "team-a"); n != 0 {
		t.Fatalf("claimed %d jobs while paused", n)
	}
	open = true
	d.Tick(context.Background())
	jobs, _ = k.BatchV1().Jobs("farm-jobs").List(context.Background(), metav1.ListOptions{})
	if len(jobs.Items) != 3 {
		t.Fatalf("after resume: %d jobs, want 3", len(jobs.Items))
	}
}
