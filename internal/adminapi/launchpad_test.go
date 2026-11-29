package adminapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A sale event: at its start the theme switches, a collection goes 30%
// off (the old price struck through), a product is hidden, a discount
// turns on and the main menu changes — all in one transaction. A preview
// shows it first without changing anything. At the end every price, the
// theme, the product, the discount and the menu are exactly as before.
// An overlapping event changing the same prices is refused; a step that
// fails rolls the whole start back, and skip + retry runs the rest.
func TestLaunchEvent(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	owner := plain(e.ownerID)
	lp := e.svc.Launchpad
	now := time.Now()
	clock := now
	lp.SetClock(func() time.Time { return clock })

	shirt := e.stocked("Shirt", "100.00", 5)
	hat := e.stocked("Hat", "40.00", 5)
	var shirtProduct, hatProduct, shirtHandle string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT p.id, p.handle FROM variants v JOIN products p ON p.id = v.product_id WHERE v.id = $1`,
		shirt.variant).Scan(&shirtProduct, &shirtHandle))
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT product_id FROM variants WHERE id = $1`, hat.variant).Scan(&hatProduct))
	status, coll := e.do(owner, http.MethodPost, e.store("/collections"), map[string]any{"title": "Sale", "product_ids": []string{shirtProduct}})
	require.Equal(t, http.StatusCreated, status, "%v", coll)
	if status, out := e.do(owner, http.MethodPut, e.store("/collections/"+coll["id"].(string)), map[string]any{"title": "Sale",
		"product_ids": []string{shirtProduct}, "version": coll["version"]}); status != http.StatusOK {
		t.Logf("collection membership via update: %v", out)
	}
	var inColl int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM collection_products WHERE collection_id = $1`, coll["id"]).Scan(&inColl))
	if inColl == 0 {
		_, err := e.owner.Exec(context.Background(), `INSERT INTO collection_products (store_id, collection_id, product_id) VALUES ($1, $2, $3)`,
			e.storeID, coll["id"], shirtProduct)
		require.NoError(t, err)
	}
	status, disc := e.do(owner, http.MethodPost, e.store("/discounts"), map[string]any{"method": "automatic", "type": "order", "title": "Eid extra",
		"value_type": "percentage", "value": "5", "starts_at": now.Add(30 * 24 * time.Hour).Format(time.RFC3339)})
	require.Equal(t, http.StatusCreated, status, "%v", disc)
	status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "anbar"})
	require.Equal(t, http.StatusCreated, status, "%v", th)
	saleTheme := th["id"].(string)
	_, _ = e.storefront().page("/") // the store's first theme goes live
	var liveTheme string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT id FROM themes WHERE store_id = $1 AND role = 'main'`, e.storeID).Scan(&liveTheme))
	status, menus := e.do(owner, http.MethodGet, e.store("/menus"), nil)
	require.Equal(t, http.StatusOK, status, "%v", menus)
	menu := menus["data"].([]any)[0].(map[string]any)

	starts, ends := now.Add(time.Hour), now.Add(3*time.Hour)
	body := map[string]any{"name": "White Friday", "starts_at": starts, "ends_at": ends, "actions": []map[string]any{
		{"kind": "theme_publish", "params": map[string]any{"theme_id": saleTheme}},
		{"kind": "prices", "params": map[string]any{"mode": "percent", "collection_id": coll["id"], "percent": "30"}},
		{"kind": "products_publish", "params": map[string]any{"ids": []string{hatProduct}, "publish": false}},
		{"kind": "discounts", "params": map[string]any{"ids": []string{disc["id"].(string)}, "active": true}},
		{"kind": "menu", "params": map[string]any{"menu_id": menu["id"], "items": []map[string]any{{"title": "White Friday deals", "type": "catalog"}}}},
	}}
	status, ev := e.do(owner, http.MethodPost, e.store("/launch-events"), body)
	require.Equal(t, http.StatusCreated, status, "%v", ev)
	id := ev["id"].(string)
	assert.Equal(t, "draft", ev["status"])
	assert.Len(t, ev["actions"], 5)

	// Bad settings are refused when saved.
	bad := map[string]any{"name": "Bad", "starts_at": starts, "actions": []map[string]any{{"kind": "prices", "params": map[string]any{"mode": "percent",
		"collection_id": coll["id"], "percent": "130"}}}}
	status, out := e.do(owner, http.MethodPost, e.store("/launch-events"), bad)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	// The check: a dry run, nothing changes.
	status, ev = e.do(owner, http.MethodPost, e.store("/launch-events/"+id+"/check"), nil)
	require.Equal(t, http.StatusOK, status, "%v", ev)
	assert.Empty(t, ev["preflight"].(map[string]any)["errors"], "%v", ev["preflight"])
	price := func(variant string) (int64, *int64) {
		var p int64
		var c *int64
		require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT price, compare_at_price FROM variants WHERE id = $1`, variant).Scan(&p, &c))
		return p, c
	}
	p, c := price(shirt.variant)
	assert.Equal(t, int64(10000), p, "the dry run changed nothing")
	assert.Nil(t, c)

	status, ev = e.do(owner, http.MethodPost, e.store("/launch-events/"+id+"/schedule"), nil)
	require.Equal(t, http.StatusOK, status, "%v", ev)
	assert.Equal(t, "scheduled", ev["status"])

	// Another event changing the same prices at the same time is refused.
	other := map[string]any{"name": "Flash", "starts_at": starts.Add(time.Hour), "actions": []map[string]any{{"kind": "prices",
		"params": map[string]any{"mode": "variants", "changes": []map[string]any{{"variant_id": shirt.variant, "price": "80.00"}}}}}}
	status, ev2 := e.do(owner, http.MethodPost, e.store("/launch-events"), other)
	require.Equal(t, http.StatusCreated, status, "%v", ev2)
	status, out = e.do(owner, http.MethodPost, e.store("/launch-events/"+ev2["id"].(string)+"/schedule"), nil)
	assert.Equal(t, http.StatusConflict, status, "%v", out)
	status, ev2 = e.do(owner, http.MethodGet, e.store("/launch-events/"+ev2["id"].(string)), nil)
	require.Equal(t, http.StatusOK, status)
	errsList := ev2["preflight"].(map[string]any)["errors"].([]any)
	require.NotEmpty(t, errsList)
	assert.Contains(t, errsList[0].(map[string]any)["message"], "White Friday")

	// The preview shows the sale; the store doesn't.
	status, pv := e.do(owner, http.MethodPost, e.store("/launch-events/"+id+"/preview"), nil)
	require.Equal(t, http.StatusOK, status, "%v", pv)
	u := pv["url"].(string)
	token := u[strings.Index(u, "preview_launch=")+len("preview_launch="):]
	staff := e.storefront()
	_, page := staff.page("/products/" + shirtHandle + "?preview_launch=" + token)
	assert.Contains(t, page, "70.00", "the sale price")
	assert.Contains(t, page, "Previewing launch")
	_, page = e.storefront().page("/products/" + shirtHandle)
	assert.NotContains(t, page, "70.00")
	p, _ = price(shirt.variant)
	assert.Equal(t, int64(10000), p, "the preview changed nothing")

	// Not yet.
	require.NoError(t, lp.Due(context.Background(), e.storeID))
	status, ev = e.do(owner, http.MethodGet, e.store("/launch-events/"+id), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "scheduled", ev["status"])

	// The start.
	clock = starts.Add(time.Second)
	require.NoError(t, lp.Due(context.Background(), e.storeID))
	status, ev = e.do(owner, http.MethodGet, e.store("/launch-events/"+id), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "live", ev["status"], "%v", ev["error"])
	p, c = price(shirt.variant)
	assert.Equal(t, int64(7000), p)
	require.NotNil(t, c)
	assert.Equal(t, int64(10000), *c, "the old price struck through")
	hp, _ := price(hat.variant)
	assert.Equal(t, int64(4000), hp, "not in the collection")
	var role string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT role::text FROM themes WHERE id = $1`, saleTheme).Scan(&role))
	assert.Equal(t, "main", role)
	var hatPublished, discActive bool
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT published_at IS NOT NULL FROM products WHERE id = $1`, hatProduct).Scan(&hatPublished))
	assert.False(t, hatPublished)
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT starts_at <= now() AND (ends_at IS NULL OR ends_at > now()) FROM discounts WHERE id = $1`,
		disc["id"]).Scan(&discActive))
	assert.True(t, discActive)
	var items string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT items::text FROM menus WHERE id = $1`, menu["id"]).Scan(&items))
	assert.Contains(t, items, "White Friday deals")
	for _, a := range ev["actions"].([]any) {
		assert.Equal(t, "done", a.(map[string]any)["start_status"])
	}
	_, page = e.storefront().page("/products/" + shirtHandle)
	assert.Contains(t, page, "70.00", "live on the storefront")

	// The end: exactly as before.
	clock = ends.Add(time.Second)
	require.NoError(t, lp.Due(context.Background(), e.storeID))
	status, ev = e.do(owner, http.MethodGet, e.store("/launch-events/"+id), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "completed", ev["status"], "%v", ev["error"])
	p, c = price(shirt.variant)
	assert.Equal(t, int64(10000), p)
	assert.Nil(t, c)
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT role::text FROM themes WHERE id = $1`, liveTheme).Scan(&role))
	assert.Equal(t, "main", role, "the previous theme is back")
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT published_at IS NOT NULL FROM products WHERE id = $1`, hatProduct).Scan(&hatPublished))
	assert.True(t, hatPublished)
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT starts_at <= now() AND (ends_at IS NULL OR ends_at > now()) FROM discounts WHERE id = $1`,
		disc["id"]).Scan(&discActive))
	assert.False(t, discActive, "back to its own dates")
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT items::text FROM menus WHERE id = $1`, menu["id"]).Scan(&items))
	assert.NotContains(t, items, "White Friday deals")

	// A step that fails rolls the whole start back.
	status, ev3 := e.do(owner, http.MethodPost, e.store("/launch-events"), map[string]any{"name": "Opening", "starts_at": clock.Add(time.Hour),
		"actions": []map[string]any{
			{"kind": "prices", "params": map[string]any{"mode": "variants", "changes": []map[string]any{{"variant_id": hat.variant, "price": "35.00"}}}},
			{"kind": "password", "params": map[string]any{"enabled": true}}, // no storefront password set: fails
		}})
	require.Equal(t, http.StatusCreated, status, "%v", ev3)
	id3 := ev3["id"].(string)
	status, ev3 = e.do(owner, http.MethodPost, e.store("/launch-events/"+id3+"/check"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.NotEmpty(t, ev3["preflight"].(map[string]any)["errors"], "the check finds it")
	status, ev3 = e.do(owner, http.MethodPost, e.store("/launch-events/"+id3+"/start"), nil)
	assert.Equal(t, http.StatusConflict, status, "a draft with problems doesn't start: %v", ev3)
	// Force it past the check (as if the password was removed after scheduling).
	_, err := e.owner.Exec(context.Background(), `UPDATE launch_events SET status = 'scheduled', starts_at = $2 WHERE id = $1`, id3, clock.Add(-time.Second))
	require.NoError(t, err)
	require.NoError(t, lp.Due(context.Background(), e.storeID))
	status, ev3 = e.do(owner, http.MethodGet, e.store("/launch-events/"+id3), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "failed", ev3["status"])
	assert.Equal(t, "start", ev3["failed_phase"])
	hp, _ = price(hat.variant)
	assert.Equal(t, int64(4000), hp, "nothing was changed")
	acts := ev3["actions"].([]any)
	assert.Equal(t, "pending", acts[0].(map[string]any)["start_status"])
	assert.Equal(t, "failed", acts[1].(map[string]any)["start_status"])
	var alerts int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM admin_notifications WHERE store_id = $1 AND type = 'launch_event_failed'`,
		e.storeID).Scan(&alerts))
	assert.Equal(t, 1, alerts, "the staff are told")
	// Skip it, retry: the rest goes live (no end: completed).
	status, ev3 = e.do(owner, http.MethodPost, e.store("/launch-events/"+id3+"/actions/"+acts[1].(map[string]any)["id"].(string)+"/skip"), nil)
	require.Equal(t, http.StatusOK, status, "%v", ev3)
	status, ev3 = e.do(owner, http.MethodPost, e.store("/launch-events/"+id3+"/retry"), nil)
	require.Equal(t, http.StatusOK, status, "%v", ev3)
	assert.Equal(t, "completed", ev3["status"], "%v", ev3["error"])
	hp, _ = price(hat.variant)
	assert.Equal(t, int64(3500), hp)
}

// A theme scheduled to go live, and to switch back.
func TestScheduledThemePublish(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	owner := plain(e.ownerID)
	lp := e.svc.Launchpad
	clock := time.Now()
	lp.SetClock(func() time.Time { return clock })
	_, _ = e.storefront().page("/")
	var live string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT id FROM themes WHERE store_id = $1 AND role = 'main'`, e.storeID).Scan(&live))
	status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "anbar"})
	require.Equal(t, http.StatusCreated, status, "%v", th)
	at, back := clock.Add(time.Hour), clock.Add(2*time.Hour)

	status, out := e.do(owner, http.MethodPost, e.store("/theme-schedules"), map[string]any{"theme_id": live, "publish_at": at})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "already live: %v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/theme-schedules"), map[string]any{"theme_id": th["id"], "publish_at": at, "revert_at": back})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, "scheduled", out["status"])
	status, out = e.do(owner, http.MethodPost, e.store("/theme-schedules"), map[string]any{"theme_id": th["id"], "publish_at": at})
	assert.Equal(t, http.StatusConflict, status, "once: %v", out)

	role := func(id any) string {
		var r string
		require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT role::text FROM themes WHERE id = $1`, id).Scan(&r))
		return r
	}
	clock = at.Add(time.Second)
	require.NoError(t, lp.Due(context.Background(), e.storeID))
	assert.Equal(t, "main", role(th["id"]))
	clock = back.Add(time.Second)
	require.NoError(t, lp.Due(context.Background(), e.storeID))
	assert.Equal(t, "main", role(live), "switched back")
	status, list := e.do(owner, http.MethodGet, e.store("/theme-schedules"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	assert.Equal(t, "reverted", list["data"].([]any)[0].(map[string]any)["status"])
}

// The spec's bar: 5,000 price changes and a theme switch go live together,
// well within 60 seconds, and the end restores every price exactly.
func TestLaunchEventAtScale(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	owner := plain(e.ownerID)
	lp := e.svc.Launchpad
	clock := time.Now()
	lp.SetClock(func() time.Time { return clock })
	base := e.stocked("Base", "10.00", 1)
	var product string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT product_id FROM variants WHERE id = $1`, base.variant).Scan(&product))
	_, err := e.owner.Exec(context.Background(), `INSERT INTO variants (store_id, id, product_id, title, option1, price, position)
		SELECT $1, gen_random_uuid(), $2, 'V' || g, 'V' || g, 1000 + g, g + 1 FROM generate_series(1, 4999) g`, e.storeID, product)
	require.NoError(t, err)
	_, _ = e.storefront().page("/")
	status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "anbar"})
	require.Equal(t, http.StatusCreated, status, "%v", th)
	var before int64
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT sum(price) FROM variants WHERE product_id = $1`, product).Scan(&before))

	starts := clock.Add(time.Minute)
	status, ev := e.do(owner, http.MethodPost, e.store("/launch-events"), map[string]any{"name": "Big sale", "starts_at": starts,
		"ends_at": starts.Add(time.Hour), "actions": []map[string]any{
			{"kind": "theme_publish", "params": map[string]any{"theme_id": th["id"]}},
			{"kind": "prices", "params": map[string]any{"mode": "percent", "product_ids": []string{product}, "percent": "25"}},
		}})
	require.Equal(t, http.StatusCreated, status, "%v", ev)
	id := ev["id"].(string)
	status, ev = e.do(owner, http.MethodPost, e.store("/launch-events/"+id+"/schedule"), nil)
	require.Equal(t, http.StatusOK, status, "%v", ev)

	clock = starts
	t0 := time.Now()
	require.NoError(t, lp.Due(context.Background(), e.storeID))
	took := time.Since(t0)
	assert.Less(t, took, 60*time.Second)
	t.Logf("5,000 prices and a theme went live in %s", took)
	var changed int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM variants WHERE product_id = $1 AND compare_at_price IS NOT NULL`,
		product).Scan(&changed))
	assert.Equal(t, 5000, changed)

	clock = starts.Add(time.Hour)
	require.NoError(t, lp.Due(context.Background(), e.storeID))
	var after int64
	var compares int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT sum(price), count(compare_at_price) FROM variants WHERE product_id = $1`, product).
		Scan(&after, &compares))
	assert.Equal(t, before, after, "every price restored")
	assert.Zero(t, compares)
}
