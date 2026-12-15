package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type rec struct {
	mu       sync.Mutex
	events   []map[string]any
	checkins []string
}

func (r *rec) farmd() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		var m map[string]any
		json.NewDecoder(q.Body).Decode(&m)
		r.mu.Lock()
		r.events = append(r.events, m)
		r.mu.Unlock()
	}))
}

func (r *rec) licensed() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		var m map[string]string
		json.NewDecoder(q.Body).Decode(&m)
		if q.URL.Path == "/checkin" {
			r.mu.Lock()
			r.checkins = append(r.checkins, m["token"])
			r.mu.Unlock()
		}
	}))
}

func (r *rec) types() string {
	var s []string
	for _, e := range r.events {
		s = append(s, e["type"].(string))
	}
	return strings.Join(s, ",")
}

func cfg(f, l string) Config {
	return Config{FarmdURL: f, LicenseURL: l, JobID: "j1", Attempt: 1, Pod: "pod1", Timeout: 5 * time.Second, KillGrace: 500 * time.Millisecond, RetryWindow: time.Second}
}

func sh(script string) []string { return []string{"sh", "-c", script} }

func TestPassReportsEventsAndChecksIn(t *testing.T) {
	var r rec
	f, l := r.farmd(), r.licensed()
	defer f.Close()
	defer l.Close()
	code := Run(cfg(f.URL, l.URL), sh(`echo "LICENSE CHECKOUT token=abc"; echo "TEST PASSED"`))
	if code != 0 || r.types() != "started,license_acquired,finished" {
		t.Fatalf("code=%d events=%s", code, r.types())
	}
	fin := r.events[2]
	if fin["token"] != "abc" || fin["exit_code"].(float64) != 0 {
		t.Fatalf("%v", fin)
	}
	if len(r.checkins) != 1 || r.checkins[0] != "abc" {
		t.Fatalf("checkins %v", r.checkins)
	}
}

func TestFailureKeepsLogTailAndExitCode(t *testing.T) {
	var r rec
	f, l := r.farmd(), r.licensed()
	defer f.Close()
	defer l.Close()
	code := Run(cfg(f.URL, l.URL), sh(`echo "LICENSE CHECKOUT token=t9"; echo "TEST FAILED: boom"; exit 1`))
	fin := r.events[len(r.events)-1]
	if code != 1 || !strings.Contains(fin["log_tail"].(string), "TEST FAILED") || fin["exit_code"].(float64) != 1 {
		t.Fatalf("code=%d %v", code, fin)
	}
}

func TestLogTailCappedAt4KB(t *testing.T) {
	var r rec
	f, l := r.farmd(), r.licensed()
	defer f.Close()
	defer l.Close()
	Run(cfg(f.URL, l.URL), sh(`i=0; while [ $i -lt 2000 ]; do echo "line $i padding padding padding"; i=$((i+1)); done; echo END`))
	tail := r.events[len(r.events)-1]["log_tail"].(string)
	if len(tail) > 4096 || !strings.Contains(tail, "END") {
		t.Fatalf("len=%d", len(tail))
	}
}

func TestTimeoutKillsProcessGroupAndStillChecksIn(t *testing.T) {
	var r rec
	f, l := r.farmd(), r.licensed()
	defer f.Close()
	defer l.Close()
	c := cfg(f.URL, l.URL)
	c.Timeout = time.Second
	start := time.Now()
	code := Run(c, sh(`echo "LICENSE CHECKOUT token=slow"; sleep 30 & wait`))
	fin := r.events[len(r.events)-1]
	if fin["timed_out"] != true || code == 0 || time.Since(start) > 10*time.Second {
		t.Fatalf("code=%d took=%v %v", code, time.Since(start), fin)
	}
	if len(r.checkins) != 1 || r.checkins[0] != "slow" {
		t.Fatalf("license not returned on timeout: %v", r.checkins)
	}
}

func TestFarmdDownStillReturnsSimExitCodeAndChecksIn(t *testing.T) {
	var r rec
	l := r.licensed()
	defer l.Close()
	c := cfg("http://127.0.0.1:1", l.URL)
	c.RetryWindow = 500 * time.Millisecond
	code := Run(c, sh(`echo "LICENSE CHECKOUT token=zz"; exit 1`))
	if code != 1 || len(r.checkins) != 1 || r.checkins[0] != "zz" {
		t.Fatalf("code=%d checkins=%v", code, r.checkins)
	}
}

func TestNoTokenNoCheckin(t *testing.T) {
	var r rec
	f, l := r.farmd(), r.licensed()
	defer f.Close()
	defer l.Close()
	code := Run(cfg(f.URL, l.URL), sh(`echo "LICENSE ERROR: no license available"; exit 3`))
	if code != 3 || len(r.checkins) != 0 || r.types() != "started,finished" {
		t.Fatalf("code=%d checkins=%v events=%s", code, r.checkins, r.types())
	}
}

// Preemption (Kueue) and node drains deliver SIGTERM to the pod. The runner must stop the
// simulator and return the license promptly, but must NOT report the attempt finished:
// Kueue will requeue the job.
func TestSIGTERMReturnsLicenseWithoutFinishedEvent(t *testing.T) {
	var r rec
	f, l := r.farmd(), r.licensed()
	defer f.Close()
	defer l.Close()
	go func() {
		time.Sleep(700 * time.Millisecond)
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
	}()
	start := time.Now()
	code := Run(cfg(f.URL, l.URL), sh(`echo "LICENSE CHECKOUT token=pre"; sleep 30 & wait`))
	r.mu.Lock()
	defer r.mu.Unlock()
	if code != 143 || time.Since(start) > 8*time.Second {
		t.Fatalf("code=%d took=%v", code, time.Since(start))
	}
	if len(r.checkins) != 1 || r.checkins[0] != "pre" {
		t.Fatalf("license not returned on SIGTERM: %v", r.checkins)
	}
	for _, e := range r.events {
		if e["type"] == "finished" {
			t.Fatalf("SIGTERM must not report finished: %v", e)
		}
	}
}

func TestOOMKillDetectedFromCgroupCounter(t *testing.T) {
	var r rec
	f, l := r.farmd(), r.licensed()
	defer f.Close()
	defer l.Close()
	ev := filepath.Join(t.TempDir(), "memory.events")
	os.WriteFile(ev, []byte("low 0\nhigh 0\nmax 3\noom 0\noom_kill 0\n"), 0o644)
	c := cfg(f.URL, l.URL)
	c.CgroupEvents = ev
	// the "simulator" bumps oom_kill (as the kernel would) and dies of SIGKILL
	code := Run(c, sh(`echo "LICENSE CHECKOUT token=oo"; printf 'oom_kill 1\n' > `+ev+`; kill -9 $$`))
	fin := r.events[len(r.events)-1]
	if fin["reason"] != "OOMKilled" || code == 0 {
		t.Fatalf("code=%d event=%v", code, fin)
	}
	if len(r.checkins) != 1 {
		t.Fatalf("license not returned after OOM: %v", r.checkins)
	}
}

func TestNoOOMReasonWhenCounterUnchanged(t *testing.T) {
	var r rec
	f, l := r.farmd(), r.licensed()
	defer f.Close()
	defer l.Close()
	ev := filepath.Join(t.TempDir(), "memory.events")
	os.WriteFile(ev, []byte("oom_kill 2\n"), 0o644)
	c := cfg(f.URL, l.URL)
	c.CgroupEvents = ev
	Run(c, sh(`kill -9 $$`))
	if fin := r.events[len(r.events)-1]; fin["reason"] != nil && fin["reason"] != "" {
		t.Fatalf("false OOM: %v", fin)
	}
}
