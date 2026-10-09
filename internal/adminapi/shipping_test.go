package adminapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/store/storedb"
	"github.com/sooquna/sooquna/internal/tenancy"
)

func (e *env) provisionShipping() {
	e.t.Helper()
	require.NoError(e.t, e.svc.Shipping.ProvisioningStep().Run(context.Background(), storedb.Store{ID: e.storeID, Country: "QA"}, store.ProvisionParams{}))
}

func (e *env) generalProfile() map[string]any {
	e.t.Helper()
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/shipping/profiles"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	for _, p := range out["data"].([]any) {
		if p.(map[string]any)["is_default"] == true {
			_, full := e.do(plain(e.ownerID), http.MethodGet, e.store("/shipping/profiles/"+p.(map[string]any)["id"].(string)), nil)
			return full
		}
	}
	e.t.Fatal("no General profile")
	return nil
}

func TestShippingProfilesAndRates(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	doha := e.location("Doha")
	e.provisionShipping()
	e.provisionShipping() // idempotent

	g := e.generalProfile()
	assert.Equal(t, "General profile", g["name"])
	groups := g["groups"].([]any)
	require.Len(t, groups, 1)
	group := groups[0].(map[string]any)
	assert.Equal(t, []any{doha}, group["location_ids"])
	zone := group["zones"].([]any)[0].(map[string]any)
	assert.Equal(t, "Domestic", zone["name"])

	ok, err := e.svc.Shipping.HasDeliveryMethod(context.Background(), e.storeID)
	require.NoError(t, err)
	assert.False(t, ok, "no rates yet: the setup guide asks for them")

	shirt := e.createProduct(tshirt("Shirt"))
	vase := tshirt("Vase")
	vase["variants"] = []map[string]any{{"options": []string{"S", "Red"}, "price": "250", "weight": 3, "weight_unit": "kg"}}
	pVase := e.createProduct(vase)

	// Rates for the General profile.
	body := map[string]any{"name": "ignored", "version": g["version"], "groups": []any{map[string]any{
		"id": group["id"], "location_ids": []string{doha},
		"zones": []any{
			map[string]any{"id": zone["id"], "name": "Domestic", "countries": []any{map[string]any{"code": "QA"}}, "rates": []any{
				map[string]any{"name": "Standard", "price": "15", "free_over": "200", "transit": "standard"},
				map[string]any{"name": "Express", "price": "30", "transit": "express"},
			}},
			map[string]any{"name": "GCC", "countries": []any{map[string]any{"code": "AE", "provinces": []string{"DU", "AZ"}}, map[string]any{"code": "SA"}},
				"rates": []any{map[string]any{"name": "Standard", "type": "weight_based", "price": "60", "max": "5"}}},
		},
	}}}
	status, out := e.do(owner, http.MethodPut, e.store("/shipping/profiles/"+g["id"].(string)), body)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "General profile", out["name"], "the General profile keeps its name")
	z0 := out["groups"].([]any)[0].(map[string]any)["zones"].([]any)[0].(map[string]any)
	assert.Equal(t, zone["id"], z0["id"], "ids are kept")
	r0 := z0["rates"].([]any)[0].(map[string]any)
	assert.Equal(t, "15.00", r0["price"])
	assert.Equal(t, "200.00", r0["free_over"])

	// Overlapping zones are rejected; so is a stale version.
	bad := map[string]any{"name": "x", "version": out["version"], "groups": []any{map[string]any{"location_ids": []string{doha}, "zones": []any{
		map[string]any{"name": "A", "countries": []any{map[string]any{"code": "AE", "provinces": []string{"DU"}}}},
		map[string]any{"name": "B", "countries": []any{map[string]any{"code": "AE"}}},
	}}}}
	status, res := e.do(owner, http.MethodPut, e.store("/shipping/profiles/"+g["id"].(string)), bad)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", res)
	bad["version"] = 1
	status, _ = e.do(owner, http.MethodPut, e.store("/shipping/profiles/"+g["id"].(string)), bad)
	assert.Equal(t, http.StatusConflict, status)

	// A custom profile for the vase: domestic only, its own rates.
	status, fragile := e.do(owner, http.MethodPost, e.store("/shipping/profiles"), map[string]any{"name": "Fragile", "product_ids": []any{pVase["id"]}})
	require.Equal(t, http.StatusCreated, status, "%v", fragile)
	assert.Equal(t, float64(1), fragile["variants_count"])
	fg := fragile["groups"].([]any)[0].(map[string]any)
	status, fragile = e.do(owner, http.MethodPut, e.store("/shipping/profiles/"+fragile["id"].(string)), map[string]any{
		"name": "Fragile items", "version": fragile["version"], "groups": []any{map[string]any{"id": fg["id"], "location_ids": []string{doha},
			"zones": []any{map[string]any{"name": "Qatar", "countries": []any{map[string]any{"code": "QA"}}, "rates": []any{
				map[string]any{"name": "Standard", "price": "25"}}}}}}})
	require.Equal(t, http.StatusOK, status, "%v", fragile)
	_, list := e.do(owner, http.MethodGet, e.store("/shipping/profiles/"+fragile["id"].(string)+"/products"), nil)
	require.Len(t, list["data"], 1)
	assert.Equal(t, "Vase", list["data"].([]any)[0].(map[string]any)["title"])

	preview := func(dest map[string]any, lines ...any) map[string]any {
		status, out := e.do(owner, http.MethodPost, e.store("/shipping/rates/preview"), map[string]any{"lines": lines, "destination": dest})
		require.Equal(t, http.StatusOK, status, "%v", out)
		return out
	}
	names := func(p map[string]any) map[string]string {
		out := map[string]string{}
		for _, o := range p["options"].([]any) {
			o := o.(map[string]any)
			out[o["kind"].(string)+":"+o["title"].(string)] = o["price_decimal"].(string)
		}
		return out
	}
	shirtLine := map[string]any{"variant_id": e.variantOf(shirt, 0), "quantity": 2}
	vaseLine := map[string]any{"variant_id": e.variantOf(pVase, 0), "quantity": 1}

	p := preview(map[string]any{"country_code": "QA"}, shirtLine)
	assert.Equal(t, map[string]string{"shipping:Standard": "15.00", "shipping:Express": "30.00"}, names(p))
	// Both profiles: Standard is added up, Express (General only) drops out.
	p = preview(map[string]any{"country_code": "QA"}, shirtLine, vaseLine)
	assert.Equal(t, map[string]string{"shipping:Standard": "40.00"}, names(p))
	// Dubai, by weight: the vase can't go abroad.
	p = preview(map[string]any{"country_code": "AE", "province_code": "DU"}, shirtLine, vaseLine)
	assert.Empty(t, names(p))
	assert.Len(t, p["unshippable"], 1)
	p = preview(map[string]any{"country_code": "AE", "province_code": "DU"}, shirtLine)
	assert.Equal(t, map[string]string{"shipping:Standard": "60.00"}, names(p))

	ok, err = e.svc.Shipping.HasDeliveryMethod(context.Background(), e.storeID)
	require.NoError(t, err)
	assert.True(t, ok)

	// Deleting the profile returns the vase to General.
	status, _ = e.do(owner, http.MethodDelete, e.store("/shipping/profiles/"+fragile["id"].(string)), nil)
	require.Equal(t, http.StatusNoContent, status)
	p = preview(map[string]any{"country_code": "QA"}, vaseLine)
	assert.Contains(t, names(p), "shipping:Express")
	status, _ = e.do(owner, http.MethodDelete, e.store("/shipping/profiles/"+g["id"].(string)), nil)
	assert.Equal(t, http.StatusConflict, status, "the General profile stays")
}

func (e *env) variantOf(product map[string]any, i int) string {
	return product["variants"].([]any)[i].(map[string]any)["id"].(string)
}

func TestLocalDeliveryAndPickup(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	doha := e.location("Doha")
	e.provisionShipping()
	shirt := e.createProduct(tshirt("Shirt"))
	line := map[string]any{"variant_id": e.variantOf(shirt, 0), "quantity": 1}

	status, ld := e.do(owner, http.MethodGet, e.store("/shipping/local-delivery/"+doha), nil)
	require.Equal(t, http.StatusOK, status, "%v", ld)
	assert.Equal(t, false, ld["enabled"])

	// Distance needs a map pin.
	body := map[string]any{"enabled": true, "version": ld["version"], "areas": []any{
		map[string]any{"name": "Doha 8 km", "kind": "radius", "radius_km": "8", "price": "10", "min_order": "50", "free_over": "300"}}}
	status, out := e.do(owner, http.MethodPut, e.store("/shipping/local-delivery/"+doha), body)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	body["latitude"], body["longitude"] = 25.2854, 51.5310
	body["areas"] = append(body["areas"].([]any), map[string]any{"name": "Wakra zones", "kind": "codes", "codes": []string{"90", "91"}, "price": "20"})
	body["instructions"] = "We call before delivering."
	body["schedule"] = map[string]any{"slots": []any{map[string]any{"days": []int{0, 1, 2, 3, 4, 5, 6}, "start": "00:00", "end": "23:59", "capacity": 2}},
		"lead_days": 1, "days_ahead": 3}
	status, out = e.do(owner, http.MethodPut, e.store("/shipping/local-delivery/"+doha), body)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, 25.2854, out["location"].(map[string]any)["latitude"])
	assert.Len(t, out["areas"], 2)

	// Editing the location elsewhere keeps the pin.
	_, loc := e.do(owner, http.MethodGet, e.store("/locations/"+doha), nil)
	addr := loc["address"].(map[string]any)
	delete(addr, "latitude")
	delete(addr, "longitude")
	status, loc = e.do(owner, http.MethodPatch, e.store("/locations/"+doha), map[string]any{"name": "Doha HQ", "address": addr, "version": loc["version"],
		"fulfils_online_orders": true, "pickup_ready_time": "1h"})
	require.Equal(t, http.StatusOK, status, "%v", loc)
	assert.Equal(t, 25.2854, loc["address"].(map[string]any)["latitude"])

	preview := func(dest map[string]any) map[string]any {
		status, out := e.do(owner, http.MethodPost, e.store("/shipping/rates/preview"), map[string]any{"lines": []any{line}, "destination": dest})
		require.Equal(t, http.StatusOK, status, "%v", out)
		return out
	}
	// Old Airport (~5 km) with a 12.50 shirt: below the 50 minimum.
	near := map[string]any{"country_code": "QA", "city": "Doha", "latitude": 25.2550, "longitude": 51.5600}
	p := preview(near)
	assert.Equal(t, "50.00", p["delivery_minimum"])
	line["quantity"] = 5
	p = preview(near)
	require.Len(t, p["options"], 1)
	o := p["options"].([]any)[0].(map[string]any)
	assert.Equal(t, "local_delivery", o["kind"])
	assert.Equal(t, "10.00", o["price_decimal"])
	assert.Equal(t, "We call before delivering.", o["description"])
	assert.Len(t, o["slots"], 2, "lead time 1 day, 3 days ahead")
	// A Wakra address by zone number only.
	p = preview(map[string]any{"country_code": "QA", "city": "Al Wakrah", "extra": map[string]any{"zone": "91"}})
	assert.Equal(t, "20.00", p["options"].([]any)[0].(map[string]any)["price_decimal"])

	// Pickup in store.
	status, out = e.do(owner, http.MethodPut, e.store("/shipping/pickup/"+doha), map[string]any{"enabled": true, "ready_time": "2h", "instructions": "Ring the bell."})
	require.Equal(t, http.StatusOK, status, "%v", out)
	p = preview(map[string]any{"country_code": "QA", "city": "Al Khor"})
	require.Len(t, p["options"], 1)
	o = p["options"].([]any)[0].(map[string]any)
	assert.Equal(t, "pickup", o["kind"])
	assert.Equal(t, "Doha HQ", o["title"])
	assert.Equal(t, "0.00", o["price_decimal"])

	// Packages: the first is the default.
	status, box := e.do(owner, http.MethodPost, e.store("/shipping/packages"), map[string]any{"name": "Small box", "length": 20, "width": 15, "height": 10, "weight": "0.2"})
	require.Equal(t, http.StatusCreated, status, "%v", box)
	assert.Equal(t, true, box["is_default"])
	status, env2 := e.do(owner, http.MethodPost, e.store("/shipping/packages"), map[string]any{"name": "Envelope", "type": "envelope", "length": 30, "width": 20, "is_default": true})
	require.Equal(t, http.StatusCreated, status, "%v", env2)
	_, list := e.do(owner, http.MethodGet, e.store("/shipping/packages"), nil)
	assert.Equal(t, "Envelope", list["data"].([]any)[0].(map[string]any)["name"], "the default comes first")
	status, _ = e.do(owner, http.MethodDelete, e.store("/shipping/packages/"+env2["id"].(string)), nil)
	require.Equal(t, http.StatusNoContent, status)
	_, list = e.do(owner, http.MethodGet, e.store("/shipping/packages"), nil)
	assert.Equal(t, true, list["data"].([]any)[0].(map[string]any)["is_default"], "another package becomes the default")
}

// Slot capacity holds under concurrent checkouts (specs 14 §10).
func TestDeliverySlotCapacity(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	doha := e.location("Doha")
	_, ld := e.do(owner, http.MethodGet, e.store("/shipping/local-delivery/"+doha), nil)
	status, out := e.do(owner, http.MethodPut, e.store("/shipping/local-delivery/"+doha), map[string]any{"enabled": true, "version": ld["version"],
		"areas": []any{map[string]any{"name": "All", "kind": "codes", "codes": []string{"*"}}},
		"schedule": map[string]any{"slots": []any{map[string]any{"days": []int{0, 1, 2, 3, 4, 5, 6}, "start": "09:00", "end": "12:00", "capacity": 5}},
			"lead_days": 1, "days_ahead": 7}})
	require.Equal(t, http.StatusOK, status, "%v", out)

	ctx := tenancy.NewContext(context.Background(), tenancy.StoreContext{ID: e.storeID, Timezone: "Asia/Qatar", Currency: "QAR"})
	qatarTZ, _ := time.LoadLocation("Asia/Qatar") // slot days are the store's days, not the test machine's
	now := time.Now().In(qatarTZ)
	day := now.AddDate(0, 0, 2).Format(time.DateOnly)
	var wg sync.WaitGroup
	var mu sync.Mutex
	booked, full := 0, 0
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := e.tdb.WithStore(ctx, e.storeID, func(tx db.TenantTx) error {
				return e.svc.Shipping.BookSlot(ctx, tx, uuid.MustParse(doha), day, "09:00-12:00", fmt.Sprintf("checkout-%d", i), time.Now().Add(15*time.Minute))
			})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				booked++
			case errors.Is(err, shipping.ErrSlotFull):
				full++
			default:
				t.Errorf("unexpected: %v", err)
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, 5, booked)
	assert.Equal(t, 35, full)

	// Releasing frees a place; booking again with the same ref moves the hold.
	require.NoError(t, e.tdb.WithStore(ctx, e.storeID, func(tx db.TenantTx) error {
		var ref string
		if err := tx.QueryRow(ctx, `SELECT ref FROM delivery_slot_holds LIMIT 1`).Scan(&ref); err != nil {
			return err
		}
		if err := e.svc.Shipping.ReleaseSlot(ctx, tx, ref); err != nil {
			return err
		}
		return e.svc.Shipping.BookSlot(ctx, tx, uuid.MustParse(doha), day, "09:00-12:00", "late", time.Now().Add(time.Minute))
	}))
	// Tomorrow is fine; today is before the lead time.
	err := e.tdb.WithStore(ctx, e.storeID, func(tx db.TenantTx) error {
		return e.svc.Shipping.BookSlot(ctx, tx, uuid.MustParse(doha), now.Format(time.DateOnly), "09:00-12:00", "early", time.Now().Add(time.Minute))
	})
	assert.ErrorIs(t, err, shipping.ErrSlotUnavailable)

	// Expired holds are swept.
	_, err = e.owner.Exec(context.Background(), `UPDATE delivery_slot_holds SET expires_at = now() - interval '1 minute' WHERE ref = 'late'`)
	require.NoError(t, err)
	w := &shipping.ExpireSlotHoldsWorker{Shipping: e.svc.Shipping, Pool: e.plat}
	require.NoError(t, w.Work(context.Background(), nil))
	var n int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT booked FROM delivery_slot_capacity`).Scan(&n))
	assert.Equal(t, 4, n)
}

// A location without an address has no address lines: the API sends []
// (null crashed the settings page).
func TestShippingListsLocationWithoutAddress(t *testing.T) {
	e := newEnv(t)
	// Locations from before addresses were structured can have address '{}'.
	locID := uuid.New()
	_, err := e.owner.Exec(context.Background(), `INSERT INTO locations (store_id, id, name, address) VALUES ($1, $2, 'Main location', '{}')`, e.storeID, locID)
	require.NoError(t, err)
	loc := map[string]any{"id": locID.String()}
	e.provisionShipping()
	for _, path := range []string{"/shipping/local-delivery", "/shipping/pickup"} {
		status, out := e.do(plain(e.ownerID), http.MethodGet, e.store(path), nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		assert.Equal(t, []any{}, out["data"].([]any)[0].(map[string]any)["location"].(map[string]any)["address"], path)
	}
	_, ld := e.do(plain(e.ownerID), http.MethodGet, e.store("/shipping/local-delivery/"+loc["id"].(string)), nil)
	assert.Equal(t, []any{}, ld["location"].(map[string]any)["address"])
}
