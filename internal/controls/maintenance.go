package controls

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// Maintenance is platform_settings["maintenance"]: storefronts show a
// maintenance page, and/or the admin keeps reading but stops writing.
type Maintenance struct {
	Storefront bool   `json:"storefront"`
	Admin      bool   `json:"admin"`
	Message    string `json:"message"`
}

func (s *Service) Maintenance(ctx context.Context) Maintenance {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.maintAt.IsZero() && s.now().Sub(s.maintAt) < cacheTTL {
		return s.maint
	}
	var raw []byte
	err := s.platform.QueryRow(ctx, `SELECT value FROM platform_settings WHERE key = 'maintenance'`).Scan(&raw)
	var m Maintenance
	switch {
	case err == nil:
		_ = json.Unmarshal(raw, &m)
	case !errors.Is(err, pgx.ErrNoRows):
		// Keep serving with the last known state rather than going down.
		s.log.WarnContext(ctx, "maintenance setting unavailable", "error", err)
		return s.maint
	}
	s.maint, s.maintAt = m, s.now()
	return m
}

var errAdminMaintenance = errs.Unavailable("maintenance", "Sooquna is under maintenance. Changes are paused for a few minutes; you can keep browsing.", nil)

// AdminMiddleware pauses writes during admin maintenance (reads go on).
func (s *Service) AdminMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions && s.Maintenance(r.Context()).Admin {
			w.Header().Set("Retry-After", "300")
			httpx.WriteError(w, r, errAdminMaintenance)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// StorefrontMiddleware shows the maintenance page on every storefront.
func (s *Service) StorefrontMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := s.Maintenance(r.Context())
		if !m.Storefront {
			next.ServeHTTP(w, r)
			return
		}
		msg := m.Message
		if msg == "" {
			msg = "We're making some improvements and will be back shortly."
		}
		w.Header().Set("Retry-After", "300")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">` +
			`<meta name="robots" content="noindex"><title>Back soon</title><style>body{font:16px/1.5 system-ui,sans-serif;margin:0;min-height:100vh;` +
			`display:flex;align-items:center;justify-content:center;background:#fafaf9;color:#1c1917}main{max-width:28rem;padding:2rem;text-align:center}` +
			`h1{font-size:1.5rem;margin:0 0 .5rem}p{color:#57534e;margin:0}</style></head><body><main><h1>Back soon</h1><p>` +
			html.EscapeString(msg) + `</p></main></body></html>`))
	})
}
