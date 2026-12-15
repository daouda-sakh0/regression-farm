// Package licensesrv is a fake FlexLM-style license server with failure knobs.
package licensesrv

import (
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Server struct {
	pool int
	ttl  time.Duration
	now  func() time.Time

	mu        sync.Mutex
	tokens    map[string]time.Time // token -> last heartbeat
	reclaimed int
	faults    faults

	reg       *prometheus.Registry
	inUse     prometheus.Gauge
	checkouts *prometheus.CounterVec
	reclaimC  prometheus.Counter
}

type faults struct {
	LatencyMS int     `json:"latency_ms"`
	ErrorRate float64 `json:"error_rate"`
	Down      bool    `json:"down"`
}

func New(poolSize int, ttl time.Duration, now func() time.Time) *Server {
	s := &Server{pool: poolSize, ttl: ttl, now: now, tokens: map[string]time.Time{}, reg: prometheus.NewRegistry()}
	s.inUse = prometheus.NewGauge(prometheus.GaugeOpts{Name: "licensed_in_use", Help: "licenses checked out"})
	s.checkouts = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "licensed_checkouts_total", Help: "checkout attempts"}, []string{"result"})
	s.reclaimC = prometheus.NewCounter(prometheus.CounterOpts{Name: "licensed_reclaimed_total", Help: "tokens reclaimed after TTL"})
	s.reg.MustRegister(s.inUse, s.checkouts, s.reclaimC)
	return s
}

func (s *Server) InUse() int     { s.mu.Lock(); defer s.mu.Unlock(); return len(s.tokens) }
func (s *Server) Reclaimed() int { s.mu.Lock(); defer s.mu.Unlock(); return s.reclaimed }

// Reap reclaims tokens with no heartbeat for ttl.
func (s *Server) Reap() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for tok, last := range s.tokens {
		if s.now().Sub(last) > s.ttl {
			delete(s.tokens, tok)
			s.reclaimed++
			s.reclaimC.Inc()
		}
	}
	s.inUse.Set(float64(len(s.tokens)))
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /checkout", s.guard(s.checkout))
	mux.HandleFunc("POST /heartbeat", s.guard(s.heartbeat))
	mux.HandleFunc("POST /checkin", s.guard(s.checkin))
	mux.HandleFunc("GET /usage", s.guard(s.usage))
	mux.HandleFunc("POST /admin/faults", s.setFaults)
	mux.Handle("GET /metrics", promhttp.HandlerFor(s.reg, promhttp.HandlerOpts{}))
	return mux
}

func (s *Server) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		f := s.faults
		s.mu.Unlock()
		if f.LatencyMS > 0 {
			time.Sleep(time.Duration(f.LatencyMS) * time.Millisecond)
		}
		if f.Down || (f.ErrorRate > 0 && rand.Float64() < f.ErrorRate) {
			writeJSON(w, 503, map[string]string{"error": "unavailable"})
			return
		}
		h(w, r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func decodeToken(r *http.Request) string {
	var b struct {
		Token string `json:"token"`
	}
	json.NewDecoder(r.Body).Decode(&b)
	return b.Token
}

func (s *Server) checkout(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.tokens) >= s.pool {
		s.checkouts.WithLabelValues("no_license").Inc()
		writeJSON(w, 409, map[string]string{"error": "no_license"})
		return
	}
	buf := make([]byte, 8)
	crand.Read(buf)
	tok := hex.EncodeToString(buf)
	s.tokens[tok] = s.now()
	s.inUse.Set(float64(len(s.tokens)))
	s.checkouts.WithLabelValues("ok").Inc()
	writeJSON(w, 200, map[string]string{"token": tok})
}

func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	tok := decodeToken(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tokens[tok]; !ok {
		writeJSON(w, 404, map[string]string{"error": "unknown_token"})
		return
	}
	s.tokens[tok] = s.now()
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

func (s *Server) checkin(w http.ResponseWriter, r *http.Request) {
	tok := decodeToken(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, tok)
	s.inUse.Set(float64(len(s.tokens)))
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, 200, map[string]int{"total": s.pool, "in_use": len(s.tokens)})
}

func (s *Server) setFaults(w http.ResponseWriter, r *http.Request) {
	var f faults
	if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad_json"})
		return
	}
	s.mu.Lock()
	s.faults = f
	s.mu.Unlock()
	writeJSON(w, 200, f)
}
