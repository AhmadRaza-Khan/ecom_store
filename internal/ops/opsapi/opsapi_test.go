package opsapi

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/adminapi"
	"github.com/sooquna/sooquna/internal/app"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/ops/pki"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/shell"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
	"github.com/sooquna/sooquna/internal/testutil/valkeytest"
)

type env struct {
	t        *testing.T
	s        *Service
	srv      *httptest.Server
	plat     *pgxpool.Pool
	owner    *pgx.Conn
	resolver *tenancy.Resolver
	ca       *pki.CA
	storeID  uuid.UUID
	merchant uuid.UUID
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	tdb := pgtest.New(t)
	appPool, err := db.Connect(ctx, tdb.AppURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(appPool.Close)
	plat, err := db.Connect(ctx, tdb.PlatformURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(plat.Close)
	owner, err := pgx.Connect(ctx, tdb.OwnerURL)
	require.NoError(t, err)
	t.Cleanup(func() { owner.Close(ctx) })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rc := valkeytest.New(t)
	jc, err := jobs.NewInsertClient(appPool, log)
	require.NoError(t, err)
	kr, err := crypto.ParseKeyring(crypto.GenerateKeyringSpec("t"))
	require.NoError(t, err)
	ids, err := identity.New(identity.Config{AccountsURL: "https://accounts.sooquna.test", Argon2: identity.FastArgon2,
		WebAuthnRPID: "sooquna.test", WebAuthnOrigins: []string{"https://accounts.sooquna.test"}},
		identity.Deps{DB: db.NewPlatformDB(plat), Cache: rc, Jobs: jc, Audit: &audit.Memory{}, Keyring: kr, Log: log})
	require.NoError(t, err)
	resolver := tenancy.NewResolver(appPool, rc, log)
	tenant := db.NewTenantDB(appPool)
	svc := app.Build(app.Config{AdminURL: "https://admin.sooquna.test", StorefrontDomain: "sooquna.test"}, app.Deps{
		Platform: plat, Tenant: tenant, Cache: rc, Jobs: jc, Identity: ids, Resolver: resolver,
		Storage: storage.New(storage.Config{Endpoint: "http://127.0.0.1:1", PublicBaseURL: "http://cdn"}), Argon2: identity.FastArgon2, Keyring: kr, Log: log})
	deps := adminapi.ServiceDeps(svc)
	deps.Authenticate, deps.Stores, deps.Identity = PrincipalAuth, resolver, ids
	deps.Shell = shell.NewService(tenant, rc, svc.Authz, log)
	deps.Registry, deps.IPSource, deps.Log = authz.NewRegistry(), httpx.IPFromRemoteAddr, log

	ca, caKey, err := pki.NewCA("test ops CA")
	require.NoError(t, err)
	crt, key, err := ca.ServerCert()
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, pki.WriteFiles(dir, map[string][]byte{"ca.crt": ca.PEM, "ca.key": caKey, "server.crt": crt, "server.key": key}))

	s, err := New(Config{Listen: "127.0.0.1:0", TLSDir: dir, RPID: "ops.sooquna.internal", RPOrigin: "https://ops.sooquna.internal",
		AuditLog: filepath.Join(dir, "audit.jsonl"), ExportDir: filepath.Join(dir, "exports"), SessionTTL: 8 * time.Hour, IdleTTL: 30 * time.Minute,
		ReauthTTL: 2 * time.Minute, ImpersonationTTL: 30 * time.Minute, StoreRetention: 90 * 24 * time.Hour},
		Deps{Platform: plat, Tenant: tenant, Cache: rc, Jobs: jc, Stores: resolver, Services: svc, Identity: ids,
			Hasher: identity.NewHasher(identity.FastArgon2), CA: ca, Log: log, Admin: adminapi.NewRouter(deps)})
	require.NoError(t, err)
	tlsCfg, err := s.TLSConfig(context.Background())
	require.NoError(t, err)
	srv := httptest.NewUnstartedServer(s.Handler())
	srv.TLS = tlsCfg
	srv.StartTLS()
	t.Cleanup(srv.Close)

	e := &env{t: t, s: s, srv: srv, plat: plat, owner: owner, resolver: resolver, ca: ca}
	// A merchant store to act on.
	res, err := ids.Signup(ctx, identity.SignupInput{Email: "merchant@example.com", Password: "a long merchant password 1", Name: "Merchant"},
		identity.Client{})
	require.NoError(t, err)
	e.merchant, e.storeID = res.User.ID, uuid.New()
	_, err = owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency) VALUES ($1, 'mystore', 'My Store', 'active', 'QA', 'QAR')`, e.storeID)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO store_members (store_id, user_id, kind) VALUES ($1, $2, 'owner')`, e.storeID, e.merchant)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO store_settings (store_id) VALUES ($1)`, e.storeID)
	require.NoError(t, err)
	require.NoError(t, pgx.BeginFunc(ctx, plat, func(tx pgx.Tx) error {
		return svc.Billing.StartSubscription(ctx, tx, e.storeID, "grow", false)
	}))
	return e
}

// device is an operator's enrolled machine with its security key.
type device struct {
	e      *env
	client *http.Client
	token  string
	auth   virtualwebauthn.Authenticator
	cred   virtualwebauthn.Credential
	userID uuid.UUID
	id     uuid.UUID
}

var rp = virtualwebauthn.RelyingParty{Name: "Sooquna ops", ID: "ops.sooquna.internal", Origin: "https://ops.sooquna.internal"}

func newCSR(t *testing.T) (*ecdsa.PrivateKey, string) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "ops device"}}, key)
	require.NoError(t, err)
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}

func (e *env) clientWith(certPEM string, key *ecdsa.PrivateKey) *http.Client {
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: e.ca.Pool(), MinVersion: tls.VersionTLS13, ServerName: "localhost"}}
	if certPEM != "" {
		keyDER, err := x509.MarshalECPrivateKey(key)
		require.NoError(e.t, err)
		pair, err := tls.X509KeyPair([]byte(certPEM), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
		require.NoError(e.t, err)
		tr.TLSClientConfig.Certificates = []tls.Certificate{pair}
	}
	return &http.Client{Transport: tr, Timeout: 30 * time.Second}
}

// operator creates an operator, enrolls a device for them, registers a
// security key with the setup code, and signs in.
func (e *env) operator(email, role string) *device {
	e.t.Helper()
	d, code := e.enroll(email, role)
	require.Equal(e.t, http.StatusNoContent, d.register(code, false))
	d.login()
	return d
}

// enroll creates an operator with an approved device; it returns the device
// and the setup code for registering a key.
func (e *env) enroll(email, role string) (*device, string) {
	e.t.Helper()
	ctx := context.Background()
	key, csr := newCSR(e.t)
	var userID, devID uuid.UUID
	var code, cert string
	require.NoError(e.t, pgx.BeginFunc(ctx, e.plat, func(tx pgx.Tx) error {
		var err error
		if userID, code, err = CreateOperator(ctx, tx, email, strings.Split(email, "@")[0]+" Ops", role, nil); err != nil {
			return err
		}
		if devID, _, err = RequestDevice(ctx, tx, userID, "Laptop", "linux", csr); err != nil {
			return err
		}
		cert, err = e.s.ApproveDevice(ctx, tx, devID, nil)
		return err
	}))
	d := &device{e: e, client: e.clientWith(cert, key), userID: userID, id: devID,
		auth: virtualwebauthn.NewAuthenticator(), cred: virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)}
	d.auth.AddCredential(d.cred)
	return d, code
}

// register registers the device's key with the setup code (software: the
// desktop app's software key) and returns the status.
func (d *device) register(code string, software bool) int {
	status, begin := d.call(http.MethodPost, "/v1/auth/register/begin", map[string]any{"code": code}, nil)
	require.Equal(d.e.t, http.StatusOK, status, "%v", begin)
	raw, _ := json.Marshal(begin["options"])
	attOpts, err := virtualwebauthn.ParseAttestationOptions(string(raw))
	require.NoError(d.e.t, err)
	att := virtualwebauthn.CreateAttestationResponse(rp, d.auth, d.cred, *attOpts)
	status, _ = d.call(http.MethodPost, "/v1/auth/register/finish", map[string]any{"ceremony": begin["ceremony"], "code": code,
		"name": "", "software": software, "attestation": json.RawMessage(att)}, nil)
	return status
}

// Software keys (interim, OPS_ALLOW_SOFTWARE_KEYS): refused unless allowed,
// and unusable again as soon as they're turned off.
func TestSoftwareKeys(t *testing.T) {
	e := newEnv(t)
	d, code := e.enroll("ahmad@sooquna.com", "superadmin")
	assert.Equal(t, http.StatusForbidden, d.register(code, true), "off by default")

	e.s.cfg.AllowSoftwareKeys = true
	require.Equal(t, http.StatusNoContent, d.register(code, true))
	var kind string
	require.NoError(t, e.plat.QueryRow(context.Background(), `SELECT kind FROM ops_webauthn_credentials WHERE ops_user_id = $1`, d.userID).Scan(&kind))
	assert.Equal(t, "software", kind)
	d.login()
	status, _ := d.call(http.MethodGet, "/v1/me", nil, nil)
	require.Equal(t, http.StatusOK, status)

	// Hardware keys required again: the software key no longer signs in, and
	// the device asks for a key to be registered.
	e.s.cfg.AllowSoftwareKeys = false
	status, out := d.call(http.MethodPost, "/v1/auth/login/begin", nil, nil)
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	status, dev := d.call(http.MethodGet, "/v1/device", nil, nil)
	require.Equal(t, http.StatusOK, status, "%v", dev)
	assert.Equal(t, false, dev["has_security_key"])
}

func (d *device) assertion(options any) json.RawMessage {
	raw, _ := json.Marshal(options)
	opts, err := virtualwebauthn.ParseAssertionOptions(string(raw))
	require.NoError(d.e.t, err)
	return json.RawMessage(virtualwebauthn.CreateAssertionResponse(rp, d.auth, d.cred, *opts))
}

func (d *device) login() {
	status, begin := d.call(http.MethodPost, "/v1/auth/login/begin", nil, nil)
	require.Equal(d.e.t, http.StatusOK, status, "%v", begin)
	status, out := d.call(http.MethodPost, "/v1/auth/login/finish", map[string]any{"ceremony": begin["ceremony"], "assertion": d.assertion(begin["options"])}, nil)
	require.Equal(d.e.t, http.StatusOK, status, "%v", out)
	d.token = out["token"].(string)
}

// reauth touches the key for one action and returns the single-use token.
func (d *device) reauth(action string) string {
	status, begin := d.call(http.MethodPost, "/v1/auth/reauth/begin", map[string]any{"action": action}, nil)
	require.Equal(d.e.t, http.StatusOK, status, "%v", begin)
	status, out := d.call(http.MethodPost, "/v1/auth/reauth/finish", map[string]any{"ceremony": begin["ceremony"], "assertion": d.assertion(begin["options"])}, nil)
	require.Equal(d.e.t, http.StatusOK, status, "%v", out)
	return out["token"].(string)
}

func (d *device) call(method, path string, body any, hdr map[string]string) (int, map[string]any) {
	d.e.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(d.e.t.Context(), method, d.e.srv.URL+path, rd)
	require.NoError(d.e.t, err)
	req.Header.Set("Content-Type", "application/json")
	if d.token != "" {
		req.Header.Set("Authorization", "Bearer "+d.token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := d.client.Do(req)
	require.NoError(d.e.t, err)
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

func (e *env) auditRows(action string) int {
	var n int
	require.NoError(e.t, e.plat.QueryRow(context.Background(), `SELECT count(*) FROM ops_audit_events WHERE action = $1`, action).Scan(&n))
	return n
}

func TestLoopbackOnly(t *testing.T) {
	for addr, ok := range map[string]bool{"127.0.0.1:7443": true, "[::1]:7443": true, "0.0.0.0:7443": false, ":7443": false,
		"10.0.0.5:7443": false, "203.0.113.4:7443": false, "localhost:7443": false} {
		err := Config{Listen: addr}.CheckLoopback()
		assert.Equal(t, ok, err == nil, "%s: %v", addr, err)
	}
	_, err := New(Config{Listen: "0.0.0.0:7443"}, Deps{})
	assert.Error(t, err, "ops-api refuses to be built on a public address")
}

// mTLS: no certificate, a certificate from another CA, an un-enrolled or a
// revoked device all fail in the handshake (no HTTP response at all).
func TestHandshakeRejects(t *testing.T) {
	e := newEnv(t)
	op := e.operator("ahmad@sooquna.com", "superadmin")
	status, _ := op.call(http.MethodGet, "/v1/me", nil, nil)
	require.Equal(t, http.StatusOK, status)

	handshake := func(c *http.Client) error {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+"/v1/device", nil)
		res, err := c.Do(req)
		if err == nil {
			res.Body.Close()
		}
		return err
	}
	assert.Error(t, handshake(e.clientWith("", nil)), "no client certificate")

	other, otherKey, err := pki.NewCA("someone else")
	require.NoError(t, err)
	_ = otherKey
	key, csr := newCSR(t)
	parsed, err := pki.ParseCSR([]byte(csr))
	require.NoError(t, err)
	foreign, _, _, err := other.SignClient(parsed, uuid.NewString(), time.Now())
	require.NoError(t, err)
	assert.Error(t, handshake(e.clientWith(string(foreign), key)), "certificate from another CA")

	// Signed by our CA, but never enrolled (no active device row).
	stray, _, _, err := e.ca.SignClient(parsed, uuid.NewString(), time.Now())
	require.NoError(t, err)
	assert.Error(t, handshake(e.clientWith(string(stray), key)), "un-enrolled device, even with a valid certificate")

	// Revoked: refused at the next handshake (cache cleared here; 15 s in production).
	_, err = e.plat.Exec(context.Background(), `UPDATE ops_devices SET status = 'revoked' WHERE id = $1`, op.id)
	require.NoError(t, err)
	e.s.forgetDevices()
	op.client.CloseIdleConnections()
	assert.Error(t, handshake(op.client), "revoked device")
}

func TestSessionsAndAudit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	op := e.operator("ahmad@sooquna.com", "superadmin")
	other := e.operator("mona@sooquna.com", "support")

	status, me := op.call(http.MethodGet, "/v1/me", nil, nil)
	require.Equal(t, http.StatusOK, status, "%v", me)
	assert.Equal(t, "superadmin", me["operator"].(map[string]any)["role"])

	// A session token only works on the device that created it.
	stolen := *other
	stolen.token = op.token
	status, out := stolen.call(http.MethodGet, "/v1/me", nil, nil)
	assert.Equal(t, http.StatusUnauthorized, status, "%v", out)
	noToken := *op
	noToken.token = ""
	status, _ = noToken.call(http.MethodGet, "/v1/stores", nil, nil)
	assert.Equal(t, http.StatusUnauthorized, status)

	// Every request is audited, with operator and device.
	status, _ = op.call(http.MethodGet, "/v1/stores?q=mystore", nil, nil)
	require.Equal(t, http.StatusOK, status)
	var userID, deviceID *uuid.UUID
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT ops_user_id, device_id FROM ops_audit_events WHERE action = 'stores.search' ORDER BY seq DESC LIMIT 1`).
		Scan(&userID, &deviceID))
	assert.Equal(t, op.userID, *userID)
	assert.Equal(t, op.id, *deviceID)
	assert.Positive(t, e.auditRows("auth.login"))

	// Append-only: no app role can change it, not even the owner without
	// disabling the trigger -- and then the hash chain shows it.
	_, err := e.plat.Exec(ctx, `UPDATE ops_audit_events SET reason = 'x'`)
	assert.Error(t, err, "platform role")
	_, err = e.plat.Exec(ctx, `DELETE FROM ops_audit_events`)
	assert.Error(t, err)
	_, err = e.owner.Exec(ctx, `UPDATE ops_audit_events SET reason = 'x'`)
	assert.Error(t, err, "owner: trigger")
	status, v := op.call(http.MethodGet, "/v1/audit/verify", nil, nil)
	require.Equal(t, http.StatusOK, status, "%v", v)
	assert.Equal(t, true, v["intact"])
	_, err = e.owner.Exec(ctx, `ALTER TABLE ops_audit_events DISABLE TRIGGER ops_audit_no_update`)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `UPDATE ops_audit_events SET reason = 'tampered' WHERE seq = 3`)
	require.NoError(t, err)
	status, v = op.call(http.MethodGet, "/v1/audit/verify", nil, nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, false, v["intact"])
	assert.Equal(t, float64(3), v["first_broken_seq"])
}

// Destructive actions need a fresh touch bound to the action; freezing
// takes effect on the storefront at once (cache epoch bump).
func TestReauthAndFreeze(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	op := e.operator("ahmad@sooquna.com", "superadmin")
	support := e.operator("mona@sooquna.com", "support")
	path := "/v1/stores/" + e.storeID.String() + "/freeze"
	body := map[string]any{"reason": "Phishing report from bank partner"}

	// Warm the store cache: the freeze must not wait for it to expire.
	sc, err := e.resolver.ByID(ctx, e.storeID)
	require.NoError(t, err)
	require.Equal(t, tenancy.StorefrontOpen, sc.StorefrontMode())

	status, out := op.call(http.MethodPost, path, body, nil)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "ops_reauth_required", out["code"])
	status, out = op.call(http.MethodPost, path, map[string]any{"reason": "short"}, map[string]string{"X-Ops-Reauth": op.reauth(ReauthAction("stores.freeze", e.storeID.String()))})
	assert.Equal(t, "reason_required", out["code"], "%d", status)
	wrong := op.reauth(ReauthAction("stores.close", e.storeID.String()))
	status, out = op.call(http.MethodPost, path, body, map[string]string{"X-Ops-Reauth": wrong})
	assert.Equal(t, "ops_reauth_required", out["code"], "token for another action: %d", status)

	token := op.reauth(ReauthAction("stores.freeze", e.storeID.String()))
	status, out = op.call(http.MethodPost, path, body, map[string]string{"X-Ops-Reauth": token})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "frozen", out["to"])
	sc, err = e.resolver.ByID(ctx, e.storeID)
	require.NoError(t, err)
	assert.Equal(t, tenancy.StorefrontPassword, sc.StorefrontMode(), "storefront closed immediately")
	status, _ = op.call(http.MethodPost, "/v1/stores/"+e.storeID.String()+"/unfreeze", body, map[string]string{"X-Ops-Reauth": token})
	assert.Equal(t, http.StatusForbidden, status, "single use, and bound to freeze")

	// The merchant's activity log says Sooquna did it.
	var actorType string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT actor_type FROM audit_events WHERE store_id = $1 AND action = 'store.status_changed'`, e.storeID).Scan(&actorType))
	assert.Equal(t, "ops", actorType)
	// Roles: support can't freeze, even with a fresh touch.
	status, out = support.call(http.MethodPost, "/v1/stores/"+e.storeID.String()+"/unfreeze", body,
		map[string]string{"X-Ops-Reauth": support.reauth(ReauthAction("stores.unfreeze", e.storeID.String()))})
	assert.Equal(t, "ops_permission_denied", out["code"], "%d", status)
	var denied int
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT count(*) FROM ops_audit_events WHERE action = 'stores.unfreeze' AND outcome = 'denied'`).Scan(&denied))
	assert.Positive(t, denied, "denials are audited too")
}

func TestImpersonation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	op := e.operator("ahmad@sooquna.com", "superadmin")
	approver := e.operator("sara@sooquna.com", "trust_safety")
	start := func(d *device, mode string) (int, map[string]any) {
		return d.call(http.MethodPost, "/v1/stores/"+e.storeID.String()+"/impersonations",
			map[string]any{"user_id": e.merchant, "mode": mode, "reason": "Merchant can't find the order export", "ticket_ref": "HS-1042"},
			map[string]string{"X-Ops-Reauth": d.reauth(ReauthAction("impersonation.start", e.storeID.String()))})
	}
	// A paid store: support access is off by default.
	status, out := start(op, "read")
	assert.Equal(t, "support_access_denied", out["code"], "%d", status)
	_, err := e.owner.Exec(ctx, `UPDATE store_settings SET support_access = 'allowed' WHERE store_id = $1`, e.storeID)
	require.NoError(t, err)

	status, sess := start(op, "read")
	require.Equal(t, http.StatusOK, status, "%v", sess)
	assert.Equal(t, "active", sess["status"])
	proxy := "/v1/impersonations/" + sess["id"].(string) + "/proxy"
	store := proxy + "/admin/v1/stores/" + e.storeID.String()
	status, sum := op.call(http.MethodGet, store+"/summary", nil, nil)
	require.Equal(t, http.StatusOK, status, "%v", sum)
	assert.Equal(t, "read", sum["me"].(map[string]any)["support"].(map[string]any)["mode"], "the admin shows the support banner")
	status, out = op.call(http.MethodPost, store+"/products", map[string]any{"title": "x"}, nil)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "support_read_only", out["code"])
	status, _ = op.call(http.MethodGet, proxy+"/admin/v1/stores/"+uuid.NewString()+"/summary", nil, nil)
	assert.Equal(t, http.StatusForbidden, status, "only this store")
	status, _ = op.call(http.MethodGet, proxy+"/admin/v1/partners/x/stores", nil, nil)
	assert.Equal(t, http.StatusForbidden, status, "nothing outside the store")
	status, _ = approver.call(http.MethodGet, store+"/summary", nil, nil)
	assert.Equal(t, http.StatusForbidden, status, "another operator can't ride the session")
	var started int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE store_id = $1 AND action = 'support.session_started' AND actor_type = 'ops'`,
		e.storeID).Scan(&started))
	assert.Equal(t, 1, started, "the merchant sees it in their activity log")
	assert.Positive(t, e.auditRows("impersonation.request"), "every proxied request is audited")

	// Writing needs a second operator.
	status, w := start(op, "write")
	require.Equal(t, http.StatusOK, status, "%v", w)
	assert.Equal(t, "pending_approval", w["status"])
	wid := w["id"].(string)
	status, out = op.call(http.MethodPost, "/v1/impersonations/"+wid+"/approve", map[string]any{"reason": "Need to fix their shipping zone"},
		map[string]string{"X-Ops-Reauth": op.reauth(ReauthAction("impersonation.approve", wid))})
	assert.Equal(t, "self_approval", out["code"], "%d", status)
	status, out = approver.call(http.MethodPost, "/v1/impersonations/"+wid+"/approve", map[string]any{"reason": "Merchant asked on the ticket"},
		map[string]string{"X-Ops-Reauth": approver.reauth(ReauthAction("impersonation.approve", wid))})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, prod := op.call(http.MethodPost, "/v1/impersonations/"+wid+"/proxy/admin/v1/stores/"+e.storeID.String()+"/products",
		map[string]any{"title": "Fixed by support", "status": "draft", "variants": []any{map[string]any{"price": "10"}}}, nil)
	require.Equal(t, http.StatusCreated, status, "%v", prod)
	var actorName string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT actor_name_snapshot FROM audit_events WHERE store_id = $1 AND action = 'product.created'`, e.storeID).Scan(&actorName))
	assert.Contains(t, actorName, "Sooquna support (ahmad)")

	// Time-boxed: once expired, the proxy refuses.
	_, err = e.plat.Exec(ctx, `UPDATE impersonation_sessions SET expires_at = now() - interval '1 second' WHERE id = $1`, wid)
	require.NoError(t, err)
	require.NoError(t, e.s.ExpireImpersonations(ctx))
	status, out = op.call(http.MethodGet, "/v1/impersonations/"+wid+"/proxy/admin/v1/stores/"+e.storeID.String()+"/summary", nil, nil)
	assert.Equal(t, "support_session_ended", out["code"], "%d", status)
	var ended int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE store_id = $1 AND action = 'support.session_ended'`, e.storeID).Scan(&ended))
	assert.Positive(t, ended)
}

// Every read route answers (catches SQL drift against the schema).
func TestReadRoutes(t *testing.T) {
	e := newEnv(t)
	op := e.operator("ahmad@sooquna.com", "superadmin")
	sid := e.storeID.String()
	for _, p := range []string{
		"/v1/me", "/v1/operators", "/v1/devices", "/v1/audit", "/v1/audit/verify",
		"/v1/stores", "/v1/stores?q=mystore", "/v1/stores?q=merchant@example.com", "/v1/stores?q=%231001", "/v1/stores/" + sid,
		"/v1/stores/" + sid + "/timeline", "/v1/stores/" + sid + "/staff", "/v1/stores/" + sid + "/webhooks", "/v1/stores/" + sid + "/messages",
		"/v1/stores/" + sid + "/notes", "/v1/impersonations",
		"/v1/users", "/v1/users?q=merchant", "/v1/users/" + e.merchant.String(),
		"/v1/partners", "/v1/payouts", "/v1/billing/overview", "/v1/billing/subscriptions", "/v1/billing/plans", "/v1/billing/credits",
		"/v1/billing/promo-codes", "/v1/trust/flags", "/v1/trust/flags?status=all", "/v1/trust/templates", "/v1/trust/enforcements",
		"/v1/trust/blocklist", "/v1/trust/keywords", "/v1/platform/flags", "/v1/platform/announcements", "/v1/platform/maintenance",
		"/v1/platform/jobs", "/v1/platform/webhooks", "/v1/platform/email", "/v1/platform/themes", "/v1/platform/taxonomy",
		"/v1/platform/taxonomy?q=shirt", "/v1/platform/tax-rates", "/v1/platform/providers", "/v1/support/canned", "/v1/metrics",
		"/v1/metrics?days=90", "/v1/ai/metrics", "/v1/ai/metrics?days=7", "/v1/privacy/requests", "/v1/deletions",
	} {
		status, out := op.call(http.MethodGet, p, nil, nil)
		assert.Equal(t, http.StatusOK, status, "%s: %v", p, out)
	}

	// Ids in lists are strings the console can open (pgx gives uuid columns
	// as [16]byte in maps, which JSON writes as numbers).
	_, err := e.owner.Exec(context.Background(), `INSERT INTO organizations (id, type, name, referral_code, partner_status)
		VALUES (gen_random_uuid(), 'partner', 'Agency', 'ref-agency', 'pending')`)
	require.NoError(t, err)
	status, out := op.call(http.MethodGet, "/v1/partners?status=pending", nil, nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	require.NotEmpty(t, out["data"])
	pid, ok := out["data"].([]any)[0].(map[string]any)["id"].(string)
	require.True(t, ok, "partner id is a string: %v", out["data"])
	status, out = op.call(http.MethodGet, "/v1/partners/"+pid, nil, nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "Agency", out["name"])
	status, out = op.call(http.MethodGet, "/v1/users?q=merchant", nil, nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	uid, ok := out["data"].([]any)[0].(map[string]any)["id"].(string)
	require.True(t, ok, "user id is a string: %v", out["data"])
	status, out = op.call(http.MethodGet, "/v1/users/"+uid, nil, nil)
	assert.Equal(t, http.StatusOK, status, "%v", out)
}

// TestWriteRoutes drives the main actions end to end.
func TestWriteRoutes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	op := e.operator("ahmad@sooquna.com", "superadmin")
	sid := e.storeID.String()
	org := uuid.New()
	_, err := e.owner.Exec(ctx, `INSERT INTO organizations (id, type, name, referral_code) VALUES ($1, 'merchant', 'Merchant Org', 'ref-merchant')`, org)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `UPDATE stores SET org_id = $2 WHERE id = $1`, e.storeID, org)
	require.NoError(t, err)
	touch := func(action, target string) map[string]string {
		return map[string]string{"X-Ops-Reauth": op.reauth(ReauthAction(action, target))}
	}
	ok := func(method, path string, body any, hdr map[string]string) map[string]any {
		t.Helper()
		status, out := op.call(method, path, body, hdr)
		require.Less(t, status, 300, "%s %s: %v", method, path, out)
		return out
	}
	reason := "Requested on support ticket HS-77"

	ok(http.MethodPost, "/v1/stores/"+sid+"/notes", map[string]any{"body": "Merchant prefers WhatsApp", "pinned": true}, nil)
	ok(http.MethodPost, "/v1/stores/"+sid+"/purge-cache", map[string]any{"reason": reason}, nil)
	ok(http.MethodPost, "/v1/stores/"+sid+"/reindex", map[string]any{"reason": reason}, nil)
	ok(http.MethodPost, "/v1/stores/"+sid+"/credits", map[string]any{"reason": reason, "amount_minor": 2500, "currency": "usd"}, touch("stores.add_credit", sid))
	pw := ok(http.MethodPost, "/v1/stores/"+sid+"/storefront-password", map[string]any{"reason": reason}, touch("stores.storefront_password_reset", sid))
	assert.Len(t, pw["password"], 12)

	// Plans: a new version replaces the old one on the pricing page;
	// subscribers move only when migrated.
	v2 := ok(http.MethodPost, "/v1/billing/plans", map[string]any{"reason": reason, "family": "grow", "name": "Grow", "interval": "month",
		"price_minor": 7900, "currency": "USD", "visible_public": true}, touch("billing.plan_version", ""))
	assert.Equal(t, "grow_v2", v2["key"])
	var oldPlan uuid.UUID
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT plan_id FROM subscriptions WHERE store_id = $1`, e.storeID).Scan(&oldPlan))
	var visible bool
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT visible_public FROM plans WHERE id = $1`, oldPlan).Scan(&visible))
	assert.False(t, visible)
	moved := ok(http.MethodPost, "/v1/billing/plans/"+oldPlan.String()+"/migrate", map[string]any{"reason": reason, "to_plan_id": v2["id"]},
		touch("billing.plan_migrate", oldPlan.String()))
	assert.Equal(t, float64(1), moved["migrated"])
	ok(http.MethodPut, "/v1/billing/promo-codes/LAUNCH3", map[string]any{"reason": reason, "description": "3 months at $1",
		"rules": map[string]any{"amount_off_minor": 2800, "currency": "USD", "months": 3}, "active": true}, nil)

	// Platform controls reach the merchant side.
	ok(http.MethodPut, "/v1/platform/flags/checkout.new_flow", map[string]any{"reason": reason, "enabled": false,
		"rules": map[string]any{"stores": []string{sid}}}, nil)
	e.s.d.Services.Controls.InvalidateCache()
	sc, err := e.resolver.ByID(ctx, e.storeID)
	require.NoError(t, err)
	assert.True(t, e.s.d.Services.Controls.Enabled(ctx, "checkout.new_flow", e.s.d.Services.Controls.TargetOf(ctx, sc)))
	ok(http.MethodPost, "/v1/platform/announcements", map[string]any{"title": "New: Apple Pay", "placement": "feed", "dismissible": true}, nil)
	ok(http.MethodPut, "/v1/platform/maintenance", map[string]any{"reason": reason, "admin": false, "storefront": false}, touch("platform.maintenance_set", ""))
	ok(http.MethodPut, "/v1/platform/providers", map[string]any{"reason": reason, "payments": map[string]any{"tabby": map[string]any{"disabled_countries": []string{"SA"}}}},
		touch("platform.providers_save", ""))
	assert.False(t, e.s.d.Services.Controls.PaymentAllowed(ctx, "tabby", "SA"))
	assert.True(t, e.s.d.Services.Controls.PaymentAllowed(ctx, "tabby", "AE"))

	// Trust & safety.
	ok(http.MethodPost, "/v1/trust/blocklist", map[string]any{"reason": reason, "kind": "email_domain", "value": "@Spam.Example"}, nil)
	var blocked string
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT value FROM blocklist_entries WHERE kind = 'email_domain'`).Scan(&blocked))
	assert.Equal(t, "spam.example", blocked)
	ok(http.MethodPut, "/v1/trust/keywords", map[string]any{"reason": reason, "keywords": []string{"Replica", "replica", "x"}}, nil)
	require.NoError(t, e.s.d.Services.Controls.RaiseFlag(ctx, e.storeID, "phishing_report", 80, map[string]any{"reporter": "bank"}))
	var flag uuid.UUID
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT id FROM trust_flags WHERE store_id = $1`, e.storeID).Scan(&flag))
	ok(http.MethodPost, "/v1/stores/"+sid+"/takedown", map[string]any{"reason": reason, "template": "phishing", "flag_id": flag}, touch("trust.takedown", sid))
	sc, err = e.resolver.ByID(ctx, e.storeID)
	require.NoError(t, err)
	assert.Equal(t, tenancy.StatusFrozen, sc.Status)
	var flagStatus string
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT status FROM trust_flags WHERE id = $1`, flag).Scan(&flagStatus))
	assert.Equal(t, "actioned", flagStatus)
	var notice string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT type FROM messages WHERE store_id = $1 ORDER BY created_at DESC LIMIT 1`, e.storeID).Scan(&notice))
	assert.Equal(t, "store_takedown", notice, "the owner is emailed")

	// Users.
	uid := e.merchant.String()
	ok(http.MethodPost, "/v1/users/"+uid+"/disable", map[string]any{"reason": reason}, touch("users.disable", uid))
	var st string
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT status::text FROM users WHERE id = $1`, e.merchant).Scan(&st))
	assert.Equal(t, "suspended", st)
	ok(http.MethodPost, "/v1/users/"+uid+"/enable", map[string]any{"reason": reason}, touch("users.enable", uid))

	// Operators: setup codes, and the last superadmin can't be removed.
	created := ok(http.MethodPost, "/v1/operators", map[string]any{"reason": reason, "email": "new@sooquna.com", "name": "New Person", "role": "finance"},
		touch("operators.create", ""))
	assert.NotEmpty(t, created["setup_code"])
	me := op.userID.String()
	status, out := op.call(http.MethodPatch, "/v1/operators/"+me, map[string]any{"reason": reason, "status": "disabled", "version": 1}, touch("operators.update", me))
	assert.Equal(t, "self_lockout", out["code"], "%d", status)
}

// Store deletion: close, schedule, export, approve, purge, verify.
func TestStoreDeletion(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	op := e.operator("ahmad@sooquna.com", "superadmin")
	sid := e.storeID.String()
	_, err := e.owner.Exec(ctx, `INSERT INTO products (store_id, id, title, handle) VALUES ($1, $2, 'Old product', 'old-product')`, e.storeID, uuid.New())
	require.NoError(t, err)
	reason := map[string]any{"reason": "Merchant asked to delete their store"}
	touch := func(action string) map[string]string {
		return map[string]string{"X-Ops-Reauth": op.reauth(ReauthAction(action, sid))}
	}
	status, out := op.call(http.MethodPost, "/v1/stores/"+sid+"/deletion", reason, touch("deletions.schedule"))
	assert.Equal(t, "not_closed", out["code"], "%d", status)
	status, out = op.call(http.MethodPost, "/v1/stores/"+sid+"/close", reason, touch("stores.close"))
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = op.call(http.MethodPost, "/v1/stores/"+sid+"/deletion", reason, touch("deletions.schedule"))
	require.Equal(t, http.StatusOK, status, "%v", out)

	require.NoError(t, e.s.ProcessDeletions(ctx)) // export
	var status2 string
	var bytes int64
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT status, export_bytes FROM store_deletions WHERE store_id = $1`, e.storeID).Scan(&status2, &bytes))
	assert.Equal(t, "exported", status2)
	assert.Positive(t, bytes)
	require.NoError(t, e.s.ProcessDeletions(ctx), "not approved: nothing happens")
	status, out = op.call(http.MethodPost, "/v1/deletions/"+sid+"/approve", reason, touch("deletions.approve"))
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	require.NoError(t, e.s.ProcessDeletions(ctx), "retention not over: nothing happens")
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT status FROM store_deletions WHERE store_id = $1`, e.storeID).Scan(&status2))
	assert.Equal(t, "exported", status2)

	// A restore is refused once purging, allowed before.
	_, err = e.plat.Exec(ctx, `UPDATE store_deletions SET purge_after = now() - interval '1 minute' WHERE store_id = $1`, e.storeID)
	require.NoError(t, err)
	require.NoError(t, e.s.ProcessDeletions(ctx))
	var report []byte
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT status, report FROM store_deletions WHERE store_id = $1`, e.storeID).Scan(&status2, &report))
	assert.Equal(t, "purged", status2)
	var r map[string]any
	require.NoError(t, json.Unmarshal(report, &r))
	assert.Equal(t, true, r["verified"], "%s", report)
	var products, members, subs int
	var name string
	require.NoError(t, e.plat.QueryRow(ctx, `SELECT (SELECT count(*) FROM products WHERE store_id = $1), (SELECT count(*) FROM store_members WHERE store_id = $1),
		(SELECT count(*) FROM subscriptions WHERE store_id = $1), (SELECT name FROM stores WHERE id = $1)`, e.storeID).Scan(&products, &members, &subs, &name))
	assert.Zero(t, products)
	assert.Zero(t, members)
	assert.Equal(t, 1, subs, "billing records are kept")
	assert.Equal(t, "Deleted store", name, "tombstone keeps the handle reserved")
	status, out = op.call(http.MethodPost, "/v1/stores/"+sid+"/restore", reason, touch("stores.restore"))
	assert.Equal(t, "retention_passed", out["code"], "%d", status)
	// The export is still downloadable.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+"/v1/deletions/"+sid+"/export", nil)
	req.Header.Set("Authorization", "Bearer "+op.token)
	res, err := op.client.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, "application/gzip", res.Header.Get("Content-Type"))
}
