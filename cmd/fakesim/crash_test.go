package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// A crashing simulator must die non-zero WITHOUT checking its license back in.
func TestCrashLeaksLicense(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fakesim")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	var checkins int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/checkin" {
			atomic.AddInt32(&checkins, 1)
		}
		w.Write([]byte(`{"token":"abc"}`))
	}))
	defer srv.Close()
	cmd := exec.Command(bin, "--test", "t", "--seed", "1", "--license-server", srv.URL)
	cmd.Env = append(os.Environ(), "CRASH_PCT=100", "RUNTIME_MEDIAN_MS=1000")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected non-zero exit; output: %s", out)
	}
	if strings.Contains(string(out), "TEST PASSED") || atomic.LoadInt32(&checkins) != 0 {
		t.Fatalf("crash must not pass or check in (checkins=%d): %s", checkins, out)
	}
}
