package httpx

import (
	"net"
	"net/http"
	"strings"

	"github.com/ecom-platform/ecom/internal/platform/errs"
)

// HostRouter dispatches by Host header (hostname only, case-insensitive) to the
// per-surface routers of one binary: accounts.*, api.*, admin.*.
func HostRouter(routes map[string]http.Handler) http.Handler {
	byHost := make(map[string]http.Handler, len(routes))
	for h, handler := range routes {
		byHost[strings.ToLower(h)] = handler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if next, ok := byHost[strings.ToLower(strings.TrimSuffix(host, "."))]; ok {
			next.ServeHTTP(w, r)
			return
		}
		WriteError(w, r, errs.NotFound("unknown_host", "Unknown host."))
	})
}
