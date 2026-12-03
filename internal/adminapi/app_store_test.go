package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/billing"
)

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x += 7 {
		img.Set(x, x%h, color.RGBA{R: 200, A: 255})
	}
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, img))
	return b.Bytes()
}

// The App Store (specs-v2/43 §6, pass 5): a partner lists an app after
// review, merchants find, install and review it, the app charges through
// the Billing API with the merchant's approval, the month's charges are
// billed on the apps bill and the developer earns their share when it's
// paid; a release asking for more access is reviewed again; the kill
// switch revokes the app's tokens and ends its charges.
func TestAppStoreAndCharges(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	mfa := stepped(e.ownerID)
	owner := plain(e.ownerID)
	a := e.svc.Apps
	gw := newFakeBillingGateway()
	e.svc.Billing.UseGateway(billing.Config{AdminURL: "https://admin.sooquna.test", APIURL: "https://api.sooquna.test"}, gw)

	// ---- A partner app, released. ----
	dev := e.user("store@agency.example", true)
	var org string
	require.NoError(t, e.owner.QueryRow(ctx, `INSERT INTO organizations (id, type, name, referral_code, partner_status)
		VALUES (gen_random_uuid(), 'partner', 'Souq Apps', 'SOUQAPPS', 'approved') RETURNING id::text`).Scan(&org))
	_, err := e.owner.Exec(ctx, `INSERT INTO organization_members (org_id, user_id, role) VALUES ($1, $2, 'owner')`, org, dev)
	require.NoError(t, err)
	base := "/admin/v1/partners/" + org + "/apps"
	status, out := e.do(plain(dev), http.MethodPost, base, map[string]any{"name": "Loyal Lines", "handle": "loyal-lines",
		"developer_email": "store@agency.example", "redirect_urls": []string{"https://agency.example/callback"}, "scopes": []string{"read_products"},
		"distribution": "public"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "public comes from review: %v", out)
	status, papp := e.do(plain(dev), http.MethodPost, base, map[string]any{"name": "Loyal Lines", "handle": "loyal-lines",
		"developer_email": "store@agency.example", "redirect_urls": []string{"https://agency.example/callback"}, "scopes": []string{"read_products"}})
	require.Equal(t, http.StatusCreated, status, "%v", papp)
	appID, clientID, secret := papp["id"].(string), papp["client_id"].(string), papp["client_secret"].(string)
	appPath := base + "/" + appID
	manifest := func(v string, scopes string) string {
		return `name = "Loyal Lines"
handle = "loyal-lines"
version = "` + v + `"
app_url = "https://agency.example/app"
redirect_urls = ["https://agency.example/callback"]
scopes = [` + scopes + `]
api_version = "2026-10"
embedded = true
`
	}
	status, ver1 := e.rawAs(dev, http.MethodPost, appPath+"/versions?release=true", "application/zip", appBundle(t, manifest("1.0.0", `"read_products"`), nil))
	require.Equal(t, http.StatusCreated, status, "%v", ver1)

	// ---- The listing: checks, then review. ----
	status, l := e.do(plain(dev), http.MethodGet, appPath+"/listing", nil)
	require.Equal(t, http.StatusOK, status, "%v", l)
	assert.Equal(t, "draft", l["status"])
	failing := map[string]bool{}
	for _, c := range l["checks"].([]any) {
		c := c.(map[string]any)
		if c["status"] == "fail" {
			failing[c["key"].(string)] = true
		}
	}
	assert.True(t, failing["icon"] && failing["description"] && failing["privacy"], "%v", l["checks"])
	status, out = e.do(plain(dev), http.MethodPost, appPath+"/listing/submit", map[string]any{})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	status, l = e.do(plain(dev), http.MethodPut, appPath+"/listing", map[string]any{"tagline": "Points and rewards for your regulars",
		"description": "Loyal Lines gives your customers points on every order and rewards they redeem at checkout. Set the earning rate, " +
			"choose the rewards and watch repeat orders grow.", "categories": []string{"marketing", "conversion"}, "languages": []string{"en"},
		"support_email": "help@agency.example", "privacy_url": "https://agency.example/privacy", "video_url": "https://evil.example/v",
		"plans": []any{map[string]any{"name": "Basic", "kind": "recurring", "price_minor": 3000, "features": []string{"Points"}}}, "version": 0})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "videos from YouTube or Vimeo: %v", l)
	status, l = e.do(plain(dev), http.MethodPut, appPath+"/listing", map[string]any{"tagline": "Points and rewards for your regulars",
		"description": "Loyal Lines gives your customers points on every order and rewards they redeem at checkout. Set the earning rate, " +
			"choose the rewards and watch repeat orders grow.", "categories": []string{"marketing", "conversion"}, "languages": []string{"en"},
		"support_email": "help@agency.example", "privacy_url": "https://agency.example/privacy", "video_url": "https://www.youtube.com/watch?v=abc",
		"plans": []any{map[string]any{"name": "Basic", "kind": "recurring", "price_minor": 3000, "features": []string{"Points"}}}, "version": 0})
	require.Equal(t, http.StatusOK, status, "%v", l)
	status, out = e.rawAs(dev, http.MethodPost, appPath+"/listing/images?kind=icon", "image/png", pngOf(t, 300, 200))
	assert.Equal(t, http.StatusUnprocessableEntity, status, "icons are square: %v", out)
	status, icon := e.rawAs(dev, http.MethodPost, appPath+"/listing/images?kind=icon", "image/png", pngOf(t, 256, 256))
	require.Equal(t, http.StatusCreated, status, "%v", icon)
	status, out = e.rawAs(dev, http.MethodPost, appPath+"/listing/images?kind=screenshot&alt=Rewards", "image/png", pngOf(t, 1280, 720))
	require.Equal(t, http.StatusCreated, status, "%v", out)
	status, sub := e.do(plain(dev), http.MethodPost, appPath+"/listing/submit", map[string]any{"message": "First listing"})
	require.Equal(t, http.StatusCreated, status, "%v", sub)
	assert.Equal(t, "pending", sub["status"])
	status, out = e.do(plain(dev), http.MethodPost, appPath+"/listing/submit", map[string]any{})
	assert.Equal(t, http.StatusConflict, status, "one at a time: %v", out)

	// Not public yet.
	status, out = e.do(owner, http.MethodGet, e.store("/app-store/listings"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Empty(t, out["data"])

	// Sooquna reviews it.
	queue, err := a.OpsSubmissions(ctx, "")
	require.NoError(t, err)
	require.Len(t, queue, 1)
	subID := uuid.MustParse(sub["id"].(string))
	_, err = a.DecideSubmission(ctx, subID, apps.SubmissionDecision{Approve: true}, "ops:reviewer@sooquna.com")
	require.ErrorContains(t, err, "review")
	_, err = a.DecideSubmission(ctx, subID, apps.SubmissionDecision{Approve: true, InstallOK: true, ListingOK: true, DataUseOK: true},
		"ops:reviewer@sooquna.com")
	require.NoError(t, err)
	var dist string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT distribution FROM partner_apps WHERE id = $1`, appID).Scan(&dist))
	assert.Equal(t, "public", dist)

	// ---- Merchants find it. ----
	status, out = e.do(owner, http.MethodGet, e.store("/app-store/listings?q=points&category=marketing"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	require.Len(t, out["data"], 1)
	found := out["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "loyal-lines", found["handle"])
	assert.Equal(t, "Souq Apps", found["developer"])
	assert.Equal(t, false, found["free"])
	require.NotNil(t, found["icon"])
	status, out = e.do(owner, http.MethodGet, e.store("/app-store/listings?category=finance"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, out["data"])
	status, detail := e.do(owner, http.MethodGet, e.store("/app-store/listings/loyal-lines"), nil)
	require.Equal(t, http.StatusOK, status, "%v", detail)
	listing := detail["listing"].(map[string]any)
	assert.Equal(t, false, listing["installed"])
	assert.Equal(t, "read_products", listing["data_access"].([]any)[0].(map[string]any)["key"])
	assert.Contains(t, listing["install_url"], "client_id="+clientID)
	assert.Len(t, listing["screenshots"], 1)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/public/v1/app-store/images/"+icon["id"].(string), nil)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "image/png", rec.Header().Get("Content-Type"))
	assert.Equal(t, "default-src 'none'", rec.Header().Get("Content-Security-Policy"))

	status, out = e.do(mfa, http.MethodPut, e.store("/app-store/listings/loyal-lines/review"), map[string]any{"rating": 5, "body": "Great"})
	assert.Equal(t, http.StatusForbidden, status, "installed stores review: %v", out)

	// ---- It installs it, with a token for the app. ----
	q := url.Values{"client_id": {clientID}, "scope": {"read_products"}, "redirect_uri": {"https://agency.example/callback"}}
	status, out = e.do(mfa, http.MethodPost, e.store("/apps/install"), map[string]any{"client_id": clientID, "scope": q.Get("scope"),
		"redirect_uri": q.Get("redirect_uri"), "state": "s"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	redirect, err := url.Parse(out["redirect"].(string))
	require.NoError(t, err)
	body, _ := json.Marshal(map[string]string{"client_id": clientID, "client_secret": secret, "code": redirect.Query().Get("code")})
	req = httptest.NewRequestWithContext(ctx, http.MethodPost, "/admin/oauth/access_token", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var tok map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &tok))
	token := tok["access_token"].(string)

	// ---- Reviews. ----
	status, rv := e.do(mfa, http.MethodPut, e.store("/app-store/listings/loyal-lines/review"), map[string]any{"rating": 4, "body": "Easy to set up"})
	require.Equal(t, http.StatusOK, status, "%v", rv)
	status, rv = e.do(mfa, http.MethodPut, e.store("/app-store/listings/loyal-lines/review"), map[string]any{"rating": 5, "body": "Easy to set up"})
	require.Equal(t, http.StatusOK, status, "%v", rv)
	status, out = e.do(plain(dev), http.MethodPut, appPath+"/reviews/"+rv["id"].(string)+"/reply", map[string]any{"reply": "Thank you!"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, detail = e.do(owner, http.MethodGet, e.store("/app-store/listings/loyal-lines"), nil)
	require.Equal(t, http.StatusOK, status)
	listing = detail["listing"].(map[string]any)
	assert.Equal(t, true, listing["installed"])
	assert.Equal(t, float64(5), listing["rating"])
	assert.Equal(t, float64(1), listing["review_count"])
	assert.Equal(t, "Thank you!", listing["my_review"].(map[string]any)["reply"])
	require.NoError(t, a.SetReviewHidden(ctx, uuid.MustParse(rv["id"].(string)), true, "ops:mod@sooquna.com"))
	_, detail = e.do(owner, http.MethodGet, e.store("/app-store/listings/loyal-lines"), nil)
	assert.Empty(t, detail["reviews"], "hidden by Sooquna")
	require.NoError(t, a.SetReviewHidden(ctx, uuid.MustParse(rv["id"].(string)), false, "ops:mod@sooquna.com"))

	// The badge needs what it needs.
	_, err = a.SetBadge(ctx, uuid.MustParse(appID), true, "ops:reviewer@sooquna.com")
	assert.ErrorContains(t, err, "criteria")

	// ---- A release asking for more access is reviewed first. ----
	status, v2 := e.rawAs(dev, http.MethodPost, appPath+"/versions", "application/zip", appBundle(t, manifest("1.1.0", `"read_products", "read_orders"`), nil))
	require.Equal(t, http.StatusCreated, status, "%v", v2)
	status, out = e.do(plain(dev), http.MethodPost, appPath+"/versions/"+v2["id"].(string)+"/release", nil)
	require.Equal(t, http.StatusConflict, status, "%v", out)
	assert.Equal(t, "scope_review_required", out["code"])
	status, sub = e.do(plain(dev), http.MethodPost, appPath+"/listing/submit", map[string]any{"version_id": v2["id"], "message": "Order history"})
	require.Equal(t, http.StatusCreated, status, "%v", sub)
	assert.Equal(t, []any{"read_orders"}, sub["scopes_new"])
	_, err = a.DecideSubmission(ctx, uuid.MustParse(sub["id"].(string)), apps.SubmissionDecision{Approve: true, InstallOK: true, ListingOK: true,
		DataUseOK: true}, "ops:reviewer@sooquna.com")
	require.NoError(t, err)
	var current string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT v.version FROM partner_apps p JOIN app_versions v ON v.id = p.current_version_id WHERE p.id = $1`,
		appID).Scan(&current))
	assert.Equal(t, "1.1.0", current, "released on approval")

	// ---- Charges through the Billing API. ----
	charge := func(in map[string]any) map[string]any {
		t.Helper()
		status, c, _ := e.api(token, http.MethodPost, v1+"/app/charges", in)
		require.Equal(t, http.StatusCreated, status, "%v", c)
		assert.Equal(t, "pending", c["status"])
		assert.Contains(t, c["confirmation_url"], "/store/shop/apps/charges/"+c["id"].(string)+"?token=")
		return c
	}
	status, out, _ = e.api(token, http.MethodPost, v1+"/app/charges", map[string]any{"kind": "recurring", "name": "Basic", "price_minor": 3000,
		"currency": "USD", "return_url": "https://agency.example/billing"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "billed in the store's billing currency: %v", out)
	basic := charge(map[string]any{"kind": "recurring", "name": "Basic", "price_minor": 3000, "return_url": "https://agency.example/billing"})
	pro := charge(map[string]any{"kind": "recurring", "name": "Pro", "price_minor": 6000, "return_url": "https://agency.example/billing"})
	usage := charge(map[string]any{"kind": "usage", "name": "SMS", "capped_amount_minor": 1000, "terms": "QAR 0.10 per SMS",
		"return_url": "https://agency.example/billing"})
	setup := charge(map[string]any{"kind": "one_time", "name": "Setup", "price_minor": 500, "return_url": "https://agency.example/billing"})
	extra := charge(map[string]any{"kind": "one_time", "name": "Extra", "price_minor": 900, "return_url": "https://agency.example/billing"})
	tokenOf := func(c map[string]any) string {
		u, err := url.Parse(c["confirmation_url"].(string))
		require.NoError(t, err)
		return u.Query().Get("token")
	}
	status, out = e.do(owner, http.MethodGet, e.store("/app-charges/"+basic["id"].(string)+"?token=wrong"), nil)
	assert.Equal(t, http.StatusNotFound, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/app-charges/"+basic["id"].(string)+"?token="+url.QueryEscape(tokenOf(basic))), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "Loyal Lines", out["app_name"])
	assert.Equal(t, "Souq Apps", out["developer"])
	assert.Equal(t, "loyal-lines", out["listing"])
	decide := func(c map[string]any, verb string) map[string]any {
		t.Helper()
		status, out := e.do(mfa, http.MethodPost, e.store("/app-charges/"+c["id"].(string)+"/"+verb), map[string]any{"token": tokenOf(c)})
		require.Equal(t, http.StatusOK, status, "%v", out)
		assert.Contains(t, out["return_url"], "charge_id="+c["id"].(string))
		return out["charge"].(map[string]any)
	}
	assert.Equal(t, "active", decide(basic, "approve")["status"])
	assert.Equal(t, "active", decide(pro, "approve")["status"])
	status, out, _ = e.api(token, http.MethodGet, v1+"/app/charges/"+basic["id"].(string), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "cancelled", out["status"], "a new plan ends the old one")
	assert.Equal(t, "active", decide(usage, "approve")["status"])
	assert.Equal(t, "active", decide(setup, "approve")["status"])
	assert.Equal(t, "declined", decide(extra, "decline")["status"])
	status, out = e.do(mfa, http.MethodPost, e.store("/app-charges/"+extra["id"].(string)+"/approve"), map[string]any{"token": tokenOf(extra)})
	assert.Equal(t, http.StatusConflict, status, "answered: %v", out)

	// Usage, idempotent and capped.
	use := func(amount int, key string) (int, map[string]any) {
		status, out, _ := e.api(token, http.MethodPost, v1+"/app/charges/"+usage["id"].(string)+"/usage",
			map[string]any{"description": "SMS", "amount_minor": amount, "idempotency_key": key})
		return status, out
	}
	status, u1 := use(400, "batch-1")
	require.Equal(t, http.StatusCreated, status, "%v", u1)
	status, u2 := use(400, "batch-1")
	require.Equal(t, http.StatusOK, status, "%v", u2)
	assert.Equal(t, u1["id"], u2["id"])
	status, out = use(700, "batch-2")
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Equal(t, "usage_cap_reached", out["code"])
	status, out, _ = e.api(token, http.MethodGet, v1+"/app/charges/"+usage["id"].(string), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, float64(400), out["balance_used_minor"])

	// ---- The month's apps bill. ----
	next := time.Now().UTC().AddDate(0, 1, 2)
	require.NoError(t, a.BillAppsAt(ctx, next))
	require.NoError(t, a.BillAppsAt(ctx, next), "billed once")
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM platform_invoices WHERE store_id = $1 AND kind = 'apps'`, e.storeID))
	var invID, invStatus string
	var lines []billing.Line
	var raw []byte
	var subtotal int64
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT id::text, status::text, lines, subtotal_minor FROM platform_invoices WHERE store_id = $1 AND kind = 'apps'`,
		e.storeID).Scan(&invID, &invStatus, &raw, &subtotal))
	require.NoError(t, json.Unmarshal(raw, &lines))
	assert.Equal(t, "open", invStatus)
	var sum int64
	byName := map[string]int64{}
	for _, ln := range lines {
		if ln.Kind != "app" {
			continue
		}
		assert.Equal(t, appID, ln.Ref)
		sum += ln.AmountMinor
		byName[ln.Description] = ln.AmountMinor
	}
	assert.Equal(t, subtotal, sum)
	assert.Contains(t, byName, "Loyal Lines — Setup")
	assert.Equal(t, int64(500), byName["Loyal Lines — Setup"])
	assert.Contains(t, byName, "Loyal Lines — SMS: usage (1)")
	assert.Equal(t, int64(400), byName["Loyal Lines — SMS: usage (1)"])
	assert.Greater(t, sum, int64(900), "the Pro plan, by the day")

	// The merchant pays it; the developer earns all of it (under the threshold).
	status, out = e.do(mfa, http.MethodPost, e.store("/billing/invoices/"+invID+"/pay"), nil)
	require.Equal(t, http.StatusCreated, status, "%v", out)
	co := out["id"].(string)
	_, payReq := gw.payOneOff()
	assert.Equal(t, subtotal, payReq.AmountMinor, "no tax configured in tests")
	assert.Contains(t, payReq.ReturnURL, "/store/shop/settings/billing?checkout="+co)
	status, out = e.do(owner, http.MethodGet, e.store("/billing/checkouts/"+co), nil) // the return page
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "paid", out["status"])
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT status::text FROM platform_invoices WHERE id = $1`, invID).Scan(&invStatus))
	assert.Equal(t, "paid", invStatus)
	var earned, gross int64
	var payableAfter time.Time
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT amount_minor, gross_minor, payable_after FROM partner_earnings WHERE source = 'app' AND platform_invoice_id = $1`,
		invID).Scan(&earned, &gross, &payableAfter))
	assert.Equal(t, subtotal, gross)
	assert.Equal(t, subtotal, earned)
	assert.WithinDuration(t, time.Now().Add(15*24*time.Hour), payableAfter, time.Hour)
	status, out = e.do(plain(dev), http.MethodGet, "/admin/v1/partners/"+org+"/app-earnings", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(subtotal), out["revenue_minor"])

	// ---- The kill switch. ----
	_, err = a.SetAppDisabled(ctx, uuid.MustParse(appID), true, "", "ops:trust@sooquna.com")
	require.ErrorContains(t, err, "why")
	res, err := a.SetAppDisabled(ctx, uuid.MustParse(appID), true, "Sends spam", "ops:trust@sooquna.com")
	require.NoError(t, err)
	assert.Equal(t, 1, res.Stores)
	assert.Equal(t, 1, res.TokensRevoked)
	status, out, _ = e.api(token, http.MethodGet, v1+"/app/charges", nil)
	assert.Equal(t, http.StatusUnauthorized, status, "tokens revoked: %v", out)
	var pStatus string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT status FROM app_charges WHERE id = $1`, pro["id"]).Scan(&pStatus))
	assert.Equal(t, "cancelled", pStatus, "its plans end")
	status, out = e.do(owner, http.MethodGet, e.store("/app-store/listings"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, out["data"], "out of the App Store while it's off")
	_, err = a.SetAppDisabled(ctx, uuid.MustParse(appID), false, "", "ops:trust@sooquna.com")
	require.NoError(t, err)
	_, out = e.do(owner, http.MethodGet, e.store("/app-store/listings"), nil)
	assert.Len(t, out["data"], 1)

	// Per version: switching off the released one goes back to the one before.
	_, err = a.SetVersionDisabled(ctx, uuid.MustParse(v2["id"].(string)), true, "Crashes checkout", "ops:trust@sooquna.com")
	require.NoError(t, err)
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT v.version FROM partner_apps p JOIN app_versions v ON v.id = p.current_version_id WHERE p.id = $1`,
		appID).Scan(&current))
	assert.Equal(t, "1.0.0", current)
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM river_job WHERE kind = 'apps.upgrade' AND args->>'version_id' = $1`, ver1["id"]))

	// The developer delists it themselves: it stays installed, unlisted.
	status, l = e.do(plain(dev), http.MethodPost, appPath+"/listing/withdraw", nil)
	require.Equal(t, http.StatusOK, status, "%v", l)
	assert.Equal(t, "delisted", l["status"])
	assert.Equal(t, "unlisted", l["distribution"])
}
