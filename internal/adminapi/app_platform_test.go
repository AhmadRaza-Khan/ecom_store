package adminapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/apps"
)

// appBundle zips an app version: the manifest and its extension files.
func appBundle(t *testing.T, manifest string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	all := map[string]string{"sooquna.app.toml": manifest}
	for p, s := range files {
		all[p] = s
	}
	for p, s := range all {
		w, err := zw.Create(p)
		require.NoError(t, err)
		_, err = w.Write([]byte(s))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func appManifest(version, base string, scopes ...string) string {
	q := make([]string, len(scopes))
	for i, s := range scopes {
		q[i] = `"` + s + `"`
	}
	return fmt.Sprintf(`name = "Reviews Plus"
handle = "reviews-plus"
version = %q
app_url = "%s/app"
redirect_urls = ["https://agency.example/callback"]
scopes = [%s]
api_version = "2026-10"
embedded = true

[webhooks]
  [[webhooks.subscriptions]]
  topics = ["products/update"]
  uri = "%s/hooks"
  [webhooks.privacy]
  shop_redact_url = "%s/redact"

[app_proxy]
url = "%s/proxy"
subpath = "reviews-plus"

[[admin.links]]
label = "Settings"
path = "/settings"
`, version, base, strings.Join(q, ", "), base, base, base)
}

var appFiles = map[string]string{
	"extensions/theme/blocks/stars.liquid": `<div class="rp-stars">{{ block.settings.heading }} ★★★★★</div>
<script src="{{ 'stars.js' | asset_url }}" defer></script>
{% schema %}
{ "name": "Star rating", "settings": [ { "type": "text", "id": "heading", "label": "Heading", "default": "Rated" } ] }
{% endschema %}`,
	"extensions/theme/embeds/chat.liquid": `<div id="rp-chat" data-color="{{ block.settings.color }}">chat-embed-zq9</div>
{% schema %}
{ "name": "Chat bubble", "target": "body", "default_on": true, "settings": [ { "type": "color", "id": "color", "label": "Color", "default": "#111111" } ] }
{% endschema %}`,
	"extensions/theme/assets/stars.js": "console.log('stars')",
}

// The app platform for developers (specs-v2/43, pass 2): versions with a
// manifest and automated checks, release and install, manifest webhooks,
// app blocks and embeds on the storefront, app assets, the app proxy,
// session tokens, updates that need approval, and uninstall with shop/redact.
func TestAppPlatformVersions(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	ctx := context.Background()
	mfa := stepped(e.ownerID)
	hooks := newHookServer(t)
	e.svc.Apps.AllowPrivateEndpoints(hooks.Client().Transport.(*http.Transport).TLSClientConfig)
	base := hooks.URL

	dev := e.user("dev@agency.example", true)
	var org string
	require.NoError(t, e.owner.QueryRow(ctx, `INSERT INTO organizations (id, type, name, referral_code, partner_status)
		VALUES (gen_random_uuid(), 'partner', 'Agency', 'AGENCY2', 'approved') RETURNING id::text`).Scan(&org))
	_, err := e.owner.Exec(ctx, `INSERT INTO organization_members (org_id, user_id, role) VALUES ($1, $2, 'owner')`, org, dev)
	require.NoError(t, err)
	status, papp := e.do(plain(dev), http.MethodPost, "/admin/v1/partners/"+org+"/apps", map[string]any{"name": "Reviews Plus", "handle": "reviews-plus",
		"developer_email": "dev@agency.example", "redirect_urls": []string{"https://agency.example/callback"}, "scopes": []string{"read_products"}})
	require.Equal(t, http.StatusCreated, status, "%v", papp)
	assert.Equal(t, "reviews-plus", papp["handle"])
	assert.Equal(t, "unlisted", papp["distribution"])
	appID, clientID, secret := papp["id"].(string), papp["client_id"].(string), papp["client_secret"].(string)
	versions := "/admin/v1/partners/" + org + "/apps/" + appID + "/versions"

	upload := func(bundle []byte, q string) (int, map[string]any) {
		t.Helper()
		return e.rawAs(dev, http.MethodPost, versions+q, "application/zip", bundle)
	}

	// The automated checks refuse a bundle with problems, and keep nothing.
	bad := strings.Replace(appManifest("1.0.0", base, "read_products"), `handle = "reviews-plus"`, `handle = "other-app"`, 1)
	status, out := upload(appBundle(t, bad, map[string]string{"extensions/theme/blocks/x.liquid": "{% if %}"}), "")
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Contains(t, fmt.Sprint(out["errors"]), "checks.handle")
	assert.Contains(t, fmt.Sprint(out["errors"]), "checks.theme_extension")

	// Version 1.0.0, released at once.
	status, v1 := upload(appBundle(t, appManifest("1.0.0", base, "read_products"), appFiles), "?message=First&release=true")
	require.Equal(t, http.StatusCreated, status, "%v", v1)
	assert.Equal(t, "released", v1["status"])
	assert.Equal(t, true, v1["current"])
	assert.Len(t, v1["extensions"], 3, "a block, an embed and an admin link")
	v1ID := v1["id"].(string)
	status, out = upload(appBundle(t, appManifest("1.0.0", base, "read_products"), appFiles), "")
	assert.Equal(t, http.StatusUnprocessableEntity, status, "the same version again: %v", out)

	// The merchant installs it: the store runs the current version.
	status, out = e.do(mfa, http.MethodPost, e.store("/apps/install"), map[string]any{"client_id": clientID, "redirect_uri": "https://agency.example/callback"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	var storeApp, runs string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT id::text, app_version_id::text FROM apps WHERE partner_app_id = $1`, appID).Scan(&storeApp, &runs))
	assert.Equal(t, v1ID, runs)
	var manifestHooks int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM webhook_subscriptions WHERE app_id = $1 AND source = 'manifest' AND topic = 'products/update'
		AND endpoint = $2`, storeApp, base+"/hooks").Scan(&manifestHooks))
	assert.Equal(t, 1, manifestHooks, "the manifest's webhooks are subscribed")

	// Installed apps: its admin page, block and embed.
	status, list := e.do(plain(e.ownerID), http.MethodGet, e.store("/installed-apps"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	ia := list["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "1.0.0", ia["version"])
	assert.Equal(t, true, ia["embedded"])
	assert.Len(t, ia["links"], 1)
	assert.Equal(t, "@app/reviews-plus/stars", ia["blocks"].([]any)[0].(map[string]any)["type"])
	assert.Equal(t, true, ia["embeds"].([]any)[0].(map[string]any)["enabled"], "default_on")

	// A session token for its embedded pages: HS256 with the client secret.
	status, tok := e.do(plain(e.ownerID), http.MethodPost, e.store("/installed-apps/"+storeApp+"/session-token"), nil)
	require.Equal(t, http.StatusOK, status, "%v", tok)
	parts := strings.Split(tok["token"].(string), ".")
	require.Len(t, parts, 3)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	assert.Equal(t, base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), parts[2])
	claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
	assert.Contains(t, string(claims), `"aud":"`+clientID+`"`)
	assert.Contains(t, string(claims), `"store":"shop"`)

	// The theme: an Apps section with the app's block, in the editor.
	status, th := e.do(plain(e.ownerID), http.MethodPost, e.store("/themes"), map[string]any{"library_key": "sahil"})
	require.Equal(t, http.StatusCreated, status, "%v", th)
	themeID := th["id"].(string)
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/themes/"+themeID+"/publish"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	tbase := e.store("/themes/" + themeID)
	status, st := e.do(plain(e.ownerID), http.MethodGet, tbase+"/editor/state?template=templates/index.json", nil)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Contains(t, st["blocks"], "@app/reviews-plus/stars", "the editor offers the app's block")
	section, _ := json.Marshal(map[string]any{"type": "apps", "blocks": map[string]any{"r": map[string]any{"type": "@app/reviews-plus/stars",
		"settings": map[string]any{"heading": "Loved by 2,000 buyers"}}}, "block_order": []string{"r"}})
	status, out = e.do(plain(e.ownerID), http.MethodPut, tbase+"/editor/draft", map[string]any{"version": 0, "ops": []map[string]any{
		{"op": "set", "file": "templates/index.json", "path": "/sections/reviews", "value": json.RawMessage(section)},
		{"op": "add", "file": "templates/index.json", "path": "/order/-", "value": json.RawMessage(`"reviews"`)}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(plain(e.ownerID), http.MethodPost, tbase+"/editor/save", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)

	// The storefront: the block, its asset from the app's version, the embed.
	s := e.storefront()
	status, home := s.page("/")
	require.Equal(t, http.StatusOK, status, home)
	assert.Contains(t, home, "Loved by 2,000 buyers ★★★★★")
	assert.NotContains(t, home, "Liquid error")
	assert.Contains(t, home, "/cdn/apps/"+v1ID+"/assets/stars.js")
	assert.Contains(t, home, "chat-embed-zq9")
	assert.Less(t, strings.Index(home, "chat-embed-zq9"), strings.LastIndex(home, "</body>"), "body embeds go before </body>")
	status, js := s.page("/cdn/apps/" + v1ID + "/assets/stars.js")
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "console.log('stars')", js)
	status, _ = s.page("/cdn/apps/" + v1ID + "/assets/nope.js")
	assert.Equal(t, http.StatusNotFound, status)

	// Switching the embed off takes it off every page.
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/installed-apps/"+storeApp+"/embeds/chat"), map[string]any{"enabled": false,
		"settings": map[string]any{"color": "#ff0000"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/installed-apps/"+storeApp+"/embeds/chat"), map[string]any{"enabled": true,
		"settings": map[string]any{"nope": 1}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "unknown setting: %v", out)
	_, home = s.page("/")
	assert.NotContains(t, home, "chat-embed-zq9")

	// The app proxy: signed, without cookies.
	before := hooks.count()
	res, _ := s.do(http.MethodGet, "/apps/reviews-plus/widget?product=7", "", nil)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	require.Equal(t, before+1, hooks.count())
	got := hooks.got[before]
	assert.Equal(t, "/proxy/widget", got.URL.Path)
	q := got.URL.Query()
	assert.Equal(t, "7", q.Get("product"))
	assert.Equal(t, "shop", q.Get("shop"))
	assert.Equal(t, "/apps/reviews-plus", q.Get("path_prefix"))
	assert.Equal(t, apps.ProxySignature(secret, q), q.Get("signature"))
	assert.Empty(t, got.Header.Get("Cookie"))
	res, _ = s.do(http.MethodGet, "/apps/unknown/x", "", nil)
	assert.Equal(t, http.StatusNotFound, res.StatusCode)
	// Sooquna's own /apps/ paths never reach an app.
	before = hooks.count()
	_, _ = s.do(http.MethodGet, "/apps/wishlist", "", nil)
	assert.Equal(t, before, hooks.count())

	// 1.1.0 asks for more access: the store keeps 1.0.0 until approved.
	upgrade := func(vid string) {
		w := &apps.UpgradeWorker{Apps: e.svc.Apps}
		require.NoError(t, w.Work(ctx, &river.Job[apps.UpgradeArgs]{Args: apps.UpgradeArgs{PartnerAppID: uuid.MustParse(appID), VersionID: uuid.MustParse(vid)}}))
	}
	status, v2 := upload(appBundle(t, appManifest("1.1.0", base, "read_products", "write_products"), appFiles), "?release=true")
	require.Equal(t, http.StatusCreated, status, "%v", v2)
	upgrade(v2["id"].(string))
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT app_version_id::text FROM apps WHERE id = $1`, storeApp).Scan(&runs))
	assert.Equal(t, v1ID, runs)
	_, list = e.do(plain(e.ownerID), http.MethodGet, e.store("/installed-apps"), nil)
	ia = list["data"].([]any)[0].(map[string]any)
	require.NotNil(t, ia["update"])
	assert.Equal(t, []any{"write_products"}, ia["update"].(map[string]any)["new_scopes"])
	// Approving (the install consent again) moves the store to 1.1.0.
	status, out = e.do(mfa, http.MethodPost, e.store("/apps/install"), map[string]any{"client_id": clientID})
	require.Equal(t, http.StatusOK, status, "%v", out)
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT app_version_id::text FROM apps WHERE id = $1`, storeApp).Scan(&runs))
	assert.Equal(t, v2["id"], runs)

	// 1.1.1 needs nothing new: stores move to it on release.
	status, v3 := upload(appBundle(t, appManifest("1.1.1", base, "read_products", "write_products"), appFiles), "")
	require.Equal(t, http.StatusCreated, status, "%v", v3)
	assert.Equal(t, "draft", v3["status"])
	status, out = e.do(plain(dev), http.MethodPost, versions+"/"+v3["id"].(string)+"/release", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	upgrade(v3["id"].(string))
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT app_version_id::text FROM apps WHERE id = $1`, storeApp).Scan(&runs))
	assert.Equal(t, v3["id"], runs)
	status, vl := e.do(plain(dev), http.MethodGet, versions, nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "1.1.1", vl["data"].([]any)[0].(map[string]any)["version"], "newest first")

	// Uninstall: blocks and embeds leave the storefront; shop/redact in 48 hours.
	status, _ = e.do(mfa, http.MethodDelete, e.store("/apps/"+storeApp), nil)
	require.Equal(t, http.StatusNoContent, status)
	_, home = s.page("/")
	assert.NotContains(t, home, "★★★★★")
	var redact int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'apps.webhook' AND args->>'topic' = 'shop/redact'
		AND scheduled_at > now() + interval '47 hours'`).Scan(&redact))
	assert.Equal(t, 1, redact)

	// A custom app installs only in its own store.
	status, out = e.do(plain(dev), http.MethodPost, "/admin/v1/partners/"+org+"/apps", map[string]any{"name": "Only Elsewhere", "distribution": "custom",
		"custom_store": "nope-store", "developer_email": "dev@agency.example", "redirect_urls": []string{"https://agency.example/callback"}, "scopes": []string{"read_products"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "unknown store: %v", out)
}
