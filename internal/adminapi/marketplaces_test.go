package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/marketplaces"
)

// fakeSPAPI answers like Amazon's Selling Partner API (LWA tokens, sellers,
// catalog, listings, orders 2026-01-01, v0 shipment confirmation, finances).
type fakeSPAPI struct {
	mu         sync.Mutex
	puts       map[string]map[string]any // sku -> body
	patches    map[string][]map[string]any
	deleted    []string
	orders     []map[string]any
	shipments  []map[string]any
	tokenCalls int
}

func newFakeSPAPI(t *testing.T) (*fakeSPAPI, *httptest.Server) {
	f := &fakeSPAPI{puts: map[string]map[string]any{}, patches: map[string][]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		reply := func(code int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			if v != nil {
				_ = json.NewEncoder(w).Encode(v)
			}
		}
		if r.URL.Path == "/auth/o2/token" {
			_ = r.ParseForm()
			f.tokenCalls++
			if r.PostForm.Get("refresh_token") != "Atzr|good" {
				reply(400, map[string]any{"error": "invalid_grant", "error_description": "The refresh token is invalid."})
				return
			}
			reply(200, map[string]any{"access_token": "Atza|token", "expires_in": 3600})
			return
		}
		if r.Header.Get("x-amz-access-token") != "Atza|token" {
			reply(403, map[string]any{"errors": []map[string]any{{"code": "Unauthorized", "message": "Access to requested resource is denied."}}})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		p := r.URL.Path
		switch {
		case p == "/sellers/v1/marketplaceParticipations":
			reply(200, map[string]any{"payload": []map[string]any{{"marketplace": map[string]any{"id": "A2VIGQ35RCS4UG"},
				"participation": map[string]any{"isParticipating": true}}}})
		case p == "/catalog/2022-04-01/items":
			if r.URL.Query().Get("identifiers") == "6291041500213" {
				reply(200, map[string]any{"items": []map[string]any{{"asin": "B0SHIRT001",
					"productTypes": []map[string]any{{"marketplaceId": "A2VIGQ35RCS4UG", "productType": "SHIRT"}}}}})
				return
			}
			reply(200, map[string]any{"items": []any{}})
		case strings.HasPrefix(p, "/listings/2021-08-01/items/SELLER1/"):
			sku := strings.TrimPrefix(p, "/listings/2021-08-01/items/SELLER1/")
			switch r.Method {
			case http.MethodPut:
				f.puts[sku] = body
				reply(200, map[string]any{"sku": sku, "status": "ACCEPTED", "submissionId": "s1", "issues": []any{}})
			case http.MethodPatch:
				f.patches[sku] = append(f.patches[sku], body)
				reply(200, map[string]any{"sku": sku, "status": "ACCEPTED", "submissionId": "s2", "issues": []any{}})
			case http.MethodDelete:
				f.deleted = append(f.deleted, sku)
				reply(200, map[string]any{"sku": sku, "status": "ACCEPTED"})
			case http.MethodGet:
				reply(200, map[string]any{"sku": sku, "summaries": []map[string]any{{"marketplaceId": "A2VIGQ35RCS4UG", "asin": "B0" + sku,
					"productType": "SHIRT", "status": []string{"BUYABLE", "DISCOVERABLE"}}}, "issues": []any{}})
			}
		case p == "/orders/2026-01-01/orders":
			q := r.URL.Query()
			if q.Get("lastUpdatedAfter") == "" || !strings.Contains(q.Get("includedData"), "RECIPIENT") {
				reply(400, map[string]any{"errors": []map[string]any{{"code": "InvalidInput", "message": "bad query"}}})
				return
			}
			reply(200, map[string]any{"orders": f.orders, "pagination": map[string]any{}})
		case strings.HasSuffix(p, "/shipmentConfirmation"):
			body["order"] = strings.TrimSuffix(strings.TrimPrefix(p, "/orders/v0/orders/"), "/shipmentConfirmation")
			f.shipments = append(f.shipments, body)
			reply(204, nil)
		case strings.HasPrefix(p, "/finances/v0/orders/"):
			reply(200, map[string]any{"payload": map[string]any{"FinancialEvents": map[string]any{"ShipmentEventList": []map[string]any{{
				"ShipmentItemList": []map[string]any{{"ItemFeeList": []map[string]any{
					{"FeeType": "Commission", "FeeAmount": map[string]any{"CurrencyCode": "AED", "CurrencyAmount": -12.5}},
					{"FeeType": "FixedClosingFee", "FeeAmount": map[string]any{"CurrencyCode": "AED", "CurrencyAmount": -2.5}}}}}}}}}})
		default:
			reply(404, map[string]any{"errors": []map[string]any{{"code": "NotFound", "message": p}}})
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func amazonOrder(id, status string, items ...map[string]any) map[string]any {
	return map[string]any{"orderId": id, "createdTime": "2026-11-29T08:00:00Z", "lastUpdatedTime": "2026-11-29T08:05:00Z",
		"salesChannel": map[string]any{"channelName": "Amazon.ae", "marketplaceId": "A2VIGQ35RCS4UG"},
		"buyer":        map[string]any{"buyerName": "Sara Ali", "buyerEmail": "xyz123@marketplace.amazon.ae"},
		"recipient": map[string]any{"deliveryAddress": map[string]any{"name": "Sara Ali", "addressLine1": "Al Wasl Road 12", "city": "Dubai",
			"stateOrRegion": "Dubai", "countryCode": "AE", "phone": "+971501234567"}},
		"proceeds":    map[string]any{"grandTotal": map[string]any{"amount": "232.30", "currencyCode": "AED"}},
		"fulfillment": map[string]any{"fulfillmentStatus": status, "fulfilledBy": "MERCHANT"},
		"orderItems":  items}
}

func amazonItem(id, sku string, qty int, item, shipping string) map[string]any {
	return map[string]any{"orderItemId": id, "quantityOrdered": qty, "product": map[string]any{"asin": "B0SHIRT001", "sellerSku": sku, "title": "Shirt"},
		"proceeds": map[string]any{"breakdowns": []map[string]any{
			{"type": "ITEM", "subtotal": map[string]any{"amount": item, "currencyCode": "AED"}},
			{"type": "SHIPPING", "subtotal": map[string]any{"amount": shipping, "currencyCode": "AED"}}}}}
}

// Amazon: connect (credentials checked, exchange rate required), list a
// product that matches an ASIN by barcode and one that needs a category
// mapping, push price (rate + markup) and stock (minus the buffer), a store
// sale lowers Amazon's quantity, an Amazon order comes in once (priced back
// in the store currency, stock committed, no email to the buyer), its
// fulfilment is confirmed to Amazon with tracking, its fees are imported,
// and a cancellation there cancels it here.
func TestAmazonMarketplace(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	owner := plain(e.ownerID)
	f, srv := newFakeSPAPI(t)
	amz := marketplaces.NewAmazon()
	amz.BaseURL, amz.SandboxURL, amz.TokenURL, amz.Pace = srv.URL, srv.URL, srv.URL+"/auth/o2/token", 0
	mk := e.svc.Marketplaces
	mk.SetConnector(marketplaces.ChannelAmazon, amz)
	clock := time.Now()
	mk.SetClock(func() time.Time { return clock })

	status, chans := e.do(owner, http.MethodGet, e.store("/channels"), nil)
	require.Equal(t, http.StatusOK, status, "%v", chans)
	list := chans["data"].([]any)
	assert.Equal(t, "amazon", list[0].(map[string]any)["channel"])
	for _, c := range list {
		if c.(map[string]any)["channel"] == "noon" {
			assert.Equal(t, false, c.(map[string]any)["available"], "noon needs a partnership")
		}
	}

	creds := map[string]any{"seller_id": "SELLER1", "client_id": "amzn1.application-oa2-client.x", "client_secret": "secret-1",
		"refresh_token": "Atzr|bad"}
	body := map[string]any{"channel": "amazon", "marketplace_ids": []string{"A2VIGQ35RCS4UG"}, "credentials": creds,
		"settings": map[string]any{"price_rule": "markup", "markup": "10", "stock_buffer": 1, "import_orders": true, "marketplace_invoices": true}}
	status, out := e.do(owner, http.MethodPost, e.store("/channels"), body)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "no AED rate: %v", out)
	body["settings"].(map[string]any)["rates"] = map[string]any{"AED": "1.01"}
	status, out = e.do(owner, http.MethodPost, e.store("/channels"), body)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "refused credentials: %v", out)
	creds["refresh_token"] = "Atzr|good"
	status, conn := e.do(owner, http.MethodPost, e.store("/channels"), body)
	require.Equal(t, http.StatusCreated, status, "%v", conn)
	connID := conn["id"].(string)
	assert.Equal(t, "••••good", conn["credentials"].(map[string]any)["refresh_token"], "masked")
	var enc []byte
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT credentials_encrypted FROM channel_connections WHERE id = $1`, connID).Scan(&enc))
	assert.NotContains(t, string(enc), "Atzr|good", "encrypted")

	shirt := e.stocked("Amazon Shirt", "100.00", 5)
	_, err := e.owner.Exec(context.Background(), `UPDATE variants SET barcode = '6291041500213', sku = 'AMZ-SHIRT' WHERE id = $1`, shirt.variant)
	require.NoError(t, err)
	hat := e.stocked("Amazon Hat", "50.00", 3)
	_, err = e.owner.Exec(context.Background(), `UPDATE variants SET sku = 'AMZ-HAT' WHERE id = $1`, hat.variant)
	require.NoError(t, err)
	nosku := e.stocked("No SKU", "10.00", 3)
	_, err = e.owner.Exec(context.Background(), `UPDATE variants SET sku = '' WHERE id = $1`, nosku.variant)
	require.NoError(t, err)
	productOf := func(variant string) string {
		var id string
		require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT product_id FROM variants WHERE id = $1`, variant).Scan(&id))
		return id
	}
	status, pub := e.do(owner, http.MethodPost, e.store("/channels/"+connID+"/listings"), map[string]any{
		"product_ids": []string{productOf(shirt.variant), productOf(hat.variant), productOf(nosku.variant)}})
	require.Equal(t, http.StatusOK, status, "%v", pub)
	assert.EqualValues(t, 2, pub["listed"])
	assert.Len(t, pub["skipped"], 1, "a variant without a SKU")

	ctx := context.Background()
	require.NoError(t, mk.Sync(ctx, e.storeID))
	put := f.puts["AMZ-SHIRT"]
	require.NotNil(t, put)
	assert.Equal(t, "LISTING_OFFER_ONLY", put["requirements"])
	attrs := put["attributes"].(map[string]any)
	assert.Equal(t, "B0SHIRT001", attrs["merchant_suggested_asin"].([]any)[0].(map[string]any)["value"])
	offer := attrs["purchasable_offer"].([]any)[0].(map[string]any)
	assert.Equal(t, "AED", offer["currency"])
	assert.InDelta(t, 111.10, offer["our_price"].([]any)[0].(map[string]any)["schedule"].([]any)[0].(map[string]any)["value_with_tax"], 0.001,
		"100 QAR × 1.01 + 10%")
	assert.EqualValues(t, 4, attrs["fulfillment_availability"].([]any)[0].(map[string]any)["quantity"], "5 minus the buffer of 1")
	assert.Nil(t, f.puts["AMZ-HAT"], "no barcode match and no category: not sent")

	listings := func(st string) []any {
		status, out := e.do(owner, http.MethodGet, e.store("/channels/"+connID+"/listings?status="+st), nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		return out["data"].([]any)
	}
	bad := listings("error")
	require.Len(t, bad, 1)
	assert.Contains(t, bad[0].(map[string]any)["errors"].([]any)[0].(map[string]any)["message"], "category")

	// Map the hat's category: it goes as a new product of that type.
	_, err = e.owner.Exec(context.Background(), `INSERT INTO taxonomy_categories (id, level, name_en, full_name_en) VALUES ('zt-1-2', 1, 'Hats', 'Hats')
		ON CONFLICT DO NOTHING`)
	require.NoError(t, err)
	_, err = e.owner.Exec(context.Background(), `UPDATE products SET category_id = 'zt-1-2' WHERE id = $1`, productOf(hat.variant))
	require.NoError(t, err)
	status, out = e.do(owner, http.MethodPut, e.store("/channels/"+connID+"/mappings"), map[string]any{"taxonomy_id": "zt-1-2",
		"external_category": "HAT", "attributes": map[string]any{"material": "cotton"}})
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	require.NoError(t, mk.Sync(ctx, e.storeID))
	hput := f.puts["AMZ-HAT"]
	require.NotNil(t, hput)
	assert.Equal(t, "HAT", hput["productType"])
	assert.Equal(t, "LISTING", hput["requirements"])
	hattrs := hput["attributes"].(map[string]any)
	assert.Equal(t, "Amazon Hat", hattrs["item_name"].([]any)[0].(map[string]any)["value"])
	assert.Equal(t, "cotton", hattrs["material"].([]any)[0].(map[string]any)["value"])

	// Amazon accepts them (checked after a couple of minutes).
	clock = clock.Add(3 * time.Minute)
	require.NoError(t, mk.Sync(ctx, e.storeID))
	assert.Len(t, listings("active"), 2)

	// A sale on the store: Amazon's quantity follows.
	status, out = e.adjust("amz-1", map[string]any{"inventory_item_id": shirt.item, "location_id": shirt.location, "state": "available", "set": 3})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	require.NoError(t, mk.Sync(ctx, e.storeID))
	patches := f.patches["AMZ-SHIRT"]
	require.NotEmpty(t, patches)
	last := patches[len(patches)-1]["patches"].([]any)
	var qty any
	for _, p := range last {
		if p.(map[string]any)["path"] == "/attributes/fulfillment_availability" {
			qty = p.(map[string]any)["value"].([]any)[0].(map[string]any)["quantity"]
		}
	}
	assert.EqualValues(t, 2, qty)

	// An Amazon order comes in, once.
	f.mu.Lock()
	f.orders = []map[string]any{amazonOrder("406-1111111-1111111", "UNSHIPPED", amazonItem("OI-1", "AMZ-SHIRT", 2, "222.20", "10.10"))}
	f.mu.Unlock()
	emails := e.queued("order_confirmation")
	for range 2 {
		require.NoError(t, mk.Import(ctx, e.storeID))
	}
	var orderID string
	var n int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM orders WHERE store_id = $1 AND source = 'marketplace_amazon'`,
		e.storeID).Scan(&n))
	assert.Equal(t, 1, n, "no duplicate on a repeated import")
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT order_id FROM channel_orders WHERE external_order_id = '406-1111111-1111111'`).Scan(&orderID))
	o := e.order(orderID)
	assert.Equal(t, "marketplace_amazon", o["source"])
	assert.Equal(t, "paid", o["financial_status"])
	assert.Equal(t, "406-1111111-1111111", o["channel"].(map[string]any)["external_order_id"])
	assert.Equal(t, "220.00", o["subtotal"], "222.20 AED at 1.01")
	assert.Equal(t, emails, e.queued("order_confirmation"), "Amazon tells its buyer, not us")
	avail, committed := e.levels(shirt.item, shirt.location)
	assert.Equal(t, []int{1, 2}, []int{avail, committed}, "stock committed from the same pool")
	e.drainEvents()
	require.NoError(t, mk.Sync(ctx, e.storeID))
	patches = f.patches["AMZ-SHIRT"]
	for _, p := range patches[len(patches)-1]["patches"].([]any) {
		if p.(map[string]any)["path"] == "/attributes/fulfillment_availability" {
			qty = p.(map[string]any)["value"].([]any)[0].(map[string]any)["quantity"]
		}
	}
	assert.EqualValues(t, 0, qty, "1 left, minus the buffer")

	// Shipped from here: Amazon gets the tracking.
	status, ful := e.do(owner, http.MethodPost, e.store("/orders/"+orderID+"/fulfillments"), map[string]any{"fulfillment_order_id": firstFO(o)["id"],
		"tracking_company": "DHL Express", "tracking_number": "1234567890"})
	require.Equal(t, http.StatusCreated, status, "%v", ful)
	e.drainEvents()
	require.NoError(t, mk.Sync(ctx, e.storeID))
	require.Len(t, f.shipments, 1)
	sh := f.shipments[0]
	assert.Equal(t, "406-1111111-1111111", sh["order"])
	assert.Equal(t, "A2VIGQ35RCS4UG", sh["marketplaceId"])
	pkg := sh["packageDetail"].(map[string]any)
	assert.Equal(t, "DHL", pkg["carrierCode"])
	assert.Equal(t, "1234567890", pkg["trackingNumber"])
	assert.Equal(t, "OI-1", pkg["orderItems"].([]any)[0].(map[string]any)["orderItemId"])
	require.NoError(t, mk.Sync(ctx, e.storeID))
	assert.Len(t, f.shipments, 1, "confirmed once")

	// Fees, once settled.
	require.NoError(t, mk.Fees(ctx, e.storeID))
	var fees int64
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT fees FROM channel_orders WHERE external_order_id = '406-1111111-1111111'`).Scan(&fees))
	assert.Equal(t, int64(1500), fees)
	status, rep := e.do(owner, http.MethodGet, e.store("/analytics/reports/marketplace_sales"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)

	// Cancelled on Amazon before shipping: cancelled here, stock back.
	f.mu.Lock()
	f.orders = []map[string]any{amazonOrder("406-2222222-2222222", "UNSHIPPED", amazonItem("OI-9", "AMZ-HAT", 1, "55.55", "0.00"))}
	f.mu.Unlock()
	require.NoError(t, mk.Import(ctx, e.storeID))
	var second string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT order_id FROM channel_orders WHERE external_order_id = '406-2222222-2222222'`).Scan(&second))
	_, committed = e.levels(hat.item, hat.location)
	assert.Equal(t, 1, committed)
	f.mu.Lock()
	f.orders = []map[string]any{amazonOrder("406-2222222-2222222", "CANCELLED", amazonItem("OI-9", "AMZ-HAT", 1, "55.55", "0.00"))}
	f.mu.Unlock()
	require.NoError(t, mk.Import(ctx, e.storeID))
	assert.NotNil(t, e.order(second)["cancelled_at"])
	_, committed = e.levels(hat.item, hat.location)
	assert.Equal(t, 0, committed, "stock back")

	// Taken off Amazon.
	status, out = e.do(owner, http.MethodPost, e.store("/channels/"+connID+"/listings/remove"), map[string]any{"product_ids": []string{productOf(hat.variant)}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	require.NoError(t, mk.Sync(ctx, e.storeID))
	assert.Contains(t, f.deleted, "AMZ-HAT")
}
