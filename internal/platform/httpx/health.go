package httpx

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Checker reports whether a dependency is reachable.
type Checker func(ctx context.Context) error

// Health backs /healthz (liveness: the process is up) and /readyz (readiness:
// dependencies reachable and not draining).
type Health struct {
	mu       sync.RWMutex
	names    []string
	checks   map[string]Checker
	draining atomic.Bool
}

func NewHealth() *Health { return &Health{checks: map[string]Checker{}} }

func (h *Health) Add(name string, c Checker) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.checks[name]; !ok {
		h.names = append(h.names, name)
	}
	h.checks[name] = c
}

func (h *Health) SetDraining() { h.draining.Store(true) }

func (h *Health) Live(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type readyResponse struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks"`
}

func (h *Health) Ready(w http.ResponseWriter, r *http.Request) {
	if h.draining.Load() {
		WriteJSON(w, http.StatusServiceUnavailable, readyResponse{Status: "draining", Checks: map[string]string{}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	h.mu.RLock()
	names := append([]string(nil), h.names...)
	checks := make([]Checker, len(names))
	for i, n := range names {
		checks[i] = h.checks[n]
	}
	h.mu.RUnlock()

	results := make([]string, len(names))
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Go(func() {
			if err := c(ctx); err != nil {
				results[i] = "fail"
			} else {
				results[i] = "ok"
			}
		})
	}
	wg.Wait()

	resp := readyResponse{Status: "ok", Checks: make(map[string]string, len(names))}
	status := http.StatusOK
	for i, n := range names {
		resp.Checks[n] = results[i]
		if results[i] != "ok" {
			resp.Status, status = "fail", http.StatusServiceUnavailable
		}
	}
	WriteJSON(w, status, resp)
}
