package store

import (
	"context"
	"reflect"
	"testing"
)

func TestSnapshotsActiveLeasesAndShares(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	newReg(t, s, "team-a", "development", 2, "")
	j, _ := s.ClaimDispatch(ctx, "", 2)
	s.AcquireLease(ctx, j[0].ID, 1, "tokA")
	s.AcquireLease(ctx, j[1].ID, 1, "tokB")
	s.ReleaseLease(ctx, j[1].ID, 1)
	if n, err := s.ActiveLeases(ctx); err != nil || n != 1 {
		t.Fatalf("active leases %d err=%v", n, err)
	}
	for _, sn := range []Snapshot{{Total: 20, InUse: 5, Ours: 1, Desk: 4}, {Total: 20, InUse: 9, Ours: 1, Desk: 8}, {Total: 20, InUse: 3, Ours: 1, Desk: 2}} {
		if err := s.AddSnapshot(ctx, sn); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.RecentSnapshots(ctx, 2)
	if err != nil || len(got) != 2 || got[0].Desk != 2 || got[1].Desk != 8 || got[0].Total != 20 {
		t.Fatalf("recent (newest first) %+v err=%v", got, err)
	}
	sh, err := s.TeamShares(ctx)
	if err != nil || !reflect.DeepEqual(sh, map[string]int{"team-a": 7, "team-b": 7, "team-c": 6}) {
		t.Fatalf("shares %v err=%v", sh, err)
	}
}
