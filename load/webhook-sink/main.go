// Command webhook-sink receives webhooks during a load test (load/webhooks.js)
// and reports how long each took from the event (X-Sooquna-Triggered-At) to
// arrival. It answers 200 at once, as a well-behaved receiver should.
//
//	go run ./load/webhook-sink -addr :9999
//
// GET /stats returns {count, duplicates, latencies_ms}; POST /reset clears.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"sync"
	"time"
)

type sink struct {
	mu        sync.Mutex
	latencies []float64
	seen      map[string]bool
	dups      int
}

func (s *sink) hook(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	at, err := time.Parse(time.RFC3339Nano, r.Header.Get("X-Sooquna-Triggered-At"))
	key := r.Header.Get("X-Sooquna-Event-Id") + "/" + r.Header.Get("X-Sooquna-Webhook-Id")
	s.mu.Lock()
	if s.seen[key] {
		s.dups++
	} else if err == nil {
		s.seen[key] = true
		s.latencies = append(s.latencies, float64(now.Sub(at).Milliseconds()))
	}
	s.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (s *sink) stats(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"count": len(s.latencies), "duplicates": s.dups, "latencies_ms": append([]float64{}, s.latencies...)})
}

func (s *sink) reset(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	s.latencies, s.seen, s.dups = nil, map[string]bool{}, 0
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func main() {
	addr := flag.String("addr", ":9999", "listen address")
	flag.Parse()
	s := &sink{seen: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook/", s.hook)
	mux.HandleFunc("GET /stats", s.stats)
	mux.HandleFunc("POST /reset", s.reset)
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Printf("webhook sink on %s", *addr)
	log.Fatal(srv.ListenAndServe())
}
