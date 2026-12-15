package licensesrv

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newTest(pool int) (*Server, *clock) {
	c := &clock{t: time.Unix(1000, 0)}
	return New(pool, 30*time.Second, c.Now), c
}

func post(h http.Handler, path string, body any) (int, map[string]any) {
	b, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", path, bytes.NewReader(b))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestPoolExhaustionReturns409(t *testing.T) {
	s, _ := newTest(20)
	h := s.Handler()
	for i := 0; i < 20; i++ {
		if code, _ := post(h, "/checkout", map[string]string{"holder": "x"}); code != 200 {
			t.Fatalf("checkout %d: %d", i, code)
		}
	}
	code, body := post(h, "/checkout", map[string]string{"holder": "x"})
	if code != 409 || body["error"] != "no_license" {
		t.Fatalf("got %d %v", code, body)
	}
}

func TestCheckinFreesSlotAndIsIdempotent(t *testing.T) {
	s, _ := newTest(1)
	h := s.Handler()
	_, b := post(h, "/checkout", map[string]string{"holder": "a"})
	tok := b["token"].(string)
	if code, _ := post(h, "/checkin", map[string]string{"token": tok}); code != 200 {
		t.Fatal(code)
	}
	_, b2 := post(h, "/checkout", map[string]string{"holder": "b"})
	if b2["token"] == nil {
		t.Fatal("slot not freed")
	}
	// second checkin of old token must not free b's slot
	if code, _ := post(h, "/checkin", map[string]string{"token": tok}); code != 200 {
		t.Fatal(code)
	}
	if code, _ := post(h, "/checkin", map[string]string{"token": "nope"}); code != 200 {
		t.Fatal("unknown token must be 200, got", code)
	}
	if code, _ := post(h, "/checkout", map[string]string{"holder": "c"}); code != 409 {
		t.Fatalf("double checkin freed extra slot: %d", code)
	}
}

func TestHeartbeatKeepsAliveAndReapReclaims(t *testing.T) {
	s, c := newTest(1)
	h := s.Handler()
	_, b := post(h, "/checkout", map[string]string{"holder": "a"})
	tok := b["token"].(string)
	c.Add(20 * time.Second)
	if code, _ := post(h, "/heartbeat", map[string]string{"token": tok}); code != 200 {
		t.Fatal(code)
	}
	c.Add(20 * time.Second)
	s.Reap()
	if s.InUse() != 1 {
		t.Fatal("reaped despite heartbeat")
	}
	c.Add(31 * time.Second)
	s.Reap()
	if s.InUse() != 0 || s.Reclaimed() != 1 {
		t.Fatalf("in_use=%d reclaimed=%d", s.InUse(), s.Reclaimed())
	}
	if code, _ := post(h, "/heartbeat", map[string]string{"token": tok}); code != 404 {
		t.Fatalf("heartbeat on reclaimed: %d", code)
	}
}

func TestDownRefusesEverythingButAdmin(t *testing.T) {
	s, _ := newTest(1)
	h := s.Handler()
	post(h, "/admin/faults", map[string]any{"down": true})
	if code, _ := post(h, "/checkout", map[string]string{"holder": "a"}); code != 503 {
		t.Fatal(code)
	}
	post(h, "/admin/faults", map[string]any{"down": false})
	if code, _ := post(h, "/checkout", map[string]string{"holder": "a"}); code != 200 {
		t.Fatal(code)
	}
}

func TestConcurrentCheckoutsNeverExceedPool(t *testing.T) {
	s, _ := newTest(20)
	h := s.Handler()
	var ok int32
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, _ := post(h, "/checkout", map[string]string{"holder": "x"}); code == 200 {
				atomic.AddInt32(&ok, 1)
			}
		}()
	}
	wg.Wait()
	if ok != 20 {
		t.Fatalf("got %d successes", ok)
	}
}
