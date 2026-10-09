package domains

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"time"
)

// Provisioner gets a domain its certificate (specs 22 §3). The MVP is
// Caddy's on-demand TLS: the first HTTPS request to a verified host makes
// Caddy obtain the certificate (after asking /internal/domain-check), so
// Add "warms up" the host and Status reads the certificate it serves.
// Cloudflare for SaaS would implement the same interface at scale.
type Provisioner interface {
	Add(ctx context.Context, host string) error
	Status(ctx context.Context, host string) (CertStatus, error)
	Remove(ctx context.Context, host string) error
}

type CertStatus struct {
	Valid     bool
	ExpiresAt time.Time
}

// CaddyOnDemand talks TLS to the ingress the way a visitor would.
type CaddyOnDemand struct {
	Port string // public HTTPS port ("" = 443; 8443 locally)
	// Insecure accepts certificates from an untrusted CA (local Caddy's
	// internal CA). Never set in production.
	Insecure bool
}

func (c CaddyOnDemand) addr(host string) string {
	port := c.Port
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(host, port)
}

func (c CaddyOnDemand) Add(ctx context.Context, host string) error {
	_, err := c.Status(ctx, host)
	return err
}

func (c CaddyOnDemand) Status(ctx context.Context, host string) (CertStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second) // issuing can take a while
	defer cancel()
	d := tls.Dialer{Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: c.Insecure}} //nolint:gosec // local CA only, see Insecure
	conn, err := d.DialContext(ctx, "tcp", c.addr(host))
	if err != nil {
		return CertStatus{}, err
	}
	defer conn.Close()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return CertStatus{}, errors.New("no certificate served")
	}
	if err := certs[0].VerifyHostname(host); err != nil {
		return CertStatus{}, err
	}
	return CertStatus{Valid: time.Now().Before(certs[0].NotAfter), ExpiresAt: certs[0].NotAfter}, nil
}

// Remove: Caddy stops renewing once the ask endpoint says no.
func (CaddyOnDemand) Remove(context.Context, string) error { return nil }
