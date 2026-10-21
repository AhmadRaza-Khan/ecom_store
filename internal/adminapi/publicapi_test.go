package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/testutil/s3test"
)

// api calls the public Admin API with an app token.
func (e *env) api(token, method, path string, body any) (int, map[string]any, http.Header) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequestWithContext(e.t.Context(), method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Sooquna-Access-Token", token)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Header()
}

const v1 = "/admin/api/" + apps.CurrentVersion

// hookServer records webhook deliveries; fail makes it answer 500.
type hookServer struct {
	*httptest.Server
	mu   sync.Mutex
	got  []*http.Request
	body [][]byte
	fail bool
}

func newHookServer(t *testing.T) *hookServer {
	h := &hookServer{}
	h.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.got, h.body = append(h.got, r), append(h.body, b)
		if h.fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *hookServer) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.got)
}

// deliverWebhooks runs queued webhook jobs like the worker; it returns how many ran.
func (e *env) deliverWebhooks() int {
	e.t.Helper()
	ctx := context.Background()
	w := &apps.DeliverWorker{Apps: e.svc.Apps}
	n := 0
	for range 50 {
		var id int64
		var raw []byte
		if err := e.owner.QueryRow(ctx, `SELECT id, args FROM river_job WHERE kind = 'apps.webhook' ORDER BY id LIMIT 1`).Scan(&id, &raw); err != nil {
			return n
		}
		_, err := e.owner.Exec(ctx, `DELETE FROM river_job WHERE id = $1`, id)
		require.NoError(e.t, err)
		var a apps.DeliverArgs
		require.NoError(e.t, json.Unmarshal(raw, &a))
		_ = w.Work(ctx, &river.Job[apps.DeliverArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: a}) // a failure is a retry, not a test error
		n++
	}
	return n
}

func TestPublicAdminAPI(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	ctx := context.Background()
	owner := plain(e.ownerID)
	mfa := stepped(e.ownerID)
	hooks := newHookServer(t)
	e.svc.Apps.AllowPrivateEndpoints(hooks.Client().Transport.(*http.Transport).TLSClientConfig)

	// A custom app needs apps.manage with a fresh second factor.
	status, out := e.do(owner, http.MethodPost, e.store("/apps"), map[string]any{"name": "Odoo", "scopes": []string{"read_products"}})
	require.Equal(t, http.StatusForbidden, status, "%v", out)
	status, app := e.do(mfa, http.MethodPost, e.store("/apps"), map[string]any{"name": "Odoo", "developer_email": "dev@agency.example",
		"scopes": []string{"read_products", "write_customers", "bogus"}})
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", app)
	status, app = e.do(mfa, http.MethodPost, e.store("/apps"), map[string]any{"name": "Odoo", "developer_email": "dev@agency.example",
		"scopes": []string{"read_products", "read_customers", "write_customers", "read_customer_pii"}})
	require.Equal(t, http.StatusCreated, status, "%v", app)
	assert.Equal(t, []any{"read_customer_pii", "read_products", "write_customers"}, app["scopes"], "write includes read")
	token := app["tokens"].([]any)[0].(map[string]any)["value"].(string)
	require.True(t, strings.HasPrefix(token, apps.PrefixAdmin))
	appID := app["id"].(string)
	status, again := e.do(mfa, http.MethodGet, e.store("/apps/"+appID), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Nil(t, again["tokens"].([]any)[0].(map[string]any)["value"], "shown once")

	// Reading with the token: the store comes from it, versioned headers, rate limit.
	e.createProduct(tshirt("API Tee"))
	status, list, hdr := e.api(token, http.MethodGet, v1+"/products", nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	assert.Len(t, list["data"], 1)
	assert.Equal(t, apps.CurrentVersion, hdr.Get("X-Sooquna-API-Version"))
	assert.Equal(t, "40", hdr.Get("X-RateLimit-Limit"))
	assert.NotEmpty(t, hdr.Get("X-RateLimit-Remaining"))
	assert.Empty(t, hdr.Get("Deprecation"), "a current version isn't deprecated")

	// Scopes: read_products can't write products or read orders.
	status, out, _ = e.api(token, http.MethodPost, v1+"/products", tshirt("Nope"))
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	assert.Equal(t, "missing_scope", out["code"])
	status, out, _ = e.api(token, http.MethodGet, v1+"/orders", nil)
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	status, out, _ = e.api(token, http.MethodPost, v1+"/customers", map[string]any{"first_name": "Api", "email": "api@example.com"})
	assert.Equal(t, http.StatusCreated, status, "write_customers can create: %v", out)
	status, out, _ = e.api(token, http.MethodGet, v1+"/settings/general", nil)
	assert.Equal(t, http.StatusNotFound, status, "internal routes aren't public: %v", out)
	status, out, _ = e.api("", http.MethodGet, v1+"/products", nil)
	assert.Equal(t, http.StatusUnauthorized, status, "%v", out)
	status, out, _ = e.api(token, http.MethodGet, "/admin/api/2019-01/products", nil)
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, []any{apps.CurrentVersion}, out["supported_versions"])
	status, shop, _ := e.api(token, http.MethodGet, v1+"/shop", nil)
	require.Equal(t, http.StatusOK, status, "%v", shop)
	assert.Equal(t, "QAR", shop["currency"])
	status, out, _ = e.api(token, http.MethodGet, v1+"/access_scopes", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["access_scopes"], 3)

	// Writes through the API are audited as the app.
	var actor string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT actor_type || ':' || actor_name_snapshot FROM audit_events WHERE action LIKE 'customer.created%'
		ORDER BY occurred_at DESC LIMIT 1`).Scan(&actor))
	assert.Equal(t, "api_client:Odoo", actor)

	// ---- webhooks ----
	e.drainEvents() // what happened before subscribing isn't sent
	status, sub, _ := e.api(token, http.MethodPost, v1+"/webhooks", map[string]any{"topic": "orders/create", "endpoint": hooks.URL + "/orders"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "needs read_orders: %v", sub)
	status, sub, _ = e.api(token, http.MethodPost, v1+"/webhooks", map[string]any{"topic": "products/create", "endpoint": "http://example.com/x"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "https only: %v", sub)
	status, sub, _ = e.api(token, http.MethodPost, v1+"/webhooks", map[string]any{"topic": "products/create", "endpoint": hooks.URL + "/products",
		"fields": []string{"title", "handle"}})
	require.Equal(t, http.StatusCreated, status, "%v", sub)
	subID := sub["id"].(string)
	p := e.createProduct(tshirt("Hooked Tee"))
	e.drainEvents()
	require.Equal(t, 1, e.deliverWebhooks())
	require.Equal(t, 1, hooks.count())
	req, body := hooks.got[0], hooks.body[0]
	assert.Equal(t, "products/create", req.Header.Get("X-Sooquna-Topic"))
	assert.NotEmpty(t, req.Header.Get("X-Sooquna-Webhook-Id"))
	assert.Equal(t, apps.CurrentVersion, req.Header.Get("X-Sooquna-Api-Version"))
	var payload map[string]any
	require.NoError(t, json.Unmarshal(body, &payload))
	assert.Equal(t, "Hooked Tee", payload["title"])
	assert.Equal(t, p["id"], payload["id"])
	assert.NotContains(t, payload, "variants", "fields filter")
	status, creds := e.do(mfa, http.MethodPost, e.store("/apps/"+appID+"/credentials"), map[string]any{})
	require.Equal(t, http.StatusOK, status, "%v", creds)
	assert.Equal(t, apps.Sign([]byte(creds["client_secret"].(string)), body), req.Header.Get("X-Sooquna-Hmac-Sha256"), "HMAC of the raw body")

	status, logOut, _ := e.api(token, http.MethodGet, v1+"/webhooks/"+subID+"/deliveries", nil)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, logOut["data"], 1)
	d0 := logOut["data"].([]any)[0].(map[string]any)
	assert.Equal(t, true, d0["success"])
	status, resent, _ := e.api(token, http.MethodPost, v1+"/webhooks/"+subID+"/deliveries/"+d0["webhook_id"].(string)+"/resend", nil)
	require.Equal(t, http.StatusOK, status, "%v", resent)
	assert.Equal(t, 2, hooks.count())
	assert.Equal(t, hooks.got[0].Header.Get("X-Sooquna-Webhook-Id"), hooks.got[1].Header.Get("X-Sooquna-Webhook-Id"), "resends keep the id")
	status, tested, _ := e.api(token, http.MethodPost, v1+"/webhooks/"+subID+"/test", nil)
	require.Equal(t, http.StatusOK, status, "%v", tested)
	assert.Equal(t, true, tested["success"])

	// SSRF: private addresses are refused.
	status, out, _ = e.api(token, http.MethodPost, v1+"/webhooks", map[string]any{"topic": "products/update", "endpoint": "https://10.0.0.1/x"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	// An endpoint failing for 48 hours is turned off and the owner told.
	hooks.fail = true
	_, err := e.owner.Exec(ctx, `UPDATE webhook_subscriptions SET failure_since = now() - interval '49 hours' WHERE id = $1`, subID)
	require.NoError(t, err)
	e.createProduct(tshirt("Failing Tee"))
	e.drainEvents()
	e.deliverWebhooks()
	status, sub, _ = e.api(token, http.MethodGet, v1+"/webhooks/"+subID, nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "disabled", sub["status"])
	assert.Positive(t, e.messageCount(e.storeID.String(), "webhook_disabled"))
	status, sub, _ = e.api(token, http.MethodPost, v1+"/webhooks/"+subID+"/enable", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "active", sub["status"])
	hooks.fail = false

	// Store webhooks (Settings › Notifications) see everything and sign with
	// the store's signing key, shown before the first webhook exists.
	status, key := e.do(owner, http.MethodGet, e.store("/webhooks/signing-key"), nil)
	require.Equal(t, http.StatusOK, status, "%v", key)
	require.True(t, strings.HasPrefix(key["key"].(string), "whsec_"))
	status, keyAgain := e.do(owner, http.MethodGet, e.store("/webhooks/signing-key"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, key["key"], keyAgain["key"], "the key is stored, not made up per view")
	status, ssub := e.do(owner, http.MethodPost, e.store("/webhooks"), map[string]any{"topic": "customers/create", "endpoint": hooks.URL + "/customers"})
	require.Equal(t, http.StatusCreated, status, "%v", ssub)
	newCustomer := func(email string) (signature string, body []byte) {
		t.Helper()
		before := hooks.count()
		status, out := e.do(owner, http.MethodPost, e.store("/customers"), map[string]any{"first_name": "Noor", "email": email})
		require.Equal(t, http.StatusCreated, status, "%v", out)
		e.drainEvents()
		e.deliverWebhooks()
		require.Equal(t, before+1, hooks.count())
		last := hooks.count() - 1
		return hooks.got[last].Header.Get("X-Sooquna-Hmac-Sha256"), hooks.body[last]
	}
	sig, body := newCustomer("noor.hook@example.com")
	assert.Equal(t, apps.Sign([]byte(key["key"].(string)), body), sig)
	assert.Contains(t, string(body), "noor.hook@example.com", "the store's own webhook includes contact details")

	// Rotating: later deliveries are signed with the new key.
	status, rotated := e.do(owner, http.MethodPost, e.store("/webhooks/signing-key/rotate"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rotated)
	assert.NotEqual(t, key["key"], rotated["key"])
	assert.NotNil(t, rotated["rotated_at"])
	sig, body = newCustomer("noor.rotated@example.com")
	assert.Equal(t, apps.Sign([]byte(rotated["key"].(string)), body), sig)
	assert.Equal(t, 1, e.auditCount("webhook.signing_key_rotated"))

	// Orders older than 60 days need read_all_orders.
	status, oapp := e.do(mfa, http.MethodPost, e.store("/apps"), map[string]any{"name": "Reports", "scopes": []string{"read_orders"}})
	require.Equal(t, http.StatusCreated, status, "%v", oapp)
	otoken := oapp["tokens"].([]any)[0].(map[string]any)["value"].(string)
	variant := e.storeWithStock()
	order := e.codOrder(variant, 1)
	status, _, _ = e.api(otoken, http.MethodGet, v1+"/orders/"+order["id"].(string), nil)
	assert.Equal(t, http.StatusOK, status)
	_, err = e.owner.Exec(ctx, `UPDATE orders SET created_at = now() - interval '90 days' WHERE id = $1`, order["id"])
	require.NoError(t, err)
	status, _, _ = e.api(otoken, http.MethodGet, v1+"/orders/"+order["id"].(string), nil)
	assert.Equal(t, http.StatusNotFound, status, "older than 60 days")
	status, olist, _ := e.api(otoken, http.MethodGet, v1+"/orders", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, olist["data"])
	status, _ = e.do(mfa, http.MethodPut, e.store("/apps/"+oapp["id"].(string)), map[string]any{"name": "Reports",
		"scopes": []string{"read_orders", "read_all_orders"}, "version": oapp["version"]})
	require.Equal(t, http.StatusOK, status)
	status, _, _ = e.api(otoken, http.MethodGet, v1+"/orders/"+order["id"].(string), nil)
	assert.Equal(t, http.StatusOK, status, "with read_all_orders")

	// ---- bulk export ----
	e.svc.Apps.SetStorage(storage.New(s3test.New(t)))
	status, bulk, _ := e.api(token, http.MethodPost, v1+"/bulk-operations", map[string]any{"resource": "orders"})
	assert.Equal(t, http.StatusForbidden, status, "needs read_orders: %v", bulk)
	status, bulk, _ = e.api(token, http.MethodPost, v1+"/bulk-operations", map[string]any{"resource": "products"})
	require.Equal(t, http.StatusCreated, status, "%v", bulk)
	var raw []byte
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT args FROM river_job WHERE kind = 'apps.bulk' ORDER BY id DESC LIMIT 1`).Scan(&raw))
	var ba apps.BulkArgs
	require.NoError(t, json.Unmarshal(raw, &ba))
	require.NoError(t, (&apps.BulkWorker{Apps: e.svc.Apps}).Work(ctx, &river.Job[apps.BulkArgs]{Args: ba}))
	status, bulk, _ = e.api(token, http.MethodGet, v1+"/bulk-operations/"+bulk["id"].(string), nil)
	require.Equal(t, http.StatusOK, status, "%v", bulk)
	require.Equal(t, "completed", bulk["status"], "%v", bulk)
	assert.Equal(t, float64(4), bulk["object_count"])
	assert.NotEmpty(t, bulk["url"])

	// Revoking the token ends access.
	tokID := app["tokens"].([]any)[0].(map[string]any)["id"].(string)
	status, _ = e.do(mfa, http.MethodPost, e.store("/apps/"+appID+"/tokens/"+tokID+"/revoke"), nil)
	require.Equal(t, http.StatusNoContent, status)
	status, _, _ = e.api(token, http.MethodGet, v1+"/products", nil)
	assert.Equal(t, http.StatusUnauthorized, status)

	// The OpenAPI document matches the committed contract.
	status, doc, _ := e.api("", http.MethodGet, v1+"/openapi.json", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, doc["paths"], "/products")
	checkSnapshot(t, apps.OpenAPI(e.reg, APIPrefix, apps.CurrentVersion, "https://api.sooquna.com"))
}

// checkSnapshot compares the public API's surface with api/public-admin-<v>.json
// (UPDATE_SNAPSHOTS=1 rewrites it).
func checkSnapshot(t *testing.T, doc map[string]any) {
	t.Helper()
	got, err := json.MarshalIndent(doc, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	file := "../../api/public-admin-" + apps.CurrentVersion + ".json"
	if os.Getenv("UPDATE_SNAPSHOTS") != "" {
		require.NoError(t, os.MkdirAll("../../api", 0o755))
		require.NoError(t, os.WriteFile(file, got, 0o644)) //nolint:gosec // committed contract file
		return
	}
	want, err := os.ReadFile(file)
	require.NoError(t, err, "run with UPDATE_SNAPSHOTS=1 to create %s", file)
	assert.JSONEq(t, string(want), string(got), "the public API changed: review it, then run the test with UPDATE_SNAPSHOTS=1")
}

func TestPartnerAppInstall(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	mfa := stepped(e.ownerID)
	dev := e.user("dev@agency.example", true)
	var org string
	require.NoError(t, e.owner.QueryRow(ctx, `INSERT INTO organizations (id, type, name, referral_code, partner_status)
		VALUES (gen_random_uuid(), 'partner', 'Agency', 'AGENCY1', 'approved') RETURNING id::text`).Scan(&org))
	_, err := e.owner.Exec(ctx, `INSERT INTO organization_members (org_id, user_id, role) VALUES ($1, $2, 'owner')`, org, dev)
	require.NoError(t, err)

	status, out := e.do(plain(e.ownerID), http.MethodPost, "/admin/v1/partners/"+org+"/apps", map[string]any{"name": "x"})
	assert.Equal(t, http.StatusNotFound, status, "not a member: %v", out)
	status, papp := e.do(plain(dev), http.MethodPost, "/admin/v1/partners/"+org+"/apps", map[string]any{"name": "Odoo connector",
		"developer_email": "dev@agency.example", "redirect_urls": []string{"https://agency.example/callback"},
		"scopes": []string{"read_products", "write_orders"}})
	require.Equal(t, http.StatusCreated, status, "%v", papp)
	clientID, secret := papp["client_id"].(string), papp["client_secret"].(string)
	assert.Contains(t, papp["install_url"], "client_id="+clientID)

	// The merchant reviews and approves.
	q := url.Values{"client_id": {clientID}, "scope": {"read_products"}, "redirect_uri": {"https://agency.example/callback"}}
	status, info := e.do(mfa, http.MethodGet, e.store("/apps/install-info?"+q.Encode()), nil)
	require.Equal(t, http.StatusOK, status, "%v", info)
	assert.Equal(t, "Odoo connector", info["name"])
	assert.Len(t, info["scopes"], 1)
	status, out = e.do(mfa, http.MethodPost, e.store("/apps/install"), map[string]any{"client_id": clientID, "scope": "read_products",
		"redirect_uri": "https://evil.example/cb"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(mfa, http.MethodPost, e.store("/apps/install"), map[string]any{"client_id": clientID, "scope": "read_products",
		"redirect_uri": "https://agency.example/callback", "state": "xyz"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	redirect, err := url.Parse(out["redirect"].(string))
	require.NoError(t, err)
	assert.Equal(t, "xyz", redirect.Query().Get("state"))
	assert.Equal(t, "shop", redirect.Query().Get("store"))
	code := redirect.Query().Get("code")

	// The partner's server exchanges the code.
	exchange := func(secret, code string) (int, map[string]any) {
		body, _ := json.Marshal(map[string]string{"client_id": clientID, "client_secret": secret, "code": code})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/oauth/access_token", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	status, out = exchange("wrong", code)
	assert.Equal(t, http.StatusUnauthorized, status, "%v", out)
	status, tok := exchange(secret, code)
	require.Equal(t, http.StatusOK, status, "%v", tok)
	assert.Equal(t, "read_products", tok["scope"])
	status, out = exchange(secret, code)
	assert.Equal(t, http.StatusBadRequest, status, "codes are single-use: %v", out)
	status, list, _ := e.api(tok["access_token"].(string), http.MethodGet, v1+"/products", nil)
	assert.Equal(t, http.StatusOK, status, "%v", list)

	// Uninstalling ends the token.
	status, appsList := e.do(mfa, http.MethodGet, e.store("/apps"), nil)
	require.Equal(t, http.StatusOK, status)
	installed := appsList["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "partner", installed["kind"])
	status, _ = e.do(mfa, http.MethodDelete, e.store("/apps/"+installed["id"].(string)), nil)
	require.Equal(t, http.StatusNoContent, status)
	status, _, _ = e.api(tok["access_token"].(string), http.MethodGet, v1+"/products", nil)
	assert.Equal(t, http.StatusUnauthorized, status)
}

// TestScopeContract: for every public route and every scope, a token with
// only that scope gets in exactly when the scope covers the route's
// resource (write routes need write_), and the scope's permissions cover
// the route's declared permission.
func TestScopeContract(t *testing.T) {
	e := newEnv(t)
	routes := 0
	for _, rt := range e.reg.Routes() {
		method, full, _ := strings.Cut(rt, " ")
		if !strings.HasPrefix(full, APIPrefix+"/") {
			continue
		}
		p := strings.TrimPrefix(full, APIPrefix)
		resource, ok := apps.RouteResource(method, p)
		if !ok {
			continue
		}
		routes++
		write := method != http.MethodGet
		d, _ := e.reg.Lookup(method, full)
		for _, scope := range authz.ScopeKeys() {
			want := authz.HasScope([]string{scope}, resource, write)
			ctx := apps.WithCaller(context.Background(), apps.Caller{Scopes: []string{scope}})
			passed := false
			h := apps.RequireScope(resource, write)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { passed = true }))
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, method, p, nil))
			assert.Equal(t, want, passed, "%s %s with %s", method, p, scope)
			if want && d.Permission != "" {
				assert.Contains(t, authz.ScopePermissionsFor([]string{scope}, write), d.Permission, "%s %s: %s doesn't grant %s", method, p, scope, d.Permission)
			}
		}
	}
	assert.Greater(t, routes, 150)
}

func TestAPIVersionDeprecation(t *testing.T) {
	e := newEnv(t)
	mfa := stepped(e.ownerID)
	old := apps.Version{Name: "2025-10", Released: time.Now().AddDate(-1, 0, 0), Sunset: time.Now().AddDate(0, 0, 30)}
	apps.Versions = append(apps.Versions, old)
	t.Cleanup(func() { apps.Versions = apps.Versions[:len(apps.Versions)-1] })
	status, app := e.do(mfa, http.MethodPost, e.store("/apps"), map[string]any{"name": "Old", "scopes": []string{"read_products"}, "api_version": "2025-10"})
	require.Equal(t, http.StatusCreated, status, "%v", app)
	token := app["tokens"].([]any)[0].(map[string]any)["value"].(string)
	status, _, hdr := e.api(token, http.MethodGet, "/admin/api/2025-10/products", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "2025-10", hdr.Get("X-Sooquna-API-Version"))
	assert.NotEmpty(t, hdr.Get("Deprecation"))
	assert.Equal(t, old.Sunset.UTC().Format(http.TimeFormat), hdr.Get("Sunset"))
	assert.Contains(t, hdr.Get("Link"), `rel="deprecation"`)
	_, _, hdr = e.api(token, http.MethodGet, v1+"/products", nil)
	assert.Empty(t, hdr.Get("Deprecation"))
}

func TestWrongTokensBlockTheAddress(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	_, app := e.do(stepped(e.ownerID), http.MethodPost, e.store("/apps"), map[string]any{"name": "ERP", "scopes": []string{"read_products"}})
	token := app["tokens"].([]any)[0].(map[string]any)["value"].(string)

	for i := range 20 {
		status, out, _ := e.api(apps.PrefixAdmin+"guess"+strconv.Itoa(i), http.MethodGet, v1+"/products", nil)
		require.Equal(t, http.StatusUnauthorized, status, "guess %d: %v", i, out)
	}
	status, out, hdr := e.api("not-even-a-token", http.MethodGet, v1+"/products", nil)
	assert.Equal(t, http.StatusUnauthorized, status, "the 21st wrong token is refused and blocks the address: %v", out)
	status, out, hdr = e.api(token, http.MethodGet, v1+"/products", nil)
	assert.Equal(t, http.StatusTooManyRequests, status, "blocked, even with a valid token: %v", out)
	assert.Equal(t, "too_many_invalid_tokens", out["code"])
	assert.NotEmpty(t, hdr.Get("Retry-After"))
}
