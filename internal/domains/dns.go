package domains

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/publicsuffix"
)

// DNS is what verification asks (specs 22 §2.3). Lookups go to public
// resolvers without a cache, so a merchant's change shows as soon as it's
// live; tests use a fake.
type DNS interface {
	LookupIP(ctx context.Context, host string) ([]netip.Addr, error)
	// LookupCNAME returns the canonical name at the end of the CNAME chain
	// (the host itself when there is none).
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
	// LookupCAA returns the CAA "issue" values of the closest name that has
	// any (nil: no CAA records, every CA may issue).
	LookupCAA(ctx context.Context, host string) ([]string, error)
}

// NetDNS asks the given servers ("1.1.1.1:53", or "1.1.1.1": port 53 is
// assumed); none means the system resolver (local development, where
// /etc/hosts points test domains here).
type NetDNS struct {
	Servers []string
	r       *net.Resolver
}

func NewNetDNS(servers []string) *NetDNS {
	servers = withDNSPort(servers)
	d := &NetDNS{Servers: servers, r: net.DefaultResolver}
	if len(servers) > 0 {
		d.r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dl net.Dialer
			return dl.DialContext(ctx, network, servers[rand.IntN(len(servers))]) //nolint:gosec // picking a resolver, not security
		}}
	}
	return d
}

func (d *NetDNS) LookupIP(ctx context.Context, host string) ([]netip.Addr, error) {
	ips, err := d.r.LookupNetIP(ctx, "ip", host)
	if notFound(err) {
		return nil, nil
	}
	for i := range ips {
		ips[i] = ips[i].Unmap()
	}
	return ips, err
}

func (d *NetDNS) LookupCNAME(ctx context.Context, host string) (string, error) {
	c, err := d.r.LookupCNAME(ctx, host)
	if notFound(err) {
		return host, nil
	}
	return strings.TrimSuffix(strings.ToLower(c), "."), err
}

func (d *NetDNS) LookupTXT(ctx context.Context, name string) ([]string, error) {
	txt, err := d.r.LookupTXT(ctx, name)
	if notFound(err) {
		return nil, nil
	}
	return txt, err
}

// LookupCAA walks up from the host to its registrable domain (RFC 8659)
// with a raw query (the standard library has no CAA lookup). Without
// configured servers there's nothing to ask: CAA is treated as absent.
func (d *NetDNS) LookupCAA(ctx context.Context, host string) ([]string, error) {
	if len(d.Servers) == 0 {
		return nil, nil
	}
	apex, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		apex = host
	}
	for name := host; ; {
		vals, found, err := d.caa(ctx, name)
		if err != nil || found {
			return vals, err
		}
		if name == apex {
			return nil, nil
		}
		_, rest, ok := strings.Cut(name, ".")
		if !ok {
			return nil, nil
		}
		name = rest
	}
}

func (d *NetDNS) caa(ctx context.Context, name string) ([]string, bool, error) {
	qname, err := dnsmessage.NewName(name + ".")
	if err != nil {
		return nil, false, err
	}
	id := uint16(rand.Uint32()) //nolint:gosec // DNS query id
	msg := dnsmessage.Message{Header: dnsmessage.Header{ID: id, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: qname, Type: dnsmessage.Type(257), Class: dnsmessage.ClassINET}}}
	pkt, err := msg.Pack()
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var dl net.Dialer
	conn, err := dl.DialContext(ctx, "udp", d.Servers[rand.IntN(len(d.Servers))]) //nolint:gosec // picking a resolver
	if err != nil {
		return nil, false, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if _, err := conn.Write(pkt); err != nil {
		return nil, false, err
	}
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		return nil, false, err
	}
	var p dnsmessage.Parser
	h, err := p.Start(buf[:n])
	if err != nil || h.ID != id {
		return nil, false, errors.New("bad DNS answer")
	}
	if err := p.SkipAllQuestions(); err != nil {
		return nil, false, err
	}
	var vals []string
	found := false
	for {
		rh, err := p.AnswerHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			break
		}
		if err != nil {
			return nil, false, err
		}
		if rh.Type != dnsmessage.Type(257) {
			if err := p.SkipAnswer(); err != nil {
				return nil, false, err
			}
			continue
		}
		r, err := p.UnknownResource()
		if err != nil {
			return nil, false, err
		}
		found = true
		// flags(1) taglen(1) tag value
		if b := r.Data; len(b) >= 2 && len(b) >= 2+int(b[1]) {
			tag := strings.ToLower(string(b[2 : 2+int(b[1])]))
			if tag == "issue" {
				vals = append(vals, strings.ToLower(strings.TrimSpace(strings.SplitN(string(b[2+int(b[1]):]), ";", 2)[0])))
			}
		}
	}
	return vals, found, nil
}

func notFound(err error) bool {
	var de *net.DNSError
	return errors.As(err, &de) && de.IsNotFound
}

// ---------- the check ----------

// Expect is where a connected domain must point.
type Expect struct {
	IPv4        []string
	IPv6        []string
	CNAMETarget string // shops.sooquna.store
}

// Found is what DNS answered (the wizard shows it next to what's expected).
type Found struct {
	A     []string `json:"a"`
	AAAA  []string `json:"aaaa"`
	CNAME string   `json:"cname,omitempty"`
	TXT   bool     `json:"txt_ok"`
	CAA   []string `json:"caa,omitempty"`
}

// Result of one check. Status is a dns_status value.
type Result struct {
	Status  string `json:"status"` // ok | pending | misconfigured | proxied
	Found   Found  `json:"found"`
	Problem string `json:"problem,omitempty"`
}

// Cloudflare's proxy ranges: an orange-clouded record hides our ingress.
var cloudflare = func() []netip.Prefix {
	ranges := []string{"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18", "108.162.192.0/18",
		"190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14",
		"172.64.0.0/13", "131.0.72.0/22", "2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32",
		"2a06:98c0::/29", "2c0f:f248::/32"}
	out := make([]netip.Prefix, 0, len(ranges))
	for _, s := range ranges {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

func proxied(ip netip.Addr) bool {
	return slices.ContainsFunc(cloudflare, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// IsApex: the registrable domain itself (example.com, example.com.qa),
// which needs A records; anything below it uses a CNAME.
func IsApex(host string) bool {
	apex, err := publicsuffix.EffectiveTLDPlusOne(host)
	return err == nil && apex == host
}

// Check looks up a host and says whether it points at us (A/AAAA at the
// ingress, or a CNAME chain ending at the target), whether the ownership
// TXT record is there when needed, and whether CAA lets Let's Encrypt issue.
func Check(ctx context.Context, dns DNS, host string, exp Expect, token string, needTXT bool) Result {
	var res Result
	cname, err := dns.LookupCNAME(ctx, host)
	if err == nil && cname != "" && cname != host {
		res.Found.CNAME = cname
	}
	ips, err := dns.LookupIP(ctx, host)
	if err != nil {
		return Result{Status: "pending", Problem: "We couldn't look up this domain yet: " + err.Error()}
	}
	pointing := res.Found.CNAME != "" && exp.CNAMETarget != "" && res.Found.CNAME == exp.CNAMETarget
	allProxied := len(ips) > 0
	for _, ip := range ips {
		if ip.Is4() {
			res.Found.A = append(res.Found.A, ip.String())
		} else {
			res.Found.AAAA = append(res.Found.AAAA, ip.String())
		}
		if slices.Contains(exp.IPv4, ip.String()) || slices.Contains(exp.IPv6, ip.String()) {
			pointing = true
		}
		if !proxied(ip) {
			allProxied = false
		}
	}
	if needTXT {
		txt, _ := dns.LookupTXT(ctx, "_sooquna-challenge."+host)
		res.Found.TXT = slices.Contains(txt, token)
	}
	caa, err := dns.LookupCAA(ctx, host)
	if err == nil {
		res.Found.CAA = caa
	}
	caaOK := err != nil || caa == nil || slices.ContainsFunc(caa, func(v string) bool { return v == "letsencrypt.org" })

	switch {
	case len(ips) == 0 && res.Found.CNAME == "":
		res.Status, res.Problem = "pending", "No DNS records found yet. Changes can take up to 48 hours to spread."
	case !pointing && allProxied:
		res.Status, res.Problem = "proxied", "The domain goes through Cloudflare's proxy. Set the record to “DNS only” (grey cloud) in Cloudflare."
	case !pointing:
		res.Status, res.Problem = "misconfigured", "The domain points somewhere else. Update the records below."
	case needTXT && !res.Found.TXT:
		res.Status, res.Problem = "misconfigured", "This domain is connected to another store. Add the TXT record below to prove you own it."
	case !caaOK:
		res.Status, res.Problem = "misconfigured", "The domain's CAA records don't allow Let's Encrypt to issue its certificate. Add “0 issue \"letsencrypt.org\"”."
	default:
		res.Status = "ok"
	}
	return res
}

// withDNSPort adds ":53" to servers given without a port ("1.1.1.1",
// "2606:4700:4700::1111").
func withDNSPort(servers []string) []string {
	out := make([]string, 0, len(servers))
	for _, s := range servers {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(s); err != nil {
			s = net.JoinHostPort(strings.Trim(s, "[]"), "53")
		}
		out = append(out, s)
	}
	return out
}
