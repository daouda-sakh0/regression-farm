package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Config struct {
	FarmdURL, LicenseURL, JobID, Pod string
	Attempt                          int
	Timeout, KillGrace, RetryWindow  time.Duration
	CgroupEvents                     string // cgroup v2 memory.events; "" disables OOM detection
}

var tokenRe = regexp.MustCompile(`LICENSE CHECKOUT token=(\S+)`)

const tailMax = 4096

type tail struct{ b []byte }

// oomKills reads the oom_kill counter from a cgroup v2 memory.events file (-1 if unavailable).
func oomKills(path string) int {
	if path == "" {
		return -1
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(b), "\n") {
		var n int
		if _, err := fmt.Sscanf(line, "oom_kill %d", &n); err == nil {
			return n
		}
	}
	return -1
}

func (t *tail) add(line string) {
	t.b = append(t.b, line...)
	t.b = append(t.b, '\n')
	if len(t.b) > tailMax {
		t.b = t.b[len(t.b)-tailMax:]
	}
}

// post sends v as JSON, retrying with backoff until window elapses. Best effort.
func post(c *http.Client, url string, v any, window time.Duration) bool {
	body, _ := json.Marshal(v)
	deadline := time.Now().Add(window)
	for wait := 100 * time.Millisecond; ; wait *= 2 {
		resp, err := c.Post(url, "application/json", bytes.NewReader(body))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 500 {
				return true
			}
		}
		if time.Now().Add(wait).After(deadline) {
			return false
		}
		time.Sleep(wait)
	}
}

// Run wraps the simulator: reports facts, enforces the timeout, always returns the license, and
// returns the exit code the pod should have.
func Run(cfg Config, argv []string) int {
	hc := &http.Client{Timeout: 5 * time.Second}
	event := func(typ string, extra map[string]any) {
		m := map[string]any{"job_id": cfg.JobID, "attempt": cfg.Attempt, "type": typ, "pod": cfg.Pod}
		for k, v := range extra {
			m[k] = v
		}
		if !post(hc, cfg.FarmdURL+"/v1/events", m, cfg.RetryWindow) {
			fmt.Fprintf(os.Stderr, "runner: could not deliver %s event\n", typ)
		}
	}
	checkin := func(token string) {
		if token != "" {
			post(hc, cfg.LicenseURL+"/checkin", map[string]string{"token": token}, 3*time.Second)
		}
	}

	// Events go out in order from one goroutine so the pipe reader never blocks on farmd.
	events := make(chan func(), 16)
	var evWG sync.WaitGroup
	evWG.Add(1)
	go func() {
		defer evWG.Done()
		for f := range events {
			f()
		}
	}()
	events <- func() { event("started", nil) }

	oomBefore := oomKills(cfg.CgroupEvents)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pr, pw, _ := os.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		close(events)
		evWG.Wait()
		event("finished", map[string]any{"exit_code": 127, "log_tail": err.Error()})
		return 127
	}
	pw.Close()

	var tl tail
	var token string
	var mu sync.Mutex
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			fmt.Println(line)
			mu.Lock()
			tl.add(line)
			if m := tokenRe.FindStringSubmatch(line); m != nil && token == "" {
				token = m[1]
				t := token
				events <- func() { event("license_acquired", map[string]any{"token": t}) }
			}
			mu.Unlock()
		}
	}()

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	termCh := make(chan os.Signal, 1)
	signal.Notify(termCh, syscall.SIGTERM)
	defer signal.Stop(termCh)
	timedOut, terminated := false, false
	var werr error
	select {
	case werr = <-waitCh:
	case <-termCh:
		// Preempted or drained: stop the simulator, return the license, report nothing final.
		terminated = true
		syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case werr = <-waitCh:
		case <-time.After(cfg.KillGrace):
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			werr = <-waitCh
		}
	case <-time.After(cfg.Timeout):
		timedOut = true
		syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case werr = <-waitCh:
		case <-time.After(cfg.KillGrace):
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			werr = <-waitCh
		}
	}
	// Make sure no stragglers keep the pipe (and maybe a license) open.
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	<-readDone

	exit, sig := 0, ""
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok {
		if ws.Signaled() {
			sig = ws.Signal().String()
			exit = 128 + int(ws.Signal())
		} else {
			exit = ws.ExitStatus()
		}
	}
	_ = werr
	if timedOut {
		exit = 124
	}
	mu.Lock()
	tok, logTail := token, strings.TrimSpace(string(tl.b))
	mu.Unlock()

	// Belt and braces: return the license before reporting. Check-in is idempotent.
	checkin(tok)
	close(events)
	evWG.Wait()
	if terminated {
		return 143
	}
	reason := ""
	if oomBefore >= 0 && oomKills(cfg.CgroupEvents) > oomBefore {
		reason = "OOMKilled" // the kernel killed the simulator for exceeding the pod memory limit
	}
	event("finished", map[string]any{"exit_code": exit, "signal": sig, "timed_out": timedOut, "token": tok, "log_tail": logTail, "reason": reason})
	return exit
}
