// deskusers models engineers running the simulator interactively from their desks: they
// take licenses from the same pool, outside the farm, on a slow wave between 0 and
// DESK_MAX. External to the farm: it imports nothing from internal/.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"time"
)

// Target is the number of licenses desk users want at elapsed time t: a raised cosine that
// starts at 0, peaks at max halfway through the period, and returns to 0.
func Target(t, period time.Duration, max int) int {
	phase := 2 * math.Pi * float64(t) / float64(period)
	return int(math.Round(float64(max) / 2 * (1 - math.Cos(phase))))
}

type Desk struct {
	URL    string
	Client *http.Client
	held   []string
}

func (d *Desk) post(ctx context.Context, path, token string) (*http.Response, error) {
	b, _ := json.Marshal(map[string]string{"token": token})
	req, _ := http.NewRequestWithContext(ctx, "POST", d.URL+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	return d.Client.Do(req)
}

// Step heartbeats held licenses (dropping any the server no longer knows), then checks
// out or in until holding target. A full pool or a sick server just means fewer held.
func (d *Desk) Step(ctx context.Context, target int) {
	kept := d.held[:0]
	for _, tok := range d.held {
		resp, err := d.post(ctx, "/heartbeat", tok)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusNotFound {
				continue // reclaimed by TTL
			}
		}
		kept = append(kept, tok)
	}
	d.held = kept
	for len(d.held) > target {
		tok := d.held[len(d.held)-1]
		if resp, err := d.post(ctx, "/checkin", tok); err == nil {
			resp.Body.Close()
		}
		d.held = d.held[:len(d.held)-1]
	}
	for len(d.held) < target {
		resp, err := d.post(ctx, "/checkout", "")
		if err != nil {
			return
		}
		var out struct{ Token string }
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || out.Token == "" {
			return
		}
		d.held = append(d.held, out.Token)
	}
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return def
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	url := os.Getenv("LICENSE_SERVER")
	if url == "" {
		url = "http://licensed.farm-system:8080"
	}
	max, period := envInt("DESK_MAX", 8), time.Duration(envInt("DESK_PERIOD", 300))*time.Second
	d := &Desk{URL: url, Client: &http.Client{Timeout: 3 * time.Second}}
	start := time.Now()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	last := -1
	for {
		target := Target(time.Since(start), period, max)
		d.Step(ctx, target)
		if target != last {
			log.Printf("desk users want %d, hold %d", target, len(d.held))
			last = target
		}
		select {
		case <-ctx.Done():
			d.Step(context.Background(), 0)
			return
		case <-tick.C:
		}
	}
}
