package adminapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/ids"
)

// orgStore adds a store owned by the env owner to the env store's org.
func (e *env) orgStore(handle, currency string, org uuid.UUID) uuid.UUID {
	e.t.Helper()
	ctx := context.Background()
	id := ids.New()
	_, err := e.owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency, org_id) VALUES ($1, $2, $3, 'active', 'AE', $4, $5)`,
		id, handle, "Shop "+handle, currency, org)
	require.NoError(e.t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO store_locales (store_id, locale, published) VALUES ($1, 'en', true)`, id)
	require.NoError(e.t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO store_members (store_id, user_id, kind) VALUES ($1, $2, 'owner')`, id, e.ownerID)
	require.NoError(e.t, err)
	require.NoError(e.t, pgx.BeginFunc(ctx, e.plat, func(tx pgx.Tx) error {
		return e.svc.Billing.StartSubscription(ctx, tx, id, "grow", false)
	}))
	return id
}

func TestMultiStoreOrganization(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	org := ids.New()
	_, err := e.owner.Exec(ctx, `INSERT INTO organizations (id, type, name, referral_code) VALUES ($1, 'merchant', 'Brand Group', 'BRANDGRP')`, org)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO organization_members (org_id, user_id, role) VALUES ($1, $2, 'owner')`, org, e.ownerID)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `UPDATE stores SET org_id = $1 WHERE id = $2`, org, e.storeID)
	require.NoError(t, err)
	uae := e.orgStore("shop-ae", "AED", org)
	ksa := e.orgStore("shop-sa", "SAR", org)
	own := plain(e.ownerID)
	path := func(p string) string { return "/admin/v1/orgs/" + org.String() + p }

	// Settings: reporting currency and rates for the other stores' currencies.
	status, out := e.do(own, http.MethodPut, path("/settings"), map[string]any{"reporting_currency": "QAR",
		"fx_rates": map[string]string{"AED": "0.99", "SAR": "0.97"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	require.Len(t, out["stores"], 3)

	// A stranger can't see the org.
	stranger := e.user("stranger@example.com", true)
	status, _ = e.do(plain(stranger), http.MethodGet, path(""), nil)
	assert.Equal(t, http.StatusNotFound, status)

	// ---- org roles and store access ----
	ops := e.user("ops@example.com", true)
	_, err = e.owner.Exec(ctx, `INSERT INTO organization_members (org_id, user_id, role) VALUES ($1, $2, 'builder')`, org, ops)
	require.NoError(t, err)
	status, role := e.do(own, http.MethodPost, path("/roles"), map[string]any{"name": "Regional manager", "role_key": "store_manager"})
	require.Equal(t, http.StatusOK, status, "%v", role)
	roleID := role["id"].(string)
	stores := []string{e.storeID.String(), uae.String(), ksa.String()}
	status, out = e.do(own, http.MethodPost, path("/access"), map[string]any{"user_id": ops, "role_id": roleID, "store_ids": stores})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["access"], 3)
	for _, sid := range []uuid.UUID{e.storeID, uae, ksa} {
		status, _ := e.do(plain(ops), http.MethodGet, "/admin/v1/stores/"+sid.String()+"/products", nil)
		assert.Equal(t, http.StatusOK, status, "access in %s", sid)
	}
	assert.Equal(t, 1, e.auditCount("staff.org_granted"))

	// The store's own staff screen can't remove an org-managed member.
	status, out = e.do(stepped(e.ownerID), http.MethodDelete, e.store("/staff/"+ops.String()), nil)
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	assert.Equal(t, "org_managed", out["code"], "%v", out)

	// Revoke from one store, then from all: access ends immediately.
	status, _ = e.do(own, http.MethodPost, path("/members/"+ops.String()+"/revoke"), map[string]any{"store_ids": []string{ksa.String()}})
	require.Equal(t, http.StatusNoContent, status)
	status, _ = e.do(plain(ops), http.MethodGet, "/admin/v1/stores/"+ksa.String()+"/products", nil)
	assert.Equal(t, http.StatusNotFound, status, "no longer a member there")
	status, _ = e.do(plain(ops), http.MethodGet, "/admin/v1/stores/"+uae.String()+"/products", nil)
	assert.Equal(t, http.StatusOK, status)
	status, _ = e.do(own, http.MethodPost, path("/members/"+ops.String()+"/revoke"), nil)
	require.Equal(t, http.StatusNoContent, status)
	status, _ = e.do(plain(ops), http.MethodGet, "/admin/v1/stores/"+uae.String()+"/products", nil)
	assert.Equal(t, http.StatusNotFound, status)

	// Require MFA: a member without a second factor can't be granted access.
	status, out = e.do(own, http.MethodPut, path("/settings"), map[string]any{"reporting_currency": "QAR",
		"fx_rates": map[string]string{"AED": "0.99", "SAR": "0.97"}, "require_mfa": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(own, http.MethodPost, path("/access"), map[string]any{"user_id": ops, "role_id": roleID, "store_ids": stores})
	assert.Equal(t, http.StatusConflict, status, "%v", out)
	status, _ = e.do(own, http.MethodPut, path("/settings"), map[string]any{"reporting_currency": "QAR",
		"fx_rates": map[string]string{"AED": "0.99", "SAR": "0.97"}})
	require.Equal(t, http.StatusOK, status)

	// ---- cross-store reports ----
	today := time.Now().UTC().Format("2006-01-02")
	for _, f := range []struct {
		store uuid.UUID
		net   int64 // minor units
	}{{e.storeID, 10000}, {uae, 20000}, {ksa, 30000}} {
		_, err := e.owner.Exec(ctx, `INSERT INTO rollup_daily_sales (store_id, day, orders, gross, discounts, returns, net, shipping, tax, total, units, customers, new_customers)
			VALUES ($1, $2::date, 1, $3, 0, 0, $3, 0, 0, $3, 1, 1, 1)`, f.store, today, f.net)
		require.NoError(t, err)
	}
	status, rep := e.do(own, http.MethodGet, path("/reports/sales_over_time?from="+today+"&to="+today), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
	cols := rep["report"].(map[string]any)["columns"].([]any)
	net := -1
	for i, c := range cols {
		if c.(map[string]any)["key"] == "net_sales" {
			net = i
		}
	}
	require.GreaterOrEqual(t, net, 0)
	totals := rep["totals"].([]any)
	// 100 QAR + 200 AED × 0.99 + 300 SAR × 0.97 = 589
	assert.InDelta(t, 589.0, totals[net].(float64), 0.001)
	assert.EqualValues(t, 3, totals[1])
	var sum float64
	rates := map[string]float64{"QAR": 1, "AED": 0.99, "SAR": 0.97}
	for _, s := range rep["stores"].([]any) {
		sr := s.(map[string]any)
		require.True(t, sr["included"].(bool), "%v", sr)
		sum += sr["totals"].([]any)[net].(float64) * rates[sr["currency"].(string)]
	}
	assert.InDelta(t, totals[net].(float64), sum, 0.001)

	// ---- product sync ----
	img := func(n ...string) []map[string]any {
		var out []map[string]any
		for _, x := range n {
			out = append(out, map[string]any{"url": "https://images.example.com/" + x + ".jpg", "alt": x})
		}
		return out
	}
	// ready: the source store's imported images finish processing.
	ready := func() {
		_, err := e.owner.Exec(ctx, `UPDATE assets SET status = 'ready', storage_key = 'stores/test/' || id || '.jpg'
			WHERE store_id = $1 AND status <> 'ready'`, e.storeID)
		require.NoError(t, err)
	}
	// put updates a one-variant product from its current view.
	put := func(store uuid.UUID, id string, change func(b, v map[string]any)) {
		t.Helper()
		pp := "/admin/v1/stores/" + store.String() + "/products/" + id
		_, cur := e.do(own, http.MethodGet, pp, nil)
		cv := cur["variants"].([]any)[0].(map[string]any)
		v := map[string]any{"id": cv["id"], "price": cv["price"], "sku": cv["sku"]}
		b := map[string]any{"title": cur["title"], "handle": cur["handle"], "status": cur["status"], "vendor": cur["vendor"],
			"version": cur["version"], "variants": []map[string]any{v}}
		change(b, v)
		status, out := e.do(own, http.MethodPut, pp, b)
		require.Equal(t, http.StatusOK, status, "%v", out)
	}
	status, p := e.do(own, http.MethodPost, e.store("/products"), map[string]any{"title": "Linen dress", "status": "active", "vendor": "Acme",
		"variants": []map[string]any{{"price": "100.00", "sku": "DRESS-1"}}, "media": img("front")})
	require.Equal(t, http.StatusCreated, status, "%v", p)
	srcID := p["id"].(string)
	status, out = e.do(own, http.MethodPost, path("/product-sync"), map[string]any{"source_store_id": e.storeID,
		"target_store_ids": []string{uae.String()}, "product_ids": []string{srcID}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	linkID := out["data"].([]any)[0].(map[string]any)["id"].(string)
	require.NoError(t, e.svc.Orgs.SyncDue(ctx))

	links := func() map[string]any {
		_, out := e.do(own, http.MethodGet, path("/product-sync"), nil)
		for _, l := range out["data"].([]any) {
			if l.(map[string]any)["id"] == linkID {
				return l.(map[string]any)
			}
		}
		t.Fatal("link gone")
		return nil
	}
	l := links()
	require.Equal(t, "synced", l["status"], "%v", l)
	target := l["target_product_id"].(string)
	tp := func() map[string]any {
		status, out := e.do(own, http.MethodGet, "/admin/v1/stores/"+uae.String()+"/products/"+target, nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		return out
	}
	got := tp()
	assert.Equal(t, "Linen dress", got["title"])
	assert.Equal(t, "draft", got["status"])
	assert.Empty(t, got["media"], "the source photo is still processing")
	ready()
	require.NoError(t, e.svc.Orgs.SyncDue(ctx))
	got = tp()
	assert.Len(t, got["media"], 1, "copied once processed")
	assert.Equal(t, "101.01", got["variants"].([]any)[0].(map[string]any)["price"], "converted at org rates: 100 QAR / 0.99")

	// The target sets its own price; the source changes title and photos.
	put(uae, target, func(_, v map[string]any) { v["price"] = "149.00" })
	put(e.storeID, srcID, func(b, _ map[string]any) {
		b["title"] = "Linen maxi dress"
		b["media"] = []map[string]any{{"id": p["media"].([]any)[0].(map[string]any)["id"], "alt": "front"}, img("back")[0]}
	})
	ready()
	e.drainEvents()
	require.NoError(t, e.svc.Orgs.SyncDue(ctx))
	got = tp()
	assert.Equal(t, "Linen maxi dress", got["title"])
	assert.Len(t, got["media"], 2)
	assert.Equal(t, "149.00", got["variants"].([]any)[0].(map[string]any)["price"], "the target owns its price")

	// A target edit of a source-owned field is a conflict, not overwritten.
	put(uae, target, func(b, _ map[string]any) { b["title"] = "Robe en lin" })
	put(e.storeID, srcID, func(b, _ map[string]any) { b["title"] = "Linen maxi dress, new" })
	e.drainEvents()
	require.NoError(t, e.svc.Orgs.SyncDue(ctx))
	l = links()
	require.Equal(t, "conflict", l["status"], "%v", l)
	require.Len(t, l["conflicts"], 1)
	assert.Equal(t, "title", l["conflicts"].([]any)[0].(map[string]any)["field"])
	assert.Equal(t, "Robe en lin", tp()["title"])
	status, out = e.do(own, http.MethodPost, path("/product-sync/"+linkID+"/resolve"), map[string]any{"field": "title", "decision": "source"})
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	require.NoError(t, e.svc.Orgs.SyncDue(ctx))
	assert.Equal(t, "Linen maxi dress, new", tp()["title"])
	assert.Equal(t, "synced", links()["status"])
	assert.Equal(t, "149.00", tp()["variants"].([]any)[0].(map[string]any)["price"])

	// ---- policy templates ----
	status, tpl := e.do(own, http.MethodPost, path("/templates"), map[string]any{"name": "Group policies",
		"policies": map[string]any{"refund": map[string]any{"title": "Refunds", "body_html": "<p>30 days, group-wide.</p>"}}})
	require.Equal(t, http.StatusOK, status, "%v", tpl)
	status, out = e.do(own, http.MethodPost, path("/templates/"+tpl["id"].(string)+"/push"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	require.Len(t, out["data"], 3)
	for _, r := range out["data"].([]any) {
		assert.True(t, r.(map[string]any)["pushed"].(bool), "%v", r)
	}
	for _, sid := range []uuid.UUID{e.storeID, uae, ksa} {
		var body string
		require.NoError(t, e.owner.QueryRow(ctx, `SELECT body_html FROM policies WHERE store_id = $1 AND kind = 'refund'`, sid).Scan(&body))
		assert.Contains(t, body, "group-wide")
	}

	// ---- the org audit log ----
	status, out = e.do(own, http.MethodGet, path("/audit-log"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	seen := map[string]bool{}
	for _, a := range out["data"].([]any) {
		seen[a.(map[string]any)["action"].(string)] = true
	}
	for _, want := range []string{"org.settings_updated", "org.role_saved", "org.access_granted", "org.access_revoked", "org.product_sync_created",
		"org.product_sync_resolved", "org.template_saved", "org.template_pushed"} {
		assert.True(t, seen[want], "audit %s in %v", want, seen)
	}
	// Builders can't read the audit log.
	status, _ = e.do(plain(ops), http.MethodGet, path("/audit-log"), nil)
	assert.Equal(t, http.StatusForbidden, status)
}
