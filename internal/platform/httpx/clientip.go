package httpx

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientIPSource says where the real client address comes from. Only use a
// header source when every request reaches the app through that proxy;
// otherwise clients can spoof it to dodge rate limits.
type ClientIPSource string

const (
	// IPFromRemoteAddr uses the TCP peer (no proxy in front).
	IPFromRemoteAddr ClientIPSource = "remote_addr"
	// IPFromXFF uses the right-most X-Forwarded-For entry, i.e. the address our
	// own Caddy saw. Use when Caddy is the only entry point.
	IPFromXFF ClientIPSource = "x-forwarded-for"
	// IPFromCloudflare uses CF-Connecting-IP. Use only when the origin accepts
	// traffic exclusively from Cloudflare (Authenticated Origin Pulls).
	IPFromCloudflare ClientIPSource = "cf-connecting-ip"
)

// ClientIP returns the client's address, or the zero Addr if it is unparseable.
func ClientIP(r *http.Request, src ClientIPSource) netip.Addr {
	var raw string
	switch src {
	case IPFromRemoteAddr:
	case IPFromCloudflare:
		raw = r.Header.Get("CF-Connecting-IP")
	case IPFromXFF:
		xff := r.Header.Values("X-Forwarded-For")
		if len(xff) > 0 {
			parts := strings.Split(xff[len(xff)-1], ",")
			raw = strings.TrimSpace(parts[len(parts)-1])
		}
	}
	if raw == "" {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		raw = host
	}
	ip, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Addr{}
	}
	return ip.Unmap()
}
