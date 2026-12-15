package license_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"regression-farm/internal/license"
	"regression-farm/internal/store"
	"regression-farm/internal/store/storetest"
)

func TestHealthPausesAboveErrorRateAndResumesWhenFailuresAgeOut(t *testing.T) {
	h := license.NewHealth(10, 0.05) // window of 10 probes, >5% errors is sick
	if !h.Healthy() {
		t.Fatal("no data: healthy")
	}
	for i := 0; i < 10; i++ {
		h.Observe(true)
	}
	h.Observe(false) // 1 of 10 = 10% > 5%
	if h.Healthy() {
		t.Fatal("10% errors must pause")
	}
	for i := 0; i < 9; i++ {
		h.Observe(true)
		if h.Healthy() {
			t.Fatalf("failure still in the window after %d successes", i+1)
		}
	}
	h.Observe(true) // the failure has left the window
	if !h.Healthy() {
		t.Fatal("must resume once the window is clean")
	}
}

func TestProbeCountsErrorsAndSlowResponses(t *testing.T) {
	var mode atomic.Int32 // 0 ok, 1 503, 2 slow
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 1:
			w.WriteHeader(503)
		case 2:
			time.Sleep(200 * time.Millisecond)
		}
		w.Write([]byte(`{"total":20,"in_use":0}`))
	}))
	defer srv.Close()
	p := &license.Prober{URL: srv.URL, Client: srv.Client(), Slow: 100 * time.Millisecond}
	ctx := context.Background()
	if !p.Probe(ctx) {
		t.Fatal("ok response is healthy")
	}
	mode.Store(1)
	if p.Probe(ctx) {
		t.Fatal("503 is an error")
	}
	mode.Store(2)
	if p.Probe(ctx) {
		t.Fatal("slow response is an error")
	}
	srv.Close()
	mode.Store(0)
	if p.Probe(ctx) {
		t.Fatal("down server is an error")
	}
}

func TestPollerWritesSnapshotWithDeskEstimate(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	reg, _, _ := st.CreateRegression(ctx, store.NewRegression{Owner: "o", Team: "team-a", Tier: "nightly", Type: "adhoc", Tests: []store.TestSpec{{Name: "t", Seed: 1}}})
	_ = reg
	j, _ := st.ClaimDispatch(ctx, "", 1)
	st.AcquireLease(ctx, j[0].ID, 1, "tok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"total":20,"in_use":7}`))
	}))
	defer srv.Close()
	p := &license.Poller{St: st, URL: srv.URL, Client: srv.Client()}
	if err := p.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	sn, _ := st.RecentSnapshots(ctx, 1)
	if len(sn) != 1 || sn[0].Total != 20 || sn[0].InUse != 7 || sn[0].Ours != 1 || sn[0].Desk != 6 {
		t.Fatalf("%+v", sn)
	}
	srv.Close()
	if err := p.Tick(ctx); err == nil {
		t.Fatal("unreachable server must be an error, not a zero snapshot")
	}
	if sn, _ := st.RecentSnapshots(ctx, 5); len(sn) != 1 {
		t.Fatalf("no snapshot on error, got %d", len(sn))
	}
}
