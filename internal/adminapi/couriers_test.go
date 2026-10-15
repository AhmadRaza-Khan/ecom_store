package adminapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/couriers"
)

// codOrder places a cash-on-delivery order for qty shirts shipped to Doha
// (2 shirts: 115.00 due).
func (e *env) codOrder(variant string, qty int) map[string]any {
	e.t.Helper()
	var version int
	_ = e.owner.QueryRow(context.Background(), `SELECT version FROM payment_providers WHERE provider = 'cod' AND store_id = $1`, e.storeID).Scan(&version)
	status, out := e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/cod"), map[string]any{"enabled": true, "version": version})
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": qty})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "noor@example.com", "phone": "+97455123456",
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Noor", "last_name": "Hassan", "city": "Doha",
			"address1": "Building 12, Street 950, Zone 66"}})
	require.Equal(e.t, http.StatusOK, status, "%v", view)
	status, out = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	status, list := e.do(plain(e.ownerID), http.MethodGet, e.store("/orders?tab=cod"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", list)
	return e.order(list["data"].([]any)[0].(map[string]any)["id"].(string))
}

type fakeNBox struct {
	mu        sync.Mutex
	orders    []map[string]any
	webhook   string
	cancelled []string
}

func newFakeNBox(t *testing.T) (*fakeNBox, *httptest.Server) {
	f := &fakeNBox{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path == "/api/login" {
			if body["password"] != "nbox-pass" {
				reply(w, http.StatusUnauthorized, map[string]string{"status": "failed", "message": "Invalid username or password"})
				return
			}
			reply(w, http.StatusOK, map[string]string{"status": "success", "token": "shop-token"})
			return
		}
		if r.Header.Get("x-nbox-token") != "shop-token" || r.Header.Get("x-nbox-shop-domain") != "noor.example" {
			reply(w, http.StatusUnauthorized, map[string]string{"status": "failed", "message": "Unauthorized"})
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/api/webhooks":
			f.webhook = body["url"].(string)
			reply(w, http.StatusCreated, map[string]any{"status": "success", "webhook": map[string]any{"id": "wh_1", "secret": "s"}})
		case r.URL.Path == "/api/rates":
			reply(w, http.StatusOK, map[string]any{"status": "success", "rates": []any{
				map[string]any{"service_code": "NBOX", "service_name": "NBOX Same Day", "actualRate": 18, "displayRate": 20}}})
		case r.URL.Path == "/api/order":
			f.orders = append(f.orders, body)
			order := body["order"].(map[string]any)
			ship := "ORD-noor-" + order["orderReference"].(string)
			reply(w, http.StatusOK, map[string]any{"status": "success", "orderNumber": order["orderNumber"], "shipment_id": ship, "awb": ship,
				"tracking_url": "https://nbox.test/track/" + ship})
		case strings.HasPrefix(r.URL.Path, "/api/awb/"):
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write([]byte("%PDF-1.4 nbox label"))
		case r.URL.Path == "/api/order/cancelled":
			f.cancelled = append(f.cancelled, body["orderNumber"].(string))
			reply(w, http.StatusOK, map[string]string{"status": "success"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func TestCourierLabelsNBox(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	variant := e.storeWithStock()
	f, srv := newFakeNBox(t)
	nb := couriers.NewNBox()
	nb.LiveURL, nb.StagingURL = srv.URL, srv.URL
	e.svc.Couriers.SetCarrier(couriers.CarrierNBox, nb)
	owner := plain(e.ownerID)

	// Connect: wrong password is refused; the right one registers our webhook.
	status, out := e.do(owner, http.MethodPut, e.store("/couriers/nbox"), map[string]any{"enabled": true, "test_mode": true,
		"credentials": map[string]string{"email": "noor@example.com", "password": "wrong", "shop_domain": "noor.example"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(owner, http.MethodPut, e.store("/couriers/nbox"), map[string]any{"enabled": true, "test_mode": true,
		"credentials": map[string]string{"email": "noor@example.com", "password": "nbox-pass", "shop_domain": "noor.example"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "••••pass", out["credentials"].(map[string]any)["password"])
	assert.Contains(t, f.webhook, "/hooks/carriers/nbox/"+e.storeID.String()+"?key=")
	status, _ = e.do(owner, http.MethodPost, e.store("/couriers/nbox/test"), nil)
	assert.Equal(t, http.StatusOK, status)

	o := e.codOrder(variant, 2)
	oid := o["id"].(string)
	fo := firstFO(o)["id"].(string)
	status, opts := e.do(owner, http.MethodGet, e.store("/orders/"+oid+"/shipping-labels/options?fulfillment_order_id="+fo), nil)
	require.Equal(t, http.StatusOK, status, "%v", opts)
	require.Len(t, opts["carriers"], 1)
	assert.Equal(t, "115.00", opts["cod"])
	status, quotes := e.do(owner, http.MethodPost, e.store("/orders/"+oid+"/shipping-labels/quotes"), map[string]any{
		"fulfillment_order_id": fo, "carrier": "nbox", "weight_kg": "1.2"})
	require.Equal(t, http.StatusOK, status, "%v", quotes)
	assert.Equal(t, float64(2000), quotes["data"].([]any)[0].(map[string]any)["amount"], "NBOX's customer-facing rate")

	// Buy: COD 115.00 to collect; the items are fulfilled with NBOX's tracking.
	status, sh := e.do(owner, http.MethodPost, e.store("/orders/"+oid+"/shipping-labels"), map[string]any{"fulfillment_order_id": fo, "carrier": "nbox",
		"weight_kg": "1.2", "collect_cod": true, "notify_customer": true})
	require.Equal(t, http.StatusCreated, status, "%v", sh)
	f.mu.Lock()
	sent := f.orders[0]
	f.mu.Unlock()
	assert.Equal(t, "postpaid", sent["order"].(map[string]any)["paymentStatus"])
	assert.InDelta(t, 115.0, sent["order"].(map[string]any)["collectionAmount"], 0.001)
	assert.Equal(t, "Building 12, Street 950, Zone 66", sent["destination"].(map[string]any)["address"])
	assert.Equal(t, "label_pending", sh["status"])
	assert.Equal(t, "115.00", sh["cod"])
	o = e.order(oid)
	assert.Equal(t, "fulfilled", o["fulfillment_status"])
	ful := o["fulfillments"].([]any)[0].(map[string]any)
	assert.Equal(t, "NBOX", ful["tracking_company"])
	assert.Equal(t, sh["tracking_number"], ful["tracking_number"])

	// The label is fetched when NBOX has it ready.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, e.store("/shipments/"+sh["id"].(string)+"/label"), nil)
	req.Header.Set("X-Test-User", e.ownerID.String())
	req.Header.Set("X-Test-AMR", "pwd")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/pdf", rec.Header().Get("Content-Type"))
	assert.True(t, strings.HasPrefix(rec.Body.String(), "%PDF"))

	// Tracking webhooks: an unknown key is refused; NBOX's updates move the fulfillment on.
	hooks := chi.NewRouter()
	e.svc.Couriers.WebhookRoutes(hooks)
	hook := func(path, event string) int {
		raw, _ := json.Marshal(map[string]any{"event": "shipment.update", "data": map[string]any{"shipment_id": sh["tracking_number"], "status_event": event}})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		hooks.ServeHTTP(rec, req)
		return rec.Code
	}
	_, rest, _ := strings.Cut(f.webhook, "/hooks/")
	path := "/hooks/" + rest
	assert.Equal(t, http.StatusForbidden, hook("/hooks/carriers/nbox/"+e.storeID.String()+"?key=nope", "completed"))
	assert.Equal(t, http.StatusOK, hook(path, "shipment.in_transit"))
	assert.Equal(t, http.StatusOK, hook(path, "out_for_delivery"))
	ful = e.order(oid)["fulfillments"].([]any)[0].(map[string]any)
	assert.Equal(t, "out_for_delivery", ful["shipment_status"])
	assert.Equal(t, http.StatusOK, hook(path, "completed"))
	ful = e.order(oid)["fulfillments"].([]any)[0].(map[string]any)
	assert.Equal(t, "delivered", ful["shipment_status"])
	status, list := e.do(owner, http.MethodGet, e.store("/orders/"+oid+"/shipments"), nil)
	require.Equal(t, http.StatusOK, status)
	s0 := list["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "delivered", s0["status"])
	assert.Len(t, s0["events"], 3)

	// Delivered parcels can't be cancelled.
	status, _ = e.do(owner, http.MethodPost, e.store("/shipments/"+sh["id"].(string)+"/cancel"), nil)
	assert.Equal(t, http.StatusConflict, status)
}

func TestCourierLabelsDHL(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	variant := e.storeWithStock()
	var created map[string]any
	var mu sync.Mutex
	var waybills int
	events := []map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "dhl-key" || pass != "dhl-secret" {
			reply(w, http.StatusUnauthorized, map[string]string{"title": "Unauthorized"})
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/shipments":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&created))
			waybills++
			reply(w, http.StatusCreated, map[string]any{"shipmentTrackingNumber": strconv.Itoa(1234567889 + waybills),
				"documents": []any{map[string]any{"typeCode": "label", "imageFormat": "PDF", "content": base64.StdEncoding.EncodeToString([]byte("%PDF-1.7 dhl"))}}})
		case r.URL.Path == "/shipments/1234567890/tracking":
			reply(w, http.StatusOK, map[string]any{"shipments": []any{map[string]any{"events": events}}})
		case r.URL.Path == "/address-validate":
			reply(w, http.StatusOK, map[string]any{"address": []any{}})
		default:
			reply(w, http.StatusNotFound, map[string]string{"detail": "not found"})
		}
	}))
	t.Cleanup(srv.Close)
	dhl := couriers.NewDHL()
	dhl.TestURL, dhl.LiveURL = srv.URL, srv.URL
	e.svc.Couriers.SetCarrier(couriers.CarrierDHL, dhl)
	owner := plain(e.ownerID)
	status, out := e.do(owner, http.MethodPut, e.store("/couriers/dhl_express"), map[string]any{"enabled": true, "test_mode": true,
		"credentials": map[string]string{"api_key": "dhl-key", "api_secret": "dhl-secret", "account_number": "12345"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "the account number is checked: %v", out)
	status, out = e.do(owner, http.MethodPut, e.store("/couriers/dhl_express"), map[string]any{"enabled": true, "test_mode": true,
		"credentials": map[string]string{"api_key": "dhl-key", "api_secret": "dhl-secret", "account_number": "960123456"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, _ = e.do(owner, http.MethodPost, e.store("/couriers/dhl_express/test"), nil)
	assert.Equal(t, http.StatusOK, status)

	o := e.codOrder(variant, 2)
	oid, fo := o["id"].(string), firstFO(o)["id"].(string)
	status, out = e.do(owner, http.MethodPost, e.store("/orders/"+oid+"/shipping-labels"), map[string]any{"fulfillment_order_id": fo,
		"carrier": "dhl_express", "collect_cod": true})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "DHL doesn't collect cash: %v", out)
	status, sh := e.do(owner, http.MethodPost, e.store("/orders/"+oid+"/shipping-labels"), map[string]any{"fulfillment_order_id": fo,
		"carrier": "dhl_express", "service": "N", "weight_kg": "0.8"})
	require.Equal(t, http.StatusCreated, status, "%v", sh)
	assert.Equal(t, "active", sh["status"])
	assert.Equal(t, true, sh["has_label"])
	mu.Lock()
	assert.Equal(t, "N", created["productCode"])
	assert.Equal(t, false, created["content"].(map[string]any)["isCustomsDeclarable"], "domestic")
	assert.Equal(t, "960123456", created["accounts"].([]any)[0].(map[string]any)["number"])
	assert.Equal(t, "QA", created["customerDetails"].(map[string]any)["receiverDetails"].(map[string]any)["postalAddress"].(map[string]any)["countryCode"])
	// Checkpoints arrive newest first: the latest one decides.
	events = []map[string]any{
		{"date": "2026-10-16", "time": "15:00:00", "GMTOffset": "+03:00", "typeCode": "OK", "description": "Delivered"},
		{"date": "2026-10-16", "time": "09:00:00", "GMTOffset": "+03:00", "typeCode": "WC", "description": "With delivery courier"},
		{"date": "2026-10-15", "time": "18:00:00", "GMTOffset": "+03:00", "typeCode": "PU", "description": "Shipment picked up"},
	}
	mu.Unlock()
	w := &couriers.TrackWorker{Couriers: e.svc.Couriers, Pool: e.plat, Log: e.svc.Payments.Log()}
	require.NoError(t, w.Work(context.Background(), nil))
	ful := e.order(oid)["fulfillments"].([]any)[0].(map[string]any)
	assert.Equal(t, "delivered", ful["shipment_status"])
	assert.Contains(t, ful["tracking_url"], "AWB=1234567890")

	// A second order's label is voided here (DHL bills only used waybills) and the items can ship again.
	o2 := e.codOrder(variant, 1)
	status, sh2 := e.do(owner, http.MethodPost, e.store("/orders/"+o2["id"].(string)+"/shipping-labels"), map[string]any{
		"fulfillment_order_id": firstFO(o2)["id"], "carrier": "dhl_express", "weight_kg": "0.5"})
	require.Equal(t, http.StatusCreated, status, "%v", sh2)
	status, out = e.do(owner, http.MethodPost, e.store("/shipments/"+sh2["id"].(string)+"/cancel"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "cancelled", out["status"])
	assert.Equal(t, "unfulfilled", e.order(o2["id"].(string))["fulfillment_status"])
}

func TestCarrierRatesAtCheckout(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	variant := e.storeWithStock()
	f, srv := newFakeNBox(t)
	nb := couriers.NewNBox()
	nb.LiveURL, nb.StagingURL = srv.URL, srv.URL
	e.svc.Couriers.SetCarrier(couriers.CarrierNBox, nb)
	owner := plain(e.ownerID)
	status, out := e.do(owner, http.MethodPut, e.store("/couriers/nbox"), map[string]any{"enabled": true, "test_mode": true,
		"credentials": map[string]string{"email": "noor@example.com", "password": "nbox-pass", "shop_domain": "noor.example"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	_ = f

	// The Domestic zone gets an NBOX rate: quote + 10% + 2.00, fallback 25.00.
	g := e.generalProfile()
	group := g["groups"].([]any)[0].(map[string]any)
	zone := group["zones"].([]any)[0].(map[string]any)
	status, out = e.do(owner, http.MethodPut, e.store("/shipping/profiles/"+g["id"].(string)), map[string]any{
		"name": "General", "version": g["version"], "groups": []any{map[string]any{"id": group["id"], "location_ids": group["location_ids"],
			"zones": []any{map[string]any{"id": zone["id"], "name": "Domestic", "countries": []any{map[string]any{"code": "QA"}},
				"rates": []any{map[string]any{"name": "Standard", "price": "15"},
					map[string]any{"name": "NBOX delivery", "type": "carrier", "carrier": "nbox", "markup_percent": "10", "markup_fixed": "2",
						"fallback": "25"}}}}}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	rates := out["groups"].([]any)[0].(map[string]any)["zones"].([]any)[0].(map[string]any)["rates"].([]any)
	assert.Equal(t, "nbox", rates[1].(map[string]any)["carrier"])
	assert.Equal(t, "10", rates[1].(map[string]any)["markup_percent"])

	shippingHTML := func(city string) string {
		s := e.shopper()
		s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
		res, _ := s.do(http.MethodGet, "/checkout", "", nil)
		token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
		status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "noor@example.com",
			"shipping_address": map[string]any{"country_code": "QA", "first_name": "Noor", "last_name": "Hassan", "city": city,
				"address1": "Building 4, Street 300, Zone 69"}})
		require.Equal(t, http.StatusOK, status, "%v", view)
		h := view["html"].(map[string]any)
		all := ""
		for _, v := range h {
			all += v.(string)
		}
		return all
	}
	// NBOX's display rate 20.00 + 10% + 2.00 = 24.00.
	page := shippingHTML("Lusail")
	assert.Contains(t, page, "NBOX delivery")
	assert.Regexp(t, `NBOX delivery[\s\S]{0,400}24\.00`, page)
	// NBOX down: the fallback (another address, so no quote is cached for it).
	srv.Close()
	page = shippingHTML("Al Wakrah")
	assert.Regexp(t, `NBOX delivery[\s\S]{0,400}25\.00`, page)
}
