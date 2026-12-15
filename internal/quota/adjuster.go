package quota

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"regression-farm/internal/store"
)

var ClusterQueueGVR = schema.GroupVersionResource{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "clusterqueues"}

const LicenseResource = "example.com/vcs-license"

type Source interface {
	RecentSnapshots(ctx context.Context, n int) ([]store.Snapshot, error)
	TeamShares(ctx context.Context) (map[string]int, error)
}

// Adjuster keeps each team ClusterQueue's license quota at its share of what desk users
// leave free. It is a hint: the simulator's own checkout stays the real test.
type Adjuster struct {
	Src      Source
	Dyn      dynamic.Interface
	Headroom int
	Samples  int // snapshots in the median
	// Hold, if set and true, sets every license quota to 0: while the license server is sick,
	// Kueue then admits none of the Jobs already queued, which pausing dispatch cannot stop.
	Hold func() bool

	mu      sync.Mutex
	desk    int
	applied map[string]int
}

func (a *Adjuster) Desk() int { a.mu.Lock(); defer a.mu.Unlock(); return a.desk }

// Applied returns the license quota last written per team.
func (a *Adjuster) Applied() map[string]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]int{}
	for k, v := range a.applied {
		out[k] = v
	}
	return out
}

func (a *Adjuster) Tick(ctx context.Context) error {
	if a.Hold != nil && a.Hold() {
		shares, err := a.Src.TeamShares(ctx)
		if err != nil {
			return err
		}
		zero := map[string]int{}
		for t := range shares {
			zero[t] = 0
		}
		return a.apply(ctx, zero, a.Desk())
	}
	snaps, err := a.Src.RecentSnapshots(ctx, a.Samples)
	if err != nil || len(snaps) == 0 {
		return err
	}
	desks := make([]int, len(snaps))
	for i, s := range snaps {
		desks[i] = s.Desk
	}
	desk := DeskEstimate(desks)
	shares, err := a.Src.TeamShares(ctx)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.desk = desk
	a.mu.Unlock()
	return a.apply(ctx, Quotas(snaps[0].Total, a.Headroom, desk, shares), desk)
}

func (a *Adjuster) apply(ctx context.Context, want map[string]int, desk int) error {
	a.mu.Lock()
	if a.applied == nil {
		a.applied = map[string]int{}
	}
	a.mu.Unlock()
	for team, q := range want {
		changed, err := a.set(ctx, "cq-"+team, q)
		if err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("set %s license quota: %w", team, err)
		}
		if changed {
			log.Printf("quota: cq-%s license nominalQuota=%d (desk estimate %d)", team, q, desk)
		}
		a.mu.Lock()
		a.applied[team] = q
		a.mu.Unlock()
	}
	return nil
}

// set makes the license resource's nominalQuota in a ClusterQueue equal q, compared
// against the live object (level-triggered: a reset by anyone else is undone), leaving the
// rest of the spec untouched. A conflicting update is returned and retried next tick.
func (a *Adjuster) set(ctx context.Context, name string, q int) (bool, error) {
	cqs := a.Dyn.Resource(ClusterQueueGVR)
	o, err := cqs.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	want := strconv.Itoa(q)
	differs := false
	groups, _, _ := unstructured.NestedSlice(o.Object, "spec", "resourceGroups")
	found := false
	for _, g := range groups {
		for _, f := range g.(map[string]any)["flavors"].([]any) {
			for _, r := range f.(map[string]any)["resources"].([]any) {
				if rm := r.(map[string]any); rm["name"] == LicenseResource {
					if fmt.Sprint(rm["nominalQuota"]) != want {
						rm["nominalQuota"] = want
						differs = true
					}
					found = true
				}
			}
		}
	}
	if !found {
		return false, fmt.Errorf("%s has no %s resource", name, LicenseResource)
	}
	if !differs {
		return false, nil
	}
	if err := unstructured.SetNestedSlice(o.Object, groups, "spec", "resourceGroups"); err != nil {
		return false, err
	}
	_, err = cqs.Update(ctx, o, metav1.UpdateOptions{})
	return err == nil, err
}

func (a *Adjuster) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := a.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("quota: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
