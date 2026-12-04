package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	appsvc "github.com/sooquna/sooquna/internal/app"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/docsfeedback"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/leads"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/render"
	"github.com/sooquna/sooquna/internal/shell"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
	"github.com/sooquna/sooquna/internal/testutil/valkeytest"
)

const pw = "velvet-otter-sings-at-dawn"

// fakeAuth turns X-Test-* headers into an oauth.Principal (tests act as anyone).
func fakeAuth(...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			uid, err := uuid.Parse(r.Header.Get("X-Test-User"))
			if err != nil {
				http.Error(w, "no principal", http.StatusUnauthorized)
				return
			}
			age, _ := time.ParseDuration(r.Header.Get("X-Test-Auth-Age"))
			p := oauth.Principal{Subject: uid.String(), UserID: uid, SessionID: uuid.New(), ClientID: "sooquna-admin",
				Scopes: []string{"admin"}, AuthTime: time.Now().Add(-age), AMR: strings.Fields(r.Header.Get("X-Test-AMR"))}
			next.ServeHTTP(w, r.WithContext(oauth.WithPrincipal(r.Context(), p)))
		})
	}
}

type logBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}
func (l *logBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }

type env struct {
	renderLog strings.Builder // storefront render errors
	t         *testing.T
	router    chi.Router
	reg       *authz.Registry
	ids       *identity.Service
	az        *authz.Service
	svc       *appsvc.Services
	rc        *redis.Client
	bus       *outbox.Bus
	tdb       *db.TenantDB
	plat      *pgxpool.Pool // sooquna_platform
	jobs      *jobs.Client
	resolver  *tenancy.Resolver
	log       *slog.Logger
	owner     *pgx.Conn
	storeID   uuid.UUID
	ownerID   uuid.UUID
	logs      *logBuf
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	tdb := pgtest.New(t)
	app, err := db.Connect(ctx, tdb.AppURL, db.Options{Tracer: queryCounter})
	require.NoError(t, err)
	t.Cleanup(app.Close)
	plat, err := db.Connect(ctx, tdb.PlatformURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(plat.Close)
	owner, err := pgx.Connect(ctx, tdb.OwnerURL)
	require.NoError(t, err)
	t.Cleanup(func() { owner.Close(ctx) })

	logs := &logBuf{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	rc := valkeytest.New(t)
	jc, err := jobs.NewInsertClient(app, log)
	require.NoError(t, err)
	kr, err := crypto.ParseKeyring(crypto.GenerateKeyringSpec("t"))
	require.NoError(t, err)
	idsvc, err := identity.New(identity.Config{AccountsURL: "https://accounts.sooquna.test", Argon2: identity.FastArgon2,
		WebAuthnRPID: "sooquna.test", WebAuthnOrigins: []string{"https://accounts.sooquna.test"}},
		identity.Deps{DB: db.NewPlatformDB(plat), Cache: rc, Jobs: jc, Audit: &audit.Memory{}, Keyring: kr, Log: log})
	require.NoError(t, err)
	resolver := tenancy.NewResolver(app, rc, log)
	svc := appsvc.Build(appsvc.Config{AdminURL: "https://admin.sooquna.test", StorefrontDomain: "sooquna.test", IngressIPv4: []string{"203.0.113.10"}}, appsvc.Deps{
		Platform: plat, Tenant: db.NewTenantDB(app), Cache: rc, Jobs: jc, Identity: idsvc, Resolver: resolver,
		Storage: storage.New(storage.Config{Endpoint: "http://127.0.0.1:1", PublicBaseURL: "http://cdn", AccessKeyID: "test", SecretKey: "test", Region: "auto"}), Argon2: identity.FastArgon2, Keyring: kr, Log: log})
	az := svc.Authz
	reg := authz.NewRegistry()
	r := NewRouter(Deps{Authenticate: fakeAuth, Stores: resolver, Authz: az, Identity: idsvc, Media: svc.Media, Catalog: svc.Catalog, Inventory: svc.Inventory, Customers: svc.Customers, Tax: svc.Tax, Discounts: svc.Discounts, Shipping: svc.Shipping, Checkout: svc.Checkout, Payments: svc.Payments, Orders: svc.Orders, Couriers: svc.Couriers, Invoices: svc.Invoices, Features: svc.Features, Engage: svc.Engage, Upsell: svc.Upsell, Bundles: svc.Bundles, Combined: svc.Combined, Preorders: svc.Preorders, Launchpad: svc.Launchpad, Marketplaces: svc.Marketplaces, Orgs: svc.Orgs, POS: svc.POS, Flows: svc.Flows, Loyalty: svc.Loyalty, Analytics: svc.Analytics, Marketing: svc.Marketing, GiftCards: svc.GiftCards, Downloads: svc.Downloads, Apps: svc.Apps, Controls: svc.Controls, Themes: svc.Themes, ThemeGit: svc.ThemeGit, ThemeStore: svc.ThemeStore, AppStore: svc.AppStore, Content: svc.Content, Domains: svc.Domains, Search: svc.Search, Localize: svc.Localize, AI: svc.AI,
		Billing: svc.Billing, Notify: svc.Notify, Inbox: svc.Inbox, WACommerce: svc.WACommerce, Store: svc.Stores, Partner: svc.Partner, Sample: svc.Sample, StoreExport: svc.StoreExport, Shell: shell.NewService(db.NewTenantDB(app), rc, az, log),
		Leads:        leads.NewService(leads.Config{Inbox: "sales@sooquna.test", IPSource: httpx.IPFromRemoteAddr}, jc, ratelimit.New(rc), nil, log),
		DocsFeedback: docsfeedback.NewService(plat, ratelimit.New(rc), httpx.IPFromRemoteAddr),
		Registry:     reg, IPSource: httpx.IPFromRemoteAddr, Log: log, Tenant: svc.Tenant, Cache: svc.Cache})
	bus := outbox.NewBus()
	svc.Catalog.Subscribe(bus, resolver)
	svc.Customers.Subscribe(bus)
	svc.Invoices.Subscribe(bus)
	svc.Engage.Subscribe(bus)
	svc.Preorders.Subscribe(bus)
	svc.Marketplaces.Subscribe(bus)
	svc.Orgs.Subscribe(bus)
	svc.Flows.Subscribe(bus)
	svc.Loyalty.Subscribe(bus)
	svc.Analytics.Subscribe(bus)
	svc.Analytics.SubscribeConversions(bus)
	svc.Marketing.Subscribe(bus)
	svc.GiftCards.Subscribe(bus)
	svc.Downloads.Subscribe(bus)
	svc.Apps.Subscribe(bus)
	svc.Apps.SetFetcher(PublicResources(ServiceDeps(svc)))
	SetupGraphQLBulk(ServiceDeps(svc))
	render.Subscribe(bus, rc) // storefront page cache purge

	e := &env{t: t, router: r, reg: reg, ids: idsvc, az: az, svc: svc, rc: rc, owner: owner, logs: logs, bus: bus, tdb: db.NewTenantDB(app), plat: plat,
		jobs: jc, resolver: resolver, log: log}
	// Every mutating route must write an audit row (or declare NoAudit).
	t.Cleanup(func() {
		assert.NotContains(t, logs.String(), "mutating admin route succeeded without an audit event")
	})
	e.ownerID = e.user("owner@example.com", true)
	e.storeID = ids.New()
	_, err = owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency) VALUES ($1, 'shop', 'Shop', 'active', 'QA', 'QAR')`, e.storeID)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO store_locales (store_id, locale, published) VALUES ($1, 'en', true), ($1, 'ar', true)`, e.storeID)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO store_members (store_id, user_id, kind) VALUES ($1, $2, 'owner')`, e.storeID, e.ownerID)
	require.NoError(t, err)
	// Grow: custom roles and enough staff seats for the authz tests.
	require.NoError(t, pgx.BeginFunc(ctx, plat, func(tx pgx.Tx) error {
		return svc.Billing.StartSubscription(ctx, tx, e.storeID, "grow", false)
	}))
	return e
}

// user signs up a user, optionally with a verified email.
func (e *env) user(email string, verified bool) uuid.UUID {
	ctx := context.Background()
	res, err := e.ids.Signup(ctx, identity.SignupInput{Email: email, Password: pw, Name: strings.Split(email, "@")[0]},
		identity.Client{IP: netip.MustParseAddr("203.0.113.1")})
	require.NoError(e.t, err)
	if verified {
		_, err := e.owner.Exec(ctx, `UPDATE users SET email_verified_at = now() WHERE id = $1`, res.User.ID)
		require.NoError(e.t, err)
	}
	return res.User.ID
}

type as struct {
	user    uuid.UUID
	age     time.Duration
	amr     string
	support *authz.Support // a Sooquna support session (ops console)
}

// fresh MFA'd session: satisfies step-up.
func stepped(u uuid.UUID) as { return as{user: u, amr: "pwd otp mfa"} }
func plain(u uuid.UUID) as   { return as{user: u, amr: "pwd"} }

func (e *env) do(a as, method, path string, body any) (int, map[string]any) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequestWithContext(e.t.Context(), method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", a.user.String())
	req.Header.Set("X-Test-Auth-Age", a.age.String())
	req.Header.Set("X-Test-AMR", a.amr)
	if a.support != nil {
		req = req.WithContext(authz.WithSupport(req.Context(), *a.support))
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (e *env) store(path string) string { return "/admin/v1/stores/" + e.storeID.String() + path }

// tokenFromEmail extracts ?token= from the last queued email of a template.
func (e *env) tokenFromEmail(template, to string) string {
	var raw []byte
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT args FROM river_job
		WHERE args->>'template' = $1 AND args->>'to' = $2 ORDER BY id DESC LIMIT 1`, template, to).Scan(&raw))
	var a identity.SendEmailArgs
	require.NoError(e.t, json.Unmarshal(raw, &a))
	u, err := url.Parse(a.Vars["link"])
	require.NoError(e.t, err)
	return u.Query().Get("token")
}

func (e *env) auditCount(action string) int {
	var n int
	require.NoError(e.t, e.owner.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_events WHERE store_id = $1 AND action = $2`, e.storeID, action).Scan(&n))
	return n
}

// invite + accept: returns the new member's user id.
func (e *env) addStaff(email string, access map[string]any) uuid.UUID {
	e.t.Helper()
	body := map[string]any{"email": email}
	for k, v := range access {
		body[k] = v
	}
	status, out := e.do(stepped(e.ownerID), http.MethodPost, e.store("/staff/invitations"), body)
	require.Equal(e.t, http.StatusCreated, status, "%v", out)
	uid := e.user(email, true)
	status, out = e.do(plain(uid), http.MethodPost, "/admin/v1/invitations/accept",
		map[string]any{"token": e.tokenFromEmail(identity.EmailStaffInvitation, email)})
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	return uid
}

// Every mounted Admin API route declares its access (specs 03 §10).
func TestRouteCoverage(t *testing.T) {
	e := newEnv(t)
	var undeclared []string
	n := 0
	require.NoError(t, chi.Walk(e.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		n++
		if _, ok := e.reg.Lookup(method, route); !ok {
			undeclared = append(undeclared, method+" "+route)
		}
		return nil
	}))
	assert.Empty(t, undeclared, "routes without an authz declaration")
	assert.Greater(t, n, 10)
}

func TestInvitationFlow(t *testing.T) {
	e := newEnv(t)
	status, out := e.do(stepped(e.ownerID), http.MethodPost, e.store("/staff/invitations"),
		map[string]any{"email": "Alice@Example.com", "role_key": "support"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, 1, e.auditCount("staff.invited"))
	token := e.tokenFromEmail(identity.EmailStaffInvitation, "alice@example.com")

	// Someone else (or an unverified account with the address) cannot accept.
	mallory := e.user("mallory@example.com", true)
	status, out = e.do(plain(mallory), http.MethodPost, "/admin/v1/invitations/accept", map[string]any{"token": token})
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "invitation_email_mismatch", out["code"])
	alice := e.user("alice@example.com", false)
	status, out = e.do(plain(alice), http.MethodPost, "/admin/v1/invitations/accept", map[string]any{"token": token})
	assert.Equal(t, "email_unverified", out["code"], "status %d", status)

	_, err := e.owner.Exec(context.Background(), `UPDATE users SET email_verified_at = now() WHERE id = $1`, alice)
	require.NoError(t, err)
	status, out = e.do(plain(alice), http.MethodPost, "/admin/v1/invitations/accept", map[string]any{"token": token})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, e.storeID.String(), out["store_id"])
	status, _ = e.do(plain(alice), http.MethodPost, "/admin/v1/invitations/accept", map[string]any{"token": token})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "single use")

	status, out = e.do(plain(alice), http.MethodGet, e.store("/me/permissions"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "staff", out["kind"])
	assert.Contains(t, out["permissions"], "customers.view_pii")
	assert.NotContains(t, out["permissions"], "staff.view")

	status, out = e.do(plain(alice), http.MethodGet, e.store("/staff"), nil)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "permission_denied", out["code"])
	assert.Equal(t, 1, e.auditCount("staff.joined"))

	// Non-members get 404, not 403: store ids cannot be probed.
	status, _ = e.do(plain(mallory), http.MethodGet, e.store("/me/permissions"), nil)
	assert.Equal(t, http.StatusNotFound, status)
}

func TestRemovalIsImmediate(t *testing.T) {
	e := newEnv(t)
	alice := e.addStaff("alice@example.com", map[string]any{"role_key": "support"})
	status, _ := e.do(plain(alice), http.MethodGet, e.store("/me/permissions"), nil)
	require.Equal(t, http.StatusOK, status) // cached now

	status, out := e.do(stepped(e.ownerID), http.MethodDelete, e.store("/staff/"+alice.String()), nil)
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	status, _ = e.do(plain(alice), http.MethodGet, e.store("/me/permissions"), nil)
	assert.Equal(t, http.StatusNotFound, status, "next request denied without waiting for the cache or token to expire")
	assert.Equal(t, 1, e.auditCount("staff.removed"))

	// The owner can be neither removed nor edited.
	status, out = e.do(stepped(e.ownerID), http.MethodDelete, e.store("/staff/"+e.ownerID.String()), nil)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "owner_immutable", out["code"])
}

func TestPermissionChangesApplyImmediately(t *testing.T) {
	e := newEnv(t)
	bob := e.addStaff("bob@example.com", map[string]any{"permissions": []string{"orders.view"}})
	status, _ := e.do(plain(bob), http.MethodGet, e.store("/staff"), nil)
	require.Equal(t, http.StatusForbidden, status)

	// Grant staff.view through a custom role.
	status, role := e.do(stepped(e.ownerID), http.MethodPost, e.store("/roles"),
		map[string]any{"name": "Team lead", "permissions": []string{"orders.view", "staff.view"}})
	require.Equal(t, http.StatusCreated, status, "%v", role)
	status, out := e.do(stepped(e.ownerID), http.MethodPatch, e.store("/staff/"+bob.String()),
		map[string]any{"role_id": role["id"], "permissions": []string{}, "status": "active", "version": 1})
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	status, _ = e.do(plain(bob), http.MethodGet, e.store("/staff"), nil)
	assert.Equal(t, http.StatusOK, status, "role grant effective on the next request")

	// Editing the role revokes it again, for every member using it.
	status, out = e.do(stepped(e.ownerID), http.MethodPatch, e.store("/roles/"+role["id"].(string)),
		map[string]any{"name": "Team lead", "permissions": []string{"orders.view"}, "version": 1})
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	status, _ = e.do(plain(bob), http.MethodGet, e.store("/staff"), nil)
	assert.Equal(t, http.StatusForbidden, status)

	// A role in use cannot be deleted; stale versions conflict.
	status, _ = e.do(stepped(e.ownerID), http.MethodDelete, e.store("/roles/"+role["id"].(string)), nil)
	assert.Equal(t, http.StatusConflict, status)
	status, out = e.do(stepped(e.ownerID), http.MethodPatch, e.store("/roles/"+role["id"].(string)),
		map[string]any{"name": "x", "permissions": []string{}, "version": 1})
	assert.Equal(t, "version_conflict", out["code"], "status %d", status)

	// Suspension blocks access.
	status, _ = e.do(stepped(e.ownerID), http.MethodPatch, e.store("/staff/"+bob.String()),
		map[string]any{"role_id": role["id"], "permissions": []string{}, "status": "suspended", "version": 2})
	require.Equal(t, http.StatusNoContent, status)
	status, _ = e.do(plain(bob), http.MethodGet, e.store("/me/permissions"), nil)
	assert.Equal(t, http.StatusNotFound, status)

	var raw []byte
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT changes FROM audit_events
		WHERE action = 'staff.updated' ORDER BY occurred_at DESC LIMIT 1`).Scan(&raw))
	var changes map[string]audit.Change
	require.NoError(t, json.Unmarshal(raw, &changes))
	assert.Equal(t, audit.Change{From: "active", To: "suspended"}, changes["status"])
	assert.NotContains(t, changes, "updated_at", "bookkeeping fields are not changes")
	assert.NotContains(t, changes, "version")
}

func TestNoPrivilegeEscalation(t *testing.T) {
	e := newEnv(t)
	mgr := e.addStaff("mgr@example.com", map[string]any{"permissions": []string{"staff.view", "staff.manage", "orders.view"}})
	status, out := e.do(stepped(mgr), http.MethodPost, e.store("/staff/invitations"),
		map[string]any{"email": "accomplice@example.com", "permissions": []string{"settings.payments"}})
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "cannot_grant", out["code"])
	status, out = e.do(stepped(mgr), http.MethodPost, e.store("/staff/invitations"),
		map[string]any{"email": "accomplice@example.com", "role_key": "admin"})
	assert.Equal(t, "cannot_grant", out["code"], "status %d", status)
	status, out = e.do(stepped(mgr), http.MethodPatch, e.store("/staff/"+mgr.String()),
		map[string]any{"permissions": []string{}, "status": "active", "version": 1})
	assert.Equal(t, "cannot_edit_self", out["code"], "status %d", status)
	// Owner-only permissions can't be granted, even by the owner.
	status, out = e.do(stepped(e.ownerID), http.MethodPost, e.store("/staff/invitations"),
		map[string]any{"email": "x@example.com", "permissions": []string{"store.delete"}})
	assert.Equal(t, "owner_only_permission", out["code"], "status %d", status)
}

func TestStepUp(t *testing.T) {
	e := newEnv(t)
	invite := map[string]any{"email": "s@example.com", "role_key": "support"}
	status, out := e.do(as{user: e.ownerID, amr: "pwd otp mfa", age: 10 * time.Minute}, http.MethodPost, e.store("/staff/invitations"), invite)
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "step_up_required", out["code"])
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/staff/invitations"), invite)
	assert.Equal(t, "mfa_required", out["code"], "owner without MFA must enrol first (status %d)", status)
	status, _ = e.do(stepped(e.ownerID), http.MethodPost, e.store("/staff/invitations"), invite)
	assert.Equal(t, http.StatusCreated, status)
}

func TestOwnershipTransfer(t *testing.T) {
	e := newEnv(t)
	bob := e.addStaff("bob@example.com", map[string]any{"role_key": "store_manager"})
	alice := e.addStaff("alice@example.com", map[string]any{"role_key": "support"})

	status, out := e.do(stepped(alice), http.MethodPost, e.store("/ownership-transfer"), map[string]any{"to_user_id": alice})
	assert.Equal(t, http.StatusForbidden, status, "only the owner")
	assert.Equal(t, "owner_only", out["code"])

	status, out = e.do(stepped(e.ownerID), http.MethodPost, e.store("/ownership-transfer"), map[string]any{"to_user_id": bob})
	require.Equal(t, http.StatusAccepted, status, "%v", out)
	token := e.tokenFromEmail(identity.EmailOwnershipTransferReq, "bob@example.com")

	status, out = e.do(stepped(alice), http.MethodPost, "/admin/v1/ownership-transfers/accept", map[string]any{"token": token})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "only the named recipient: %v", out)
	status, out = e.do(stepped(bob), http.MethodPost, "/admin/v1/ownership-transfers/accept", map[string]any{"token": token})
	require.Equal(t, http.StatusOK, status, "%v", out)

	status, out = e.do(plain(bob), http.MethodGet, e.store("/me/permissions"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, true, out["owner"])
	_, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/me/permissions"), nil)
	assert.Equal(t, "staff", out["kind"], "previous owner becomes Admin staff")
	assert.NotContains(t, out["permissions"], "store.transfer")

	until, err := e.az.PayoutsLockedUntil(context.Background(), e.storeID)
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now().Add(48*time.Hour), until, time.Minute, "payout settings cool down 48h")
	assert.Equal(t, 1, e.auditCount("store.ownership_transferred"))
	var n int
	require.NoError(t, e.owner.QueryRow(context.Background(),
		`SELECT count(*) FROM river_job WHERE args->>'template' = 'ownership_transferred'`).Scan(&n))
	assert.Equal(t, 2, n, "both parties notified")
}

func TestAuditLogListing(t *testing.T) {
	e := newEnv(t)
	for _, email := range []string{"a@example.com", "b@example.com", "c@example.com"} {
		status, _ := e.do(stepped(e.ownerID), http.MethodPost, e.store("/staff/invitations"), map[string]any{"email": email, "role_key": "support"})
		require.Equal(t, http.StatusCreated, status)
	}
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/audit-events?action=staff.invited&limit=2"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	data := out["data"].([]any)
	require.Len(t, data, 2)
	first := data[0].(map[string]any)
	assert.Equal(t, "user", first["actor_type"])
	assert.Equal(t, e.ownerID.String(), first["actor_id"])
	assert.Contains(t, first["actor_name"], "owner@example.com")
	pi := out["page_info"].(map[string]any)
	require.Equal(t, true, pi["has_next_page"])

	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/audit-events?action=staff.invited&limit=2&after="+pi["end_cursor"].(string)), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 1)
	assert.Equal(t, false, out["page_info"].(map[string]any)["has_next_page"])

	// The app role cannot alter history.
	app := e.owner // owner bypasses; check grants instead
	var canUpdate, canDelete bool
	require.NoError(t, app.QueryRow(context.Background(),
		`SELECT has_table_privilege('sooquna_app','audit_events','UPDATE'), has_table_privilege('sooquna_app','audit_events','DELETE')`).Scan(&canUpdate, &canDelete))
	assert.False(t, canUpdate)
	assert.False(t, canDelete)
	assert.NotContains(t, e.logs.String(), "without an audit event")
}

func TestMutatingRouteWithoutAuditIsReported(t *testing.T) {
	logs := &logBuf{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	reg := authz.NewRegistry()
	r := chi.NewRouter()
	rt := reg.Router(r, "", nil, log)
	rt.Post("/sloppy", authz.Decl{AnyMember: true}, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	req := httptest.NewRequestWithContext(authz.WithEffective(t.Context(), authz.Effective{Kind: "owner"}), http.MethodPost, "/sloppy", nil)
	r.ServeHTTP(httptest.NewRecorder(), req)
	assert.Contains(t, logs.String(), "mutating admin route succeeded without an audit event")
}

func TestLocationScopeAndRedaction(t *testing.T) {
	l1, l2 := uuid.New(), uuid.New()
	ctx := authz.WithEffective(context.Background(), authz.Effective{Kind: "staff",
		Permissions: []authz.Permission{authz.OrdersView, authz.OrdersFulfill}, LocationIDs: []uuid.UUID{l1}})
	assert.NoError(t, authz.RequireOn(ctx, authz.OrdersFulfill, l1))
	err := authz.RequireOn(ctx, authz.OrdersFulfill, l2)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not_found", "out-of-scope records look like missing ones")
	assert.Equal(t, []uuid.UUID{l1}, authz.LocationScope(ctx))
	assert.False(t, authz.CanSeePII(ctx))
	assert.Equal(t, "s***@example.com", authz.MaskEmail("sara@example.com"))
	assert.Equal(t, strings.Repeat("•", 9)+"34", authz.MaskPhone("+974 5555 1234"))

	owner := authz.WithEffective(context.Background(), authz.Effective{Kind: "owner"})
	assert.Nil(t, authz.LocationScope(owner))
	assert.True(t, authz.CanSeePII(owner))
	assert.NoError(t, authz.Require(owner, authz.StoreDelete))
	assert.Error(t, authz.Require(ctx, authz.StoreDelete))
	assert.Error(t, authz.Require(context.Background(), authz.OrdersView), "no context: deny")
}

func TestCollaboratorAndExpiry(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	agency := e.user("agency@example.com", true)
	_, err := e.owner.Exec(ctx, `INSERT INTO store_members (store_id, user_id, kind, permissions, expires_at)
		VALUES ($1, $2, 'collaborator', '{products.edit,billing.manage,staff.manage}', now() + interval '1 hour')`, e.storeID, agency)
	require.NoError(t, err)
	eff, err := e.az.Effective(ctx, e.storeID, agency)
	require.NoError(t, err)
	assert.Equal(t, []authz.Permission{authz.ProductsEdit}, eff.Permissions, "collaborators never get billing/staff/transfer")

	_, err = e.owner.Exec(ctx, `UPDATE store_members SET expires_at = now() - interval '1 second' WHERE user_id = $1`, agency)
	require.NoError(t, err)
	e.az.Invalidate(ctx, e.storeID)
	_, err = e.az.Effective(ctx, e.storeID, agency)
	assert.ErrorIs(t, err, authz.ErrNotMember, "expired collaborator access ends")
}

func TestSystemRolesAreValid(t *testing.T) {
	for key, r := range authz.SystemRoles {
		for _, p := range r.Permissions {
			assert.True(t, p.Valid(), "%s: %s", key, p)
			assert.False(t, authz.OwnerOnly[p], "%s grants owner-only %s", key, p)
		}
	}
	assert.Len(t, authz.SystemRoles, 9) // with pos_staff (specs-v2/39)
	for _, sc := range authz.APIScopes {
		for _, p := range append(append([]authz.Permission{}, sc.Read...), sc.Write...) {
			assert.True(t, p.Valid(), "%s: %s", sc.Key, p)
			assert.False(t, authz.OwnerOnly[p], "scope %s grants owner-only %s", sc.Key, p)
		}
	}
}
