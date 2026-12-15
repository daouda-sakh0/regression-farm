package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestTargetIsASlowWaveBetweenZeroAndMax(t *testing.T) {
	p := 100 * time.Second
	cases := []struct {
		at   time.Duration
		want int
	}{{0, 0}, {25 * time.Second, 4}, {50 * time.Second, 8}, {75 * time.Second, 4}, {100 * time.Second, 0}}
	for _, c := range cases {
		if got := Target(c.at, p, 8); got != c.want {
			t.Errorf("Target(%v) = %d want %d", c.at, got, c.want)
		}
	}
	for s := 0; s < 300; s++ {
		if v := Target(time.Duration(s)*time.Second, p, 8); v < 0 || v > 8 {
			t.Fatalf("out of range: %d", v)
		}
	}
}

// fakeLicensed is a minimal license server: pool of n, counts heartbeats.
type fakeLicensed struct {
	mu         sync.Mutex
	pool       int
	held       map[string]bool
	heartbeats int
	next       int
}

func (f *fakeLicensed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b struct{ Token string }
	json.NewDecoder(r.Body).Decode(&b)
	switch r.URL.Path {
	case "/checkout":
		if len(f.held) >= f.pool {
			w.WriteHeader(409)
			return
		}
		f.next++
		tok := fmt.Sprint("t", f.next)
		f.held[tok] = true
		json.NewEncoder(w).Encode(map[string]string{"token": tok})
	case "/checkin":
		delete(f.held, b.Token)
	case "/heartbeat":
		if !f.held[b.Token] {
			w.WriteHeader(404)
			return
		}
		f.heartbeats++
	}
}

func TestStepConvergesOnTargetAndHeartbeats(t *testing.T) {
	f := &fakeLicensed{pool: 5, held: map[string]bool{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := &Desk{URL: srv.URL, Client: srv.Client()}
	ctx := context.Background()
	d.Step(ctx, 3)
	if len(d.held) != 3 || len(f.held) != 3 {
		t.Fatalf("held %d server %d want 3", len(d.held), len(f.held))
	}
	d.Step(ctx, 8) // pool is 5: takes what it can, no error
	if len(d.held) != 5 {
		t.Fatalf("held %d want 5 (pool exhausted)", len(d.held))
	}
	d.Step(ctx, 1)
	if len(d.held) != 1 || len(f.held) != 1 {
		t.Fatalf("held %d server %d want 1", len(d.held), len(f.held))
	}
	if f.heartbeats == 0 {
		t.Fatal("held licenses must be heartbeated")
	}
	// a token the server forgot (TTL reclaim) is dropped and re-acquired
	f.mu.Lock()
	f.held = map[string]bool{}
	f.mu.Unlock()
	d.Step(ctx, 1)
	d.Step(ctx, 1)
	if len(d.held) != 1 || len(f.held) != 1 {
		t.Fatalf("after reclaim: held %d server %d want 1", len(d.held), len(f.held))
	}
}
