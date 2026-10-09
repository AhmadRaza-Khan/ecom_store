package adminapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/domains"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// netDNS is a fake internet: tests set where hosts point.
type netDNS struct {
	mu  sync.Mutex
	ip  map[string][]string
	txt map[string][]string
}

func (f *netDNS) set(host string, ips ...string) { f.mu.Lock(); f.ip[host] = ips; f.mu.Unlock() }
func (f *netDNS) LookupIP(_ context.Context, h string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []netip.Addr
	for _, s := range f.ip[h] {
		out = append(out, netip.MustParseAddr(s))
	}
	return out, nil
}
func (f *netDNS) LookupCNAME(_ context.Context, h string) (string, error) { return h, nil }
func (f *netDNS) LookupTXT(_ context.Context, n string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.txt[n], nil
}
func (f *netDNS) LookupCAA(context.Context, string) ([]string, error) { return nil, nil }

type certs struct{}

func (certs) Add(context.Context, string) error { return nil }
func (certs) Status(context.Context, string) (domains.CertStatus, error) {
	return domains.CertStatus{Valid: true, ExpiresAt: time.Now().Add(80 * 24 * time.Hour)}, nil
}
func (certs) Remove(context.Context, string) error { return nil }

func (e *env) domainSetup() *netDNS {
	e.t.Helper()
	e.openStore()
	_, err := e.owner.Exec(context.Background(), `INSERT INTO domains_index (hostname, store_id, is_primary) VALUES ('shop.sooquna.test', $1, true)`, e.storeID)
	require.NoError(e.t, err)
	dns := &netDNS{ip: map[string][]string{}, txt: map[string][]string{}}
	e.svc.Domains.SetDNS(dns)
	e.svc.Domains.SetProvisioner(certs{})
	return dns
}

func (e *env) domainsByHost() map[string]map[string]any {
	e.t.Helper()
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/domains"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	m := map[string]map[string]any{}
	for _, d := range out["data"].([]any) {
		m[d.(map[string]any)["hostname"].(string)] = d.(map[string]any)
	}
	return m
}

// at requests path on another host (status and headers; body closed).
func (s *shopper) at(host, path string) shopRes {
	s.t.Helper()
	req := httptest.NewRequestWithContext(s.t.Context(), http.MethodGet, "https://"+host+path, nil)
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, req)
	res := rec.Result()
	defer res.Body.Close()
	return shopRes{StatusCode: res.StatusCode, Header: res.Header}
}

func TestDomainConnectVerifyAndPrimary(t *testing.T) {
	e := newEnv(t)
	dns := e.domainSetup()
	ctx := context.Background()

	list := e.domainsByHost()
	require.Contains(t, list, "shop.sooquna.test")
	assert.Equal(t, "platform", list["shop.sooquna.test"]["kind"])
	assert.Equal(t, true, list["shop.sooquna.test"]["is_primary"])
	assert.Equal(t, "connected", list["shop.sooquna.test"]["status"])

	// Bad input.
	for host, code := range map[string]string{"not a domain": "invalid", "x.sooquna.test": "platform", "paypal-secure.com": "blocked"} {
		status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/domains"), map[string]any{"hostname": host})
		assert.Equal(t, http.StatusUnprocessableEntity, status, host)
		assert.Contains(t, out["errors"].([]any)[0].(map[string]any)["code"], code, host)
	}

	// Connecting the apex adds www too; IDNs are stored as punycode.
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/domains"), map[string]any{"hostname": "https://Noor-Shop.com/"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	require.Len(t, out["data"], 2)
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/domains"), map[string]any{"hostname": "noor-shop.com"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "already connected")
	list = e.domainsByHost()
	apex, www := list["noor-shop.com"], list["www.noor-shop.com"]
	require.NotNil(t, apex)
	require.NotNil(t, www)
	assert.Equal(t, "pending", apex["status"])

	status, ins := e.do(plain(e.ownerID), http.MethodGet, e.store("/domains/"+apex["id"].(string)+"/dns-instructions"), nil)
	require.Equal(t, http.StatusOK, status)
	recs := ins["records"].([]any)
	assert.Equal(t, map[string]any{"type": "A", "name": "@", "host": "noor-shop.com", "value": "203.0.113.10", "current": "", "ok": false}, recs[0])
	_, insW := e.do(plain(e.ownerID), http.MethodGet, e.store("/domains/"+www["id"].(string)+"/dns-instructions"), nil)
	assert.Equal(t, "CNAME", insW["records"].([]any)[0].(map[string]any)["type"])
	assert.Equal(t, "www", insW["records"].([]any)[0].(map[string]any)["name"])
	assert.Equal(t, "shops.sooquna.test", insW["records"].([]any)[0].(map[string]any)["value"])

	// No certificate for a host that isn't connected.
	served, err := domains.Served(ctx, e.tdb.Pool(), "noor-shop.com")
	require.NoError(t, err)
	assert.False(t, served, "the ask endpoint denies unverified hosts")
	status, _ = e.do(plain(e.ownerID), http.MethodPatch, e.store("/domains/"+apex["id"].(string)), map[string]any{"version": apex["version"], "is_primary": true})
	assert.Equal(t, http.StatusConflict, status, "only connected domains can be primary")

	// Wrong DNS, then right DNS.
	dns.set("noor-shop.com", "198.51.100.7")
	status, v := e.do(plain(e.ownerID), http.MethodPost, e.store("/domains/"+apex["id"].(string)+"/verify"), nil)
	require.Equal(t, http.StatusOK, status, "%v", v)
	assert.Equal(t, "misconfigured", v["domain"].(map[string]any)["status"])
	assert.Equal(t, "198.51.100.7", v["instructions"].(map[string]any)["records"].([]any)[0].(map[string]any)["current"])
	dns.set("noor-shop.com", "203.0.113.10")
	dns.set("www.noor-shop.com", "203.0.113.10")
	time.Sleep(5 * time.Second) // "Verify now" is limited to once per 5 s
	status, v = e.do(plain(e.ownerID), http.MethodPost, e.store("/domains/"+apex["id"].(string)+"/verify"), nil)
	require.Equal(t, http.StatusOK, status, "%v", v)
	assert.Equal(t, "ssl_pending", v["domain"].(map[string]any)["status"])
	_, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/domains/"+www["id"].(string)+"/verify"), nil)
	served, _ = domains.Served(ctx, e.tdb.Pool(), "noor-shop.com")
	assert.True(t, served)
	for _, id := range []string{apex["id"].(string), www["id"].(string)} {
		ok, err := e.svc.Domains.Warmup(ctx, e.storeID, uuid.MustParse(id))
		require.NoError(t, err)
		assert.True(t, ok)
	}
	list = e.domainsByHost()
	assert.Equal(t, "connected", list["noor-shop.com"]["status"])
	assert.Equal(t, "connected", list["www.noor-shop.com"]["status"])
	var notes int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM admin_notifications WHERE store_id = $1 AND type = 'domain_connected'`, e.storeID).Scan(&notes))
	assert.Equal(t, 2, notes)

	// Primary: everything else 301s there, path and query kept.
	apex = list["noor-shop.com"]
	status, out = e.do(plain(e.ownerID), http.MethodPatch, e.store("/domains/"+apex["id"].(string)), map[string]any{"version": apex["version"], "is_primary": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	s := e.storefront()
	for _, h := range []string{"www.noor-shop.com", "shop.sooquna.test"} {
		res := s.at(h, "/collections/all?page=2")
		assert.Equal(t, http.StatusMovedPermanently, res.StatusCode, h)
		assert.Equal(t, "https://noor-shop.com/collections/all?page=2", res.Header.Get("Location"), h)
	}
	assert.Equal(t, http.StatusOK, s.at("noor-shop.com", "/").StatusCode)

	// "Don't redirect": www serves the store as it is.
	www = e.domainsByHost()["www.noor-shop.com"]
	status, _ = e.do(plain(e.ownerID), http.MethodPatch, e.store("/domains/"+www["id"].(string)), map[string]any{"version": www["version"], "redirect_to_primary": false})
	require.Equal(t, http.StatusOK, status)
	s = e.storefront()
	assert.Equal(t, http.StatusOK, s.at("www.noor-shop.com", "/").StatusCode)

	// The primary can't be removed; others can.
	status, _ = e.do(plain(e.ownerID), http.MethodDelete, e.store("/domains/"+apex["id"].(string)), nil)
	assert.Equal(t, http.StatusConflict, status)
	status, _ = e.do(plain(e.ownerID), http.MethodDelete, e.store("/domains/"+list["shop.sooquna.test"]["id"].(string)), nil)
	assert.Equal(t, http.StatusConflict, status, "the store's own address stays")
	status, _ = e.do(plain(e.ownerID), http.MethodDelete, e.store("/domains/"+www["id"].(string)), nil)
	assert.Equal(t, http.StatusNoContent, status)
	served, _ = domains.Served(ctx, e.tdb.Pool(), "www.noor-shop.com")
	assert.False(t, served)

	// DNS leaves: misconfigured now, disconnected after 7 days; the
	// primary falls back to the store's own address.
	dns.set("noor-shop.com", "198.51.100.7")
	require.NoError(t, e.svc.Domains.Monitor(ctx))
	assert.Equal(t, "misconfigured", e.domainsByHost()["noor-shop.com"]["status"])
	_, err = e.owner.Exec(ctx, `UPDATE domains SET misconfigured_since = now() - interval '8 days' WHERE hostname = 'noor-shop.com'`)
	require.NoError(t, err)
	require.NoError(t, e.svc.Domains.Monitor(ctx))
	list = e.domainsByHost()
	assert.Equal(t, "disconnected", list["noor-shop.com"]["status"])
	assert.Equal(t, true, list["shop.sooquna.test"]["is_primary"])
	served, _ = domains.Served(ctx, e.tdb.Pool(), "noor-shop.com")
	assert.False(t, served)
	assert.Positive(t, e.auditCount("domain.verified"))
}

func TestDomainOwnershipProof(t *testing.T) {
	e := newEnv(t)
	dns := e.domainSetup()
	ctx := context.Background()
	other := ids.New()
	_, err := e.owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency) VALUES ($1, 'other', 'Other', 'active', 'QA', 'QAR')`, other)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO domains_index (hostname, store_id) VALUES ('shop.example.qa', $1)`, other)
	require.NoError(t, err)

	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/domains"), map[string]any{"hostname": "shop.example.qa"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	d := out["data"].([]any)[0].(map[string]any)
	assert.Equal(t, true, d["needs_txt"])
	_, ins := e.do(plain(e.ownerID), http.MethodGet, e.store("/domains/"+d["id"].(string)+"/dns-instructions"), nil)
	recs := ins["records"].([]any)
	txt := recs[len(recs)-1].(map[string]any)
	assert.Equal(t, "TXT", txt["type"])
	assert.Equal(t, "_sooquna-challenge.shop", txt["name"])

	// Pointing isn't enough while another store has it.
	dns.set("shop.example.qa", "203.0.113.10")
	_, v := e.do(plain(e.ownerID), http.MethodPost, e.store("/domains/"+d["id"].(string)+"/verify"), nil)
	assert.Equal(t, "misconfigured", v["domain"].(map[string]any)["status"])
	var owner uuid.UUID
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT store_id FROM domains_index WHERE hostname = 'shop.example.qa'`).Scan(&owner))
	assert.Equal(t, other, owner)

	dns.mu.Lock()
	dns.txt["_sooquna-challenge.shop.example.qa"] = []string{txt["value"].(string)}
	dns.mu.Unlock()
	time.Sleep(5 * time.Second)
	status, v = e.do(plain(e.ownerID), http.MethodPost, e.store("/domains/"+d["id"].(string)+"/verify"), nil)
	require.Equal(t, http.StatusOK, status, "%v", v)
	assert.Equal(t, "ssl_pending", v["domain"].(map[string]any)["status"])
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT store_id FROM domains_index WHERE hostname = 'shop.example.qa'`).Scan(&owner))
	assert.Equal(t, e.storeID, owner, "the domain moved to the store that proved ownership")
}

func TestStoreHandleRename(t *testing.T) {
	e := newEnv(t)
	e.domainSetup()
	ctx := context.Background()
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/domains/handle"), map[string]any{"handle": "admin"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/domains/handle"), map[string]any{"handle": "noor"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "noor.sooquna.test", out["hostname"])
	assert.Equal(t, true, out["is_primary"])
	list := e.domainsByHost()
	assert.Equal(t, "redirect_only", list["shop.sooquna.test"]["status"])

	// The old address redirects (path kept) and stays reserved.
	s := e.storefront()
	res := s.at("shop.sooquna.test", "/products/x?y=1")
	assert.Equal(t, http.StatusMovedPermanently, res.StatusCode)
	assert.Equal(t, "https://noor.sooquna.test/products/x?y=1", res.Header.Get("Location"))
	var reserved bool
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT expires_at > now() + interval '89 days' FROM domains_index WHERE hostname = 'shop.sooquna.test'`).Scan(&reserved))
	assert.True(t, reserved)

	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/domains/handle"), map[string]any{"handle": "noor2"})
	assert.Equal(t, http.StatusConflict, status, "once per 30 days")
	assert.Equal(t, 1, e.auditCount("store.handle_changed"))
}
