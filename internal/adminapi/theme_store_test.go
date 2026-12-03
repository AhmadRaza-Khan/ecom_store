package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
	"github.com/sooquna/sooquna/internal/themestore"
	"github.com/sooquna/sooquna/themes"
)

// themeZip: Sahil renamed as a partner's theme, with edits.
func themeZip(t *testing.T, version string, license bool, edit func(themepkg.Files)) []byte {
	t.Helper()
	f, err := themepkg.ReadFS(themes.FS, "sahil")
	require.NoError(t, err)
	m := map[string]any{}
	require.NoError(t, json.Unmarshal(f["theme.json"], &m))
	m["name"], m["version"] = "Noor", version
	delete(m, "default")
	if !license {
		delete(m, "license")
	}
	f["theme.json"], _ = json.Marshal(m)
	if edit != nil {
		edit(f)
	}
	var buf bytes.Buffer
	require.NoError(t, themepkg.WriteZip(&buf, f))
	return buf.Bytes()
}

// rawAs posts a non-JSON body as a user.
func (e *env) rawAs(user uuid.UUID, method, path, ctype string, body []byte) (int, map[string]any) {
	e.t.Helper()
	req := httptest.NewRequestWithContext(e.t.Context(), method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("X-Test-User", user.String())
	req.Header.Set("X-Test-AMR", "pwd")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestThemeStore(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := plain(e.ownerID)
	ts := e.svc.ThemeStore
	gw := newFakeBillingGateway()
	e.svc.Billing.UseGateway(billing.Config{AdminURL: "https://admin.sooquna.test", APIURL: "https://api.sooquna.test"}, gw)

	// A partner with a development store for the demo.
	dev := e.user("dev@themes.example", true)
	var org string
	require.NoError(t, e.owner.QueryRow(ctx, `INSERT INTO organizations (id, type, name, referral_code, partner_status)
		VALUES (gen_random_uuid(), 'partner', 'Noor Themes', 'NOOR1', 'approved') RETURNING id::text`).Scan(&org))
	_, err := e.owner.Exec(ctx, `INSERT INTO organization_members (org_id, user_id, role) VALUES ($1, $2, 'owner')`, org, dev)
	require.NoError(t, err)
	demo := uuid.New()
	_, err = e.owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency, org_id, is_development)
		VALUES ($1, 'noor-demo', 'Noor demo', 'active', 'QA', 'QAR', $2, true)`, demo, org)
	require.NoError(t, err)
	partner := "/admin/v1/partners/" + org + "/themes"
	listing := map[string]any{"handle": "noor", "name": "Noor", "tagline": "Light, fast and Arabic first.", "price_minor": 15000,
		"industries": []string{"fashion", "beauty"}, "catalog_size": "medium", "features": []string{"rtl_native", "cart_drawer"},
		"presets": []map[string]any{{"name": "Default", "demo_store_id": demo}}, "docs_url": "https://themes.example/noor",
		"support_email": "help@themes.example"}

	// ---- The partner lists a theme. ----
	status, out := e.do(owner, http.MethodPost, partner, listing)
	assert.Equal(t, http.StatusNotFound, status, "not a member: %v", out)
	bad := map[string]any{}
	for k, v := range listing {
		bad[k] = v
	}
	bad["presets"] = []map[string]any{{"name": "Default", "demo_store_id": e.storeID}}
	status, out = e.do(plain(dev), http.MethodPost, partner, bad)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Contains(t, jsonOf(out), "organization's stores")
	bad["presets"], bad["handle"] = listing["presets"], "sahil"
	status, out = e.do(plain(dev), http.MethodPost, partner, bad)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a library theme's key: %v", out)
	status, out = e.do(plain(dev), http.MethodPost, partner, listing)
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, "draft", out["status"])
	id := out["id"].(string)
	assert.Equal(t, "https://noor-demo.sooquna.test", strings.TrimRight(out["presets"].([]any)[0].(map[string]any)["demo_url"].(string), "/"))

	// A version that fails the automated checks is refused, with each failure.
	status, out = e.rawAs(dev, http.MethodPost, partner+"/"+id+"/versions?changelog=First", "application/zip", themeZip(t, "1.0.0", false, nil))
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Equal(t, "theme_review_failed", out["code"])
	assert.Contains(t, jsonOf(out), "checks.license")
	// One that passes waits for review; only one at a time.
	status, out = e.rawAs(dev, http.MethodPost, partner+"/"+id+"/versions?changelog="+url.QueryEscape("First release"), "application/zip",
		themeZip(t, "1.0.0", true, nil))
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, "pending", out["status"])
	v1 := out["id"].(string)
	status, out = e.rawAs(dev, http.MethodPost, partner+"/"+id+"/versions?changelog=x", "application/zip", themeZip(t, "1.0.1", true, nil))
	assert.Equal(t, http.StatusConflict, status, "%v", out)

	// In review: not in the store, not installable.
	status, _ = e.do(owner, http.MethodGet, e.store("/theme-store/listings/noor"), nil)
	assert.Equal(t, http.StatusNotFound, status)
	status, out = e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"key": "noor"})
	assert.NotEqual(t, http.StatusCreated, status, "%v", out)

	// ---- Sooquna reviews it. ----
	vid := uuid.MustParse(v1)
	_, err = ts.Decide(ctx, vid, themestore.Decision{}, "ops:test")
	assert.Error(t, err, "rejecting needs notes")
	_, err = ts.Decide(ctx, vid, themestore.Decision{Approve: true, LighthouseMobile: 70, ArabicQuality: true, DemoOK: true}, "ops:test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Lighthouse")
	v, err := ts.Decide(ctx, vid, themestore.Decision{Approve: true, LighthouseMobile: 91, ArabicQuality: true, DemoOK: true}, "ops:test")
	require.NoError(t, err)
	assert.Equal(t, "approved", v.Status)

	// ---- A merchant browses. ----
	status, out = e.do(owner, http.MethodGet, e.store("/theme-store/listings?price=paid"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	data := out["data"].([]any)
	require.Len(t, data, 1)
	noor := data[0].(map[string]any)
	assert.Equal(t, "noor", noor["handle"])
	assert.Equal(t, "Noor Themes", noor["partner"])
	assert.Equal(t, "1.0.0", noor["latest_version"])
	assert.Equal(t, false, noor["licensed"])
	assert.Equal(t, float64(0), noor["revenue_share_percent"], "not shown to stores")
	status, out = e.do(owner, http.MethodGet, e.store("/theme-store/listings?price=free&sort=rating"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["data"], 4, "Sooquna's own themes")
	status, out = e.do(owner, http.MethodGet, e.store("/theme-store/listings?industry=beauty&catalog_size=medium"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	handles := []string{}
	for _, l := range out["data"].([]any) {
		handles = append(handles, l.(map[string]any)["handle"].(string))
	}
	sort.Strings(handles)
	assert.Equal(t, []string{"noor", "sahil"}, handles, "Anbar is for small catalogues")
	status, out = e.do(as{}, http.MethodGet, "/public/v1/theme-store/listings/noor", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "First release", out["versions"].([]any)[0].(map[string]any)["changelog"])

	// Free themes install; a paid one needs a license.
	status, out = e.do(owner, http.MethodPost, e.store("/theme-store/listings/anbar/install"), nil)
	require.Equal(t, http.StatusCreated, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/theme-store/listings/noor/install"), nil)
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	assert.Equal(t, "theme_not_licensed", out["code"])
	status, out = e.do(owner, http.MethodPut, e.store("/theme-store/listings/noor/review"), map[string]any{"rating": 5})
	assert.Equal(t, http.StatusForbidden, status, "only stores that have it review it: %v", out)

	// ---- It buys the theme. ----
	buy := func() string {
		t.Helper()
		status, out := e.do(owner, http.MethodPost, e.store("/theme-store/listings/noor/purchase"), nil)
		require.Equal(t, http.StatusCreated, status, "%v", out)
		co := out["id"].(string)
		_, req := gw.payOneOff()
		assert.Equal(t, int64(15000), req.AmountMinor, "no tax configured in tests")
		assert.Contains(t, req.ReturnURL, "/store/shop/storefront/themes/store/noor?checkout="+co)
		status, out = e.do(owner, http.MethodGet, e.store("/theme-store/checkouts/"+co), nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		require.Equal(t, "paid", out["status"])
		return co
	}
	buy()
	status, out = e.do(owner, http.MethodPost, e.store("/theme-store/listings/noor/purchase"), nil)
	assert.Equal(t, http.StatusConflict, status, "bought already: %v", out)
	var earned int64
	var payableAfter time.Time
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT amount_minor, payable_after FROM partner_earnings WHERE source = 'theme' AND store_id = $1`,
		e.storeID).Scan(&earned, &payableAfter))
	assert.Equal(t, int64(12000), earned, "80% of 150.00")
	assert.WithinDuration(t, time.Now().Add(15*24*time.Hour), payableAfter, time.Hour, "after the refund window")
	var invKind string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT kind FROM platform_invoices WHERE store_id = $1 ORDER BY created_at DESC LIMIT 1`, e.storeID).Scan(&invKind))
	assert.Equal(t, "purchase", invKind)

	// The theme is added to the store by a job.
	install := func() {
		t.Helper()
		var n int
		require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'themestore.install' AND state = 'available'`).Scan(&n))
		require.Equal(t, 1, n)
		w := &themestore.InstallWorker{Store: ts}
		require.NoError(t, w.Work(ctx, &river.Job[themestore.InstallArgs]{Args: themestore.InstallArgs{StoreID: e.storeID, Key: "noor"}}))
		_, err := e.owner.Exec(ctx, `DELETE FROM river_job WHERE kind = 'themestore.install'`)
		require.NoError(t, err)
	}
	install()
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM themes WHERE store_id = $1 AND library_key = 'noor'`, e.storeID))
	status, out = e.do(owner, http.MethodGet, e.store("/theme-store/listings/noor"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, out["licensed"])
	assert.Equal(t, true, out["installed"])

	// Reviews, and the partner's reply.
	status, out = e.do(owner, http.MethodPut, e.store("/theme-store/listings/noor/review"), map[string]any{"rating": 6})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(owner, http.MethodPut, e.store("/theme-store/listings/noor/review"), map[string]any{"rating": 4, "body": "Lovely in Arabic."})
	require.Equal(t, http.StatusOK, status, "%v", out)
	rid := out["id"].(string)
	status, out = e.do(plain(dev), http.MethodPut, partner+"/"+id+"/reviews/"+rid+"/reply", map[string]any{"reply": "Thank you!"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(as{}, http.MethodGet, "/public/v1/theme-store/listings/noor", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(4), out["rating"])
	assert.Equal(t, "Thank you!", out["reviews"].([]any)[0].(map[string]any)["partner_reply"])
	require.NoError(t, ts.HideReview(ctx, uuid.MustParse(rid), true))
	_, out = e.do(as{}, http.MethodGet, "/public/v1/theme-store/listings/noor", nil)
	assert.Equal(t, float64(0), out["review_count"], "hidden by ops")

	// ---- A refund: never published, within the window. ----
	status, out = e.do(owner, http.MethodGet, e.store("/theme-store/licenses"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	lic := out["data"].([]any)[0].(map[string]any)
	require.NotNil(t, lic["refundable_until"])
	status, out = e.do(owner, http.MethodPost, e.store("/theme-store/licenses/"+lic["id"].(string)+"/refund"), map[string]any{"reason": "Not for us"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotNil(t, out["refunded_at"])
	assert.Equal(t, 0, e.count(`SELECT count(*) FROM themes WHERE store_id = $1 AND library_key = 'noor'`, e.storeID), "copies removed")
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM partner_earnings WHERE source = 'theme' AND store_id = $1 AND status = 'reversed'`, e.storeID))
	refunds, err := e.svc.Billing.PendingRefunds(ctx)
	require.NoError(t, err)
	require.Len(t, refunds, 1)
	require.NoError(t, e.svc.Billing.MarkRefundPaid(ctx, uuid.UUID(refunds[0]["id"].([16]uint8)), "SC-RF-1", "ops:test"))
	status, out = e.do(owner, http.MethodPost, e.store("/theme-store/listings/noor/install"), nil)
	assert.Equal(t, http.StatusForbidden, status, "the license ended: %v", out)

	// ---- Bought again and published: no refund any more. ----
	buy()
	install()
	var themeID string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT id::text FROM themes WHERE store_id = $1 AND library_key = 'noor'`, e.storeID).Scan(&themeID))
	snippets := []string{}
	f, err := themepkg.ReadFS(themes.FS, "sahil")
	require.NoError(t, err)
	for _, p := range f.Paths() {
		if strings.HasPrefix(p, "snippets/") && strings.HasSuffix(p, ".liquid") {
			snippets = append(snippets, p)
		}
	}
	sort.Strings(snippets)
	require.GreaterOrEqual(t, len(snippets), 3)
	mine, theirs, both := snippets[0], snippets[1], snippets[2]
	for _, p := range []string{mine, both} {
		status, out = e.do(owner, http.MethodPut, e.store("/themes/"+themeID+"/file"), map[string]any{"path": p,
			"content": string(f[p]) + "\n{% comment %}merchant{% endcomment %}"})
		require.Equal(t, http.StatusOK, status, "%v", out)
	}
	status, out = e.do(owner, http.MethodPost, e.store("/themes/"+themeID+"/publish"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/theme-store/licenses"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	lic = out["data"].([]any)[0].(map[string]any)
	assert.NotNil(t, lic["published_at"])
	assert.Nil(t, lic["refundable_until"])
	status, out = e.do(owner, http.MethodPost, e.store("/theme-store/licenses/"+lic["id"].(string)+"/refund"), map[string]any{})
	assert.Equal(t, http.StatusConflict, status, "%v", out)

	// ---- An update: approved versions only, merged with the merchant's edits. ----
	status, _ = e.do(owner, http.MethodGet, e.store("/themes/"+themeID+"/update"), nil)
	assert.Equal(t, http.StatusConflict, status, "on the latest version")
	status, out = e.rawAs(dev, http.MethodPost, partner+"/"+id+"/versions?changelog="+url.QueryEscape("Faster header"), "application/zip",
		themeZip(t, "1.1.0", true, func(f themepkg.Files) {
			f[theirs] = append(f[theirs], []byte("\n{% comment %}partner{% endcomment %}")...)
			f[both] = append(f[both], []byte("\n{% comment %}partner{% endcomment %}")...)
		}))
	require.Equal(t, http.StatusCreated, status, "%v", out)
	v2 := uuid.MustParse(out["id"].(string))
	status, _ = e.do(owner, http.MethodGet, e.store("/themes/"+themeID+"/update"), nil)
	assert.Equal(t, http.StatusConflict, status, "in review: no update yet")
	_, err = ts.Decide(ctx, v2, themestore.Decision{Approve: true, LighthouseMobile: 90, ArabicQuality: true, DemoOK: true}, "ops:test")
	require.NoError(t, err)
	status, out = e.do(owner, http.MethodGet, e.store("/themes/"+themeID+"/update"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "1.0.0", out["from"])
	assert.Equal(t, "1.1.0", out["to"])
	assert.Equal(t, "Faster header", out["versions"].([]any)[0].(map[string]any)["changelog"])
	status, out = e.do(owner, http.MethodPost, e.store("/themes/"+themeID+"/update"), nil)
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, []any{map[string]any{"path": both, "reason": "code_replaced"}}, out["conflicts"])
	updated := out["theme"].(map[string]any)["id"].(string)
	read := func(p string) string {
		t.Helper()
		status, out := e.do(owner, http.MethodGet, e.store("/themes/"+updated+"/file?path="+url.QueryEscape(p)), nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		return out["content"].(string)
	}
	assert.Contains(t, read(mine), "merchant", "kept the merchant's edit")
	assert.Contains(t, read(theirs), "partner", "took the new version")
	assert.Contains(t, read(both), "partner")

	// ---- Delisted: gone from the store, kept by stores that have it. ----
	_, err = ts.SetStatus(ctx, uuid.MustParse(id), "delisted", "Unsupported")
	require.NoError(t, err)
	_, out = e.do(as{}, http.MethodGet, "/public/v1/theme-store/listings", nil)
	for _, l := range out["data"].([]any) {
		assert.NotEqual(t, "noor", l.(map[string]any)["handle"])
	}
	status, _ = e.do(owner, http.MethodGet, e.store("/theme-store/listings/noor"), nil)
	assert.Equal(t, http.StatusOK, status, "the store owns it")
	status, out = e.do(owner, http.MethodPost, e.store("/theme-store/listings/noor/install"), nil)
	assert.Equal(t, http.StatusCreated, status, "licensed stores keep installing it: %v", out)

	// Partner dashboard: sales and versions.
	status, out = e.do(plain(dev), http.MethodGet, partner, nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	pl := out["data"].([]any)[0].(map[string]any)
	assert.Equal(t, float64(1), pl["sales"], "one active license")
	assert.Equal(t, float64(12000), pl["earned_minor"], "the refunded sale doesn't count")
	assert.Len(t, pl["versions"], 2)
	status, out = e.do(plain(dev), http.MethodGet, partner+"/sales", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["data"], 2)

	// A development store tries paid themes free.
	_, err = e.owner.Exec(ctx, `UPDATE stores SET is_development = true WHERE id = $1`, e.storeID)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `UPDATE theme_licenses SET refunded_at = now() WHERE store_id = $1`, e.storeID)
	require.NoError(t, err)
	require.NoError(t, e.resolver.InvalidateStore(ctx, e.storeID))
	_, err = ts.SetStatus(ctx, uuid.MustParse(id), "listed", "")
	require.NoError(t, err)
	status, out = e.do(owner, http.MethodPost, e.store("/theme-store/listings/noor/install"), nil)
	assert.Equal(t, http.StatusCreated, status, "%v", out)
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
