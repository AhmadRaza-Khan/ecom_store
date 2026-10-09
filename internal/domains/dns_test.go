package domains

import (
	"context"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
)

type fakeDNS struct {
	ip    map[string][]string
	cname map[string]string
	txt   map[string][]string
	caa   map[string][]string
}

func (f fakeDNS) LookupIP(_ context.Context, h string) ([]netip.Addr, error) {
	var out []netip.Addr
	for _, s := range f.ip[h] {
		out = append(out, netip.MustParseAddr(s))
	}
	return out, nil
}
func (f fakeDNS) LookupCNAME(_ context.Context, h string) (string, error) {
	if c, ok := f.cname[h]; ok {
		return c, nil
	}
	return h, nil
}
func (f fakeDNS) LookupTXT(_ context.Context, n string) ([]string, error) { return f.txt[n], nil }
func (f fakeDNS) LookupCAA(_ context.Context, h string) ([]string, error) { return f.caa[h], nil }

func TestCheck(t *testing.T) {
	exp := Expect{IPv4: []string{"203.0.113.10"}, CNAMETarget: "shops.sooquna.store"}
	ctx := context.Background()
	cases := []struct {
		name    string
		dns     fakeDNS
		host    string
		needTXT bool
		want    string
	}{
		{"no records", fakeDNS{}, "example.com", false, "pending"},
		{"apex A ok", fakeDNS{ip: map[string][]string{"example.com": {"203.0.113.10"}}}, "example.com", false, "ok"},
		{"www CNAME ok", fakeDNS{cname: map[string]string{"www.example.com": "shops.sooquna.store"},
			ip: map[string][]string{"www.example.com": {"203.0.113.10"}}}, "www.example.com", false, "ok"},
		{"elsewhere", fakeDNS{ip: map[string][]string{"example.com": {"198.51.100.7"}}}, "example.com", false, "misconfigured"},
		{"cloudflare proxied", fakeDNS{ip: map[string][]string{"example.com": {"104.21.4.5", "172.67.1.2"}}}, "example.com", false, "proxied"},
		{"txt missing", fakeDNS{ip: map[string][]string{"example.com": {"203.0.113.10"}}}, "example.com", true, "misconfigured"},
		{"txt present", fakeDNS{ip: map[string][]string{"example.com": {"203.0.113.10"}},
			txt: map[string][]string{"_sooquna-challenge.example.com": {"tok"}}}, "example.com", true, "ok"},
		{"caa blocks LE", fakeDNS{ip: map[string][]string{"example.com": {"203.0.113.10"}},
			caa: map[string][]string{"example.com": {"digicert.com"}}}, "example.com", false, "misconfigured"},
		{"caa allows LE", fakeDNS{ip: map[string][]string{"example.com": {"203.0.113.10"}},
			caa: map[string][]string{"example.com": {"letsencrypt.org"}}}, "example.com", false, "ok"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Check(ctx, c.dns, c.host, exp, "tok", c.needTXT)
			assert.Equal(t, c.want, r.Status, r.Problem)
		})
	}
}

func TestApexAndBlocklist(t *testing.T) {
	assert.True(t, IsApex("example.com"))
	assert.True(t, IsApex("example.com.qa"))
	assert.False(t, IsApex("www.example.com.qa"))
	assert.True(t, blockedHost("paypal-login.example"))
	assert.True(t, blockedHost("secure.qnb.shop"))
	assert.False(t, blockedHost("bankside-bakery.com"))
}
