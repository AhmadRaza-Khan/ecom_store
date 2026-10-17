// Package netsafe is an HTTP client for fetching merchant-supplied URLs (image
// import, later webhooks and feeds) without SSRF (specs 34 T6): the resolved
// address is checked at connect time, so DNS rebinding and redirects to
// internal hosts are blocked too.
package netsafe

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

var (
	ErrBlocked  = errors.New("netsafe: destination not allowed")
	ErrTooLarge = errors.New("netsafe: response too large")
)

// blocked ranges beyond what netip classifies (CGNAT, benchmarking, reserved).
var extraBlocked = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("2001:db8::/32"),
}

// Allowed reports whether an address is publicly routable.
func Allowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	for _, p := range extraBlocked {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// Options tune the client. AllowPrivate and AnyPort exist only for tests.
type Options struct {
	Timeout      time.Duration
	MaxRedirects int
	AllowPrivate bool
	AnyPort      bool
	// NoRedirects returns a redirect response as it is (webhooks: a 3xx is
	// not a delivery).
	NoRedirects bool
	// TLS overrides the TLS settings (tests trust their own server).
	TLS *tls.Config
}

// Client fetches untrusted URLs.
type Client struct {
	hc *http.Client
	o  Options
}

// New returns a client that refuses non-public destinations, at every hop.
func New(o Options) *Client {
	if o.Timeout == 0 {
		o.Timeout = 20 * time.Second
	}
	if o.MaxRedirects == 0 {
		o.MaxRedirects = 3
	}
	c := &Client{o: o}
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		// Runs after DNS resolution, for every connection (including redirects).
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return ErrBlocked
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || (!o.AllowPrivate && !Allowed(ip)) {
				return fmt.Errorf("%w: %s", ErrBlocked, host)
			}
			return nil
		},
	}
	c.hc = &http.Client{
		Timeout: o.Timeout,
		Transport: &http.Transport{
			DialContext:           dialer.DialContext,
			Proxy:                 nil, // never through an environment proxy
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
			MaxIdleConns:          10,
			TLSClientConfig:       o.TLS,
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if o.NoRedirects {
				return http.ErrUseLastResponse
			}
			if len(via) > o.MaxRedirects {
				return errors.New("netsafe: too many redirects")
			}
			return c.checkURL(req.URL)
		},
	}
	return c
}

func (c *Client) checkURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: scheme %q", ErrBlocked, u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("%w: credentials in URL", ErrBlocked)
	}
	if c.o.AnyPort {
		return nil
	}
	switch u.Port() {
	case "", "80", "443", "8080", "8443":
		return nil
	}
	return fmt.Errorf("%w: port %s", ErrBlocked, u.Port())
}

// Do sends req if its URL is allowed (the address is checked again when
// connecting).
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	if err := c.checkURL(req.URL); err != nil {
		return nil, err
	}
	return c.hc.Do(req) //nolint:gosec // G704: this is the SSRF guard: the URL was checked above and every dial is checked again
}

// CheckURL reports whether a URL may be called (scheme, credentials, port).
func (c *Client) CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: invalid URL", ErrBlocked)
	}
	return c.checkURL(u)
}

// Fetch GETs rawURL and returns at most maxBytes of body with its content type.
func (c *Client) Fetch(ctx context.Context, rawURL string, maxBytes int64) ([]byte, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", fmt.Errorf("%w: invalid URL", ErrBlocked)
	}
	if err := c.checkURL(u); err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "sooquna-media-import/1.0")
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("netsafe: status %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return nil, "", ErrTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(body)) > maxBytes {
		return nil, "", ErrTooLarge
	}
	return body, resp.Header.Get("Content-Type"), nil
}
