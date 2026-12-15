package quota_test

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"

	"regression-farm/internal/quota"
	"regression-farm/internal/store"
)

type src struct {
	snaps []store.Snapshot
}

func (s *src) RecentSnapshots(ctx context.Context, n int) ([]store.Snapshot, error) {
	if len(s.snaps) > n {
		return s.snaps[:n], nil
	}
	return s.snaps, nil
}
func (s *src) TeamShares(ctx context.Context) (map[string]int, error) {
	return map[string]int{"team-a": 7, "team-b": 7, "team-c": 6}, nil
}

func cq(name string, lic int64) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kueue.x-k8s.io/v1beta2", "kind": "ClusterQueue", "metadata": map[string]any{"name": name},
		"spec": map[string]any{"resourceGroups": []any{map[string]any{
			"coveredResources": []any{"cpu", "example.com/vcs-license"},
			"flavors": []any{map[string]any{"name": "default", "resources": []any{
				map[string]any{"name": "cpu", "nominalQuota": "6"},
				map[string]any{"name": "example.com/vcs-license", "nominalQuota": lic},
			}}},
		}}},
	}}
}

func quotas(t *testing.T, a *quota.Adjuster, name string) (cpu, lic any) {
	t.Helper()
	o, err := a.Dyn.Resource(quota.ClusterQueueGVR).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rs := o.Object["spec"].(map[string]any)["resourceGroups"].([]any)[0].(map[string]any)["flavors"].([]any)[0].(map[string]any)["resources"].([]any)
	return rs[0].(map[string]any)["nominalQuota"], rs[1].(map[string]any)["nominalQuota"]
}

func TestAdjusterPatchesLicenseQuotaFromMedianDeskEstimate(t *testing.T) {
	sch := runtime.NewScheme()
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(sch,
		map[schema.GroupVersionResource]string{quota.ClusterQueueGVR: "ClusterQueueList"},
		cq("cq-team-a", 7), cq("cq-team-b", 7), cq("cq-team-c", 6))
	s := &src{snaps: []store.Snapshot{{Total: 20, Desk: 8}, {Total: 20, Desk: 9}, {Total: 20, Desk: 1}}} // median 8
	a := &quota.Adjuster{Src: s, Dyn: dyn, Headroom: 1, Samples: 3}
	if err := a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"cq-team-a": "4", "cq-team-b": "4", "cq-team-c": "3"} {
		cpu, lic := quotas(t, a, name)
		if lic != want || cpu != "6" {
			t.Errorf("%s: license %v want %s, cpu %v want 6", name, lic, want, cpu)
		}
	}
	if a.Desk() != 8 {
		t.Fatalf("desk estimate %d", a.Desk())
	}
	n := len(dyn.Actions())
	a.Tick(context.Background()) // same estimate: no writes
	for _, act := range dyn.Actions()[n:] {
		if act.GetVerb() == "update" || act.GetVerb() == "patch" {
			t.Fatalf("unchanged quota rewritten: %v", act)
		}
	}
	s.snaps = []store.Snapshot{{Total: 20, Desk: 0}, {Total: 20, Desk: 0}, {Total: 20, Desk: 0}}
	a.Tick(context.Background())
	if _, lic := quotas(t, a, "cq-team-a"); lic != "7" {
		t.Fatalf("desks gone: team-a license %v want 7", lic)
	}
}

func TestAdjusterWithoutSnapshotsDoesNothing(t *testing.T) {
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{quota.ClusterQueueGVR: "ClusterQueueList"}, cq("cq-team-a", 7))
	a := &quota.Adjuster{Src: &src{}, Dyn: dyn, Headroom: 1, Samples: 3}
	if err := a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, lic := quotas(t, a, "cq-team-a"); lic != int64(7) {
		t.Fatalf("changed without data: %v", lic)
	}
}

func TestAdjusterRestoresQuotaResetByAnotherWriter(t *testing.T) {
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{quota.ClusterQueueGVR: "ClusterQueueList"}, cq("cq-team-a", 7))
	s := &src{snaps: []store.Snapshot{{Total: 20, Desk: 8}}}
	a := &quota.Adjuster{Src: s, Dyn: dyn, Headroom: 1, Samples: 3}
	a.Tick(context.Background())
	// someone re-applies the static config
	dyn.Resource(quota.ClusterQueueGVR).Update(context.Background(), cq("cq-team-a", 7), metav1.UpdateOptions{})
	a.Tick(context.Background())
	if _, lic := quotas(t, a, "cq-team-a"); lic != "4" {
		t.Fatalf("level-triggered adjuster must restore 4, got %v", lic)
	}
}

// While the license server is sick, quotas go to 0 so Kueue admits none of the Jobs already
// queued (pausing dispatch alone would not stop them), and come back on recovery.
func TestAdjusterHoldsAdmissionWhileLicenseServerSick(t *testing.T) {
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{quota.ClusterQueueGVR: "ClusterQueueList"}, cq("cq-team-a", 7))
	sick := true
	a := &quota.Adjuster{Src: &src{snaps: []store.Snapshot{{Total: 20, Desk: 0}}}, Dyn: dyn, Headroom: 1, Samples: 3, Hold: func() bool { return sick }}
	a.Tick(context.Background())
	if _, lic := quotas(t, a, "cq-team-a"); lic != "0" {
		t.Fatalf("held: license %v want 0", lic)
	}
	sick = false
	a.Tick(context.Background())
	if _, lic := quotas(t, a, "cq-team-a"); lic != "7" {
		t.Fatalf("released: license %v want 7", lic)
	}
}

func TestAdjusterHoldsEvenWithoutSnapshots(t *testing.T) {
	// a dead license server means the poller writes no snapshots: the hold must not need one
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{quota.ClusterQueueGVR: "ClusterQueueList"}, cq("cq-team-a", 7))
	a := &quota.Adjuster{Src: &src{}, Dyn: dyn, Headroom: 1, Samples: 3, Hold: func() bool { return true }}
	a.Tick(context.Background())
	if _, lic := quotas(t, a, "cq-team-a"); lic != "0" {
		t.Fatalf("held without snapshots: license %v want 0", lic)
	}
}
