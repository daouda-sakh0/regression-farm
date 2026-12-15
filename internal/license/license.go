// Package license holds farmd's view of the external license server: usage snapshots
// (for the quota adjuster) and a health probe (to pause dispatch when it is sick).
package license

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"regression-farm/internal/store"
)

// Health is a sliding window over the last N probe results. It is unhealthy while the
// window's error rate exceeds maxErr; recovery comes as failures age out of the window,
// which gives natural hysteresis (one good probe does not resume a sick server).
type Health struct {
	mu     sync.Mutex
	window []bool
	next   int
	filled int
	maxErr float64
}

func NewHealth(window int, maxErr float64) *Health {
	return &Health{window: make([]bool, window), maxErr: maxErr}
}

func (h *Health) Observe(ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.window[h.next] = ok
	h.next = (h.next + 1) % len(h.window)
	if h.filled < len(h.window) {
		h.filled++
	}
}

// ErrorRate over the probes seen so far in the window.
func (h *Health) ErrorRate() float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.filled == 0 {
		return 0
	}
	bad := 0
	for i := 0; i < h.filled; i++ {
		if !h.window[i] {
			bad++
		}
	}
	return float64(bad) / float64(h.filled)
}

func (h *Health) Healthy() bool { return h.ErrorRate() <= h.maxErr }

// Prober checks the license server: a non-200, a transport error, or a response slower
// than Slow counts as a failure.
type Prober struct {
	URL    string
	Client *http.Client
	Slow   time.Duration
}

func (p *Prober) Probe(ctx context.Context) bool {
	start := time.Now()
	req, _ := http.NewRequestWithContext(ctx, "GET", p.URL+"/usage", nil)
	resp, err := p.Client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK && time.Since(start) <= p.Slow
}

// Watch probes every interval, feeds h, and logs pause/resume transitions.
func (p *Prober) Watch(ctx context.Context, h *Health, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	was := true
	for {
		h.Observe(p.Probe(ctx))
		if now := h.Healthy(); now != was {
			if now {
				log.Printf("license server healthy again (error rate %.0f%%): dispatch resumes", 100*h.ErrorRate())
			} else {
				log.Printf("license server sick (error rate %.0f%%): dispatch paused", 100*h.ErrorRate())
			}
			was = now
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Poller writes license_snapshots: the server's in-use count against the leases the farm
// itself holds. The difference is the desk-usage estimate.
type Poller struct {
	St     *store.Store
	URL    string
	Client *http.Client
}

func (p *Poller) Tick(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", p.URL+"/usage", nil)
	resp, err := p.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("usage: %s", resp.Status)
	}
	var u struct {
		Total int `json:"total"`
		InUse int `json:"in_use"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return err
	}
	ours, err := p.St.ActiveLeases(ctx)
	if err != nil {
		return err
	}
	return p.St.AddSnapshot(ctx, store.Snapshot{Total: u.Total, InUse: u.InUse, Ours: ours, Desk: u.InUse - ours})
}

func (p *Poller) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := p.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("license snapshot: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
