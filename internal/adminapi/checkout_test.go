package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Stand-ins for payments (12) and orders (13): cash on delivery, and an
// order id per checkout.
type fakePayments struct{}

func (fakePayments) Methods(context.Context, db.TenantTx, checkout.MethodsInput) ([]checkout.PaymentMethod, error) {
	return []checkout.PaymentMethod{{Handle: "cod", Kind: "cod", Title: "Cash on delivery"}}, nil
}

func (fakePayments) Start(_ context.Context, _ db.TenantTx, r checkout.PaymentRequest) (checkout.PaymentStart, error) {
	return checkout.PaymentStart{Payment: &checkout.PaymentResult{Method: r.Method, Status: "pending", Amount: r.Amount}}, nil
}

type fakeOrders struct{ created atomic.Int32 }

func (o *fakeOrders) CreateFromCheckout(context.Context, db.TenantTx, checkout.Completed) (uuid.UUID, error) {
	o.created.Add(1)
	return uuid.New(), nil
}

// shopper drives the storefront like a browser: cookies kept between requests.
type shopper struct {
	t       *testing.T
	h       http.Handler
	cookies map[string]*http.Cookie
}

func (e *env) shopper() *shopper {
	sc, err := tenancy.NewResolver(e.tdb.Pool(), e.rc, slog.New(slog.NewTextHandler(io.Discard, nil))).ByID(context.Background(), e.storeID)
	require.NoError(e.t, err)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(tenancy.NewContext(r.Context(), sc)))
		})
	})
	e.svc.Checkout.StorefrontRoutes(r)
	e.svc.Payments.StorefrontRoutes(r)
	e.svc.Invoices.StorefrontRoutes(r)
	return &shopper{t: e.t, h: r, cookies: map[string]*http.Cookie{}}
}

// shopRes is the part of a response the tests look at.
type shopRes struct {
	StatusCode int
	Header     http.Header
}

func (s *shopper) do(method, path, contentType string, body io.Reader, hdr ...string) (shopRes, []byte) {
	s.t.Helper()
	req := httptest.NewRequestWithContext(s.t.Context(), method, "https://shop.sooquna.test"+path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	for _, c := range s.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, req)
	res := rec.Result()
	defer res.Body.Close()
	for _, c := range res.Cookies() {
		s.cookies[c.Name] = c
	}
	out, _ := io.ReadAll(res.Body)
	return shopRes{StatusCode: res.StatusCode, Header: res.Header}, out
}

func (s *shopper) json(method, path string, body any, hdr ...string) (int, map[string]any) {
	s.t.Helper()
	var buf io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		buf = bytes.NewReader(raw)
	}
	res, raw := s.do(method, path, "application/json", buf, hdr...)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

func (s *shopper) api(method, token, sub string, body any) (int, map[string]any) {
	return s.json(method, "/checkouts/"+token+"/api"+sub, body, "X-Sooquna-Checkout", "1")
}

// storeWithStock: a location, a General profile with a Standard rate, and a
// shirt with 3 in stock.
func (e *env) storeWithStock() (variant string) {
	e.t.Helper()
	doha := e.location("Doha")
	e.provisionShipping()
	g := e.generalProfile()
	group := g["groups"].([]any)[0].(map[string]any)
	zone := group["zones"].([]any)[0].(map[string]any)
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/shipping/profiles/"+g["id"].(string)), map[string]any{
		"name": "General", "version": g["version"], "groups": []any{map[string]any{"id": group["id"], "location_ids": []string{doha},
			"zones": []any{map[string]any{"id": zone["id"], "name": "Domestic", "countries": []any{map[string]any{"code": "QA"}},
				"rates": []any{map[string]any{"name": "Standard", "price": "15"}}}}}}})
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	shirt := tshirt("Checkout Tee")
	shirt["variants"] = []map[string]any{{"options": []string{"S", "Red"}, "price": "50", "sku": "CT-S",
		"inventory_quantities": []map[string]any{{"location_id": doha, "available": 3}}}}
	p := e.createProduct(shirt)
	return e.variantOf(p, 0)
}

var tokenRe = regexp.MustCompile(`/checkouts/([a-z0-9]+)`)

func TestCartAjaxAPI(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	s := e.shopper()

	status, item := s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	require.Equal(t, http.StatusOK, status, "%v", item)
	assert.Equal(t, variant, item["variant_id"])
	assert.Equal(t, float64(5000), item["price"], "minor units, like Sooquna")
	require.NotNil(t, s.cookies[checkout.CartCookie], "the cart cookie is set")

	// The same variant merges; other properties make a new line.
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	status, out := s.json(http.MethodPost, "/cart/add.js", map[string]any{"items": []any{
		map[string]any{"id": variant, "quantity": 1, "properties": map[string]string{"Engraving": "Noor"}}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, cart := s.json(http.MethodGet, "/cart.js", nil)
	require.Equal(t, http.StatusOK, status)
	items := cart["items"].([]any)
	require.Len(t, items, 2)
	assert.Equal(t, float64(3), cart["item_count"])
	assert.Equal(t, float64(15000), cart["total_price"])

	// Stock: only 3 exist, so adding a 4th fails with Sooquna's 422 shape.
	status, out = s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	assert.Equal(t, 422, status)
	assert.Equal(t, "Cart Error", out["message"])
	assert.Contains(t, out["description"], "3 available")

	// change.js by line; update.js by key; 0 removes.
	key := items[1].(map[string]any)["key"].(string)
	status, cart = s.json(http.MethodPost, "/cart/change.js", map[string]any{"line": 2, "quantity": 0})
	require.Equal(t, http.StatusOK, status, "%v", cart)
	assert.Len(t, cart["items"], 1)
	status, cart = s.json(http.MethodPost, "/cart/update.js", map[string]any{"updates": map[string]any{variant: 9}, "note": "Gift wrap", "attributes": map[string]string{"gift": "yes"}})
	require.Equal(t, http.StatusOK, status, "%v", cart)
	assert.Equal(t, float64(3), cart["item_count"], "capped at the 3 in stock")
	assert.Equal(t, "Gift wrap", cart["note"])
	_ = key

	// A theme's product form posts to /cart/add and lands on /cart.
	s2 := e.shopper()
	res, _ := s2.do(http.MethodPost, "/cart/add", "application/x-www-form-urlencoded", strings.NewReader(url.Values{"id": {variant}, "quantity": {"1"}}.Encode()))
	assert.Equal(t, http.StatusSeeOther, res.StatusCode)
	assert.Equal(t, "/cart", res.Header.Get("Location"))
	res, page := s2.do(http.MethodGet, "/cart", "", nil)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(page), "Checkout Tee")

	status, cart = s.json(http.MethodPost, "/cart/clear.js", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, float64(0), cart["item_count"])
}

func TestCheckoutFlow(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	orders := &fakeOrders{}
	e.svc.Checkout.SetPayments(fakePayments{})
	e.svc.Checkout.SetOrders(orders)
	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 2})

	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	res, page := s.do(http.MethodGet, "/checkouts/"+token, "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode, "%s", page)
	assert.Contains(t, string(page), "Pay now")
	assert.Contains(t, res.Header.Get("Content-Security-Policy"), "script-src 'self'")

	// The API needs the checkout header (CSRF).
	status, _ := s.json(http.MethodPatch, "/checkouts/"+token+"/api", map[string]any{"email": "x@example.com"})
	assert.Equal(t, http.StatusForbidden, status)

	// Paying too early: field errors.
	status, out := s.api(http.MethodPost, token, "/complete", map[string]any{"signature": "x", "payment_method": "cod"})
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	fields := map[string]bool{}
	for _, fe := range out["errors"].([]any) {
		fields[fe.(map[string]any)["field"].(string)] = true
	}
	assert.True(t, fields["email"])
	assert.True(t, fields["shipping_address.country_code"])

	// Contact and a Qatar address: the Standard rate is offered and chosen.
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "Noor@Example.com",
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Noor", "last_name": "Hassan", "city": "Doha",
			"address1": "Building 12, Street 950, Zone 66"}})
	require.Equal(t, http.StatusOK, status, "%v", view)
	assert.Contains(t, view["html"].(map[string]any)["options"], "Standard")
	assert.NotContains(t, view["blockers"], "delivery")
	sig := view["signature"].(string)

	// A wrong code is rejected with Sooquna's message.
	status, out = s.api(http.MethodPatch, token, "", map[string]any{"add_code": "NOPE"})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Contains(t, out["detail"], "valid discount code")

	// The price changes before paying: blocked, and the new view is returned.
	_, err := e.owner.Exec(context.Background(), `UPDATE variants SET price = 6000 WHERE id = $1`, variant)
	require.NoError(t, err)
	status, out = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": sig, "payment_method": "cod"})
	require.Equal(t, http.StatusConflict, status, "%v", out)
	assert.Equal(t, "price_changed", out["code"])
	newSig := out["view"].(map[string]any)["signature"].(string)
	assert.NotEqual(t, sig, newSig)
	assert.Contains(t, out["view"].(map[string]any)["html"].(map[string]any)["summary"], "135.00", "2 × 60 + 15 shipping")
	assert.Equal(t, int32(0), orders.created.Load(), "no order at a stale price")

	// Double clicks and retries: exactly one order.
	var wg sync.WaitGroup
	results := make([]int, 10)
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": newSig, "payment_method": "cod"})
		}()
	}
	wg.Wait()
	for _, st := range results {
		assert.Equal(t, http.StatusOK, st)
	}
	assert.Equal(t, int32(1), orders.created.Load())

	// Stock moved from available to committed; the cart is gone.
	var available, committed int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT sum(l.available), sum(l.committed) FROM inventory_levels l
		JOIN inventory_items i ON i.id = l.inventory_item_id WHERE i.variant_id = $1`, variant).Scan(&available, &committed))
	assert.Equal(t, 1, available)
	assert.Equal(t, 2, committed)
	_, cart := s.json(http.MethodGet, "/cart.js", nil)
	assert.Equal(t, float64(0), cart["item_count"])

	res, page = s.do(http.MethodGet, "/checkouts/"+token+"/thank-you", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(page), "Thank you, Noor!")
	res, _ = s.do(http.MethodGet, "/checkouts/"+token, "", nil)
	assert.Equal(t, http.StatusSeeOther, res.StatusCode, "a completed checkout goes to its thank-you page")
}

func TestCheckoutWithoutPaymentsOrOrders(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	status, view := s.api(http.MethodGet, token, "", nil)
	require.Equal(t, http.StatusOK, status, "%v", view)
	assert.Contains(t, view["blockers"], "payments", "Pay now stays disabled until module 12")
}

func TestAbandonedCheckoutsAndSettings(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	status, _ := s.api(http.MethodPatch, token, "", map[string]any{"email": "late@example.com"})
	require.Equal(t, http.StatusOK, status)

	// An hour of silence with contact details: abandoned.
	_, err := e.owner.Exec(context.Background(), `UPDATE checkouts SET last_activity_at = now() - interval '2 hours' WHERE token = $1`, token)
	require.NoError(t, err)
	w := &checkout.SweepWorker{Pool: e.plat}
	require.NoError(t, w.Work(context.Background(), nil))
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/abandoned-checkouts"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	require.Len(t, out["data"], 1)
	row := out["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "late@example.com", row["email"])
	assert.Contains(t, row["recovery_url"], "/checkouts/"+token)
	status, one := e.do(plain(e.ownerID), http.MethodGet, e.store("/abandoned-checkouts/"+row["id"].(string)), nil)
	require.Equal(t, http.StatusOK, status, "%v", one)
	assert.NotNil(t, one["pricing"])

	// Settings > Checkout.
	status, st := e.do(plain(e.ownerID), http.MethodGet, e.store("/checkout/settings"), nil)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Equal(t, "email", st["contact_method"])
	st["contact_method"], st["tipping_enabled"], st["accent_color"] = "email_or_phone", true, "#0a7cff"
	status, st = e.do(plain(e.ownerID), http.MethodPatch, e.store("/checkout/settings"), st)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Equal(t, float64(1), st["version"], "the first save creates the settings")
	res, css := s.do(http.MethodGet, "/checkouts/"+token+"/brand.css", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(css), "#0a7cff")
	st["accent_color"] = "red"
	status, _ = e.do(plain(e.ownerID), http.MethodPatch, e.store("/checkout/settings"), st)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	_ = time.Now
}

// The whole pipeline: an automatic 10% order discount, a free shipping code
// and UAE VAT added on top (prices exclude tax).
func TestCheckoutPricingPipeline(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	variant := e.storeWithStock()
	g := e.generalProfile()
	group := g["groups"].([]any)[0].(map[string]any)
	status, out := e.do(owner, http.MethodPut, e.store("/shipping/profiles/"+g["id"].(string)), map[string]any{
		"name": "General", "version": g["version"], "groups": []any{map[string]any{"id": group["id"], "location_ids": group["location_ids"],
			"zones": []any{map[string]any{"name": "UAE", "countries": []any{map[string]any{"code": "AE"}},
				"rates": []any{map[string]any{"name": "Standard", "price": "20"}}}}}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	_, ts := e.do(owner, http.MethodGet, e.store("/tax/settings"), nil)
	status, out = e.do(owner, http.MethodPatch, e.store("/tax/settings"), map[string]any{"prices_include_tax": false, "charge_tax_on_shipping": false,
		"rounding": "per_line", "display_mode": "exclusive", "version": ts["version"]})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/tax/registrations"), map[string]any{"country": "AE"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/discounts"), map[string]any{"method": "automatic", "type": "order", "title": "Eid sale",
		"value_type": "percentage", "value": "10", "combines_with": map[string]any{"shipping": true}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/discounts"), map[string]any{"method": "code", "type": "shipping", "code": "FREESHIP",
		"combines_with": map[string]any{"order": true}})
	require.Equal(t, http.StatusCreated, status, "%v", out)

	e.svc.Checkout.SetPayments(fakePayments{})
	e.svc.Checkout.SetOrders(&fakeOrders{})
	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 2})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "a@example.ae",
		"shipping_address": map[string]any{"country_code": "AE", "last_name": "Ali", "address1": "1 Marina", "city": "Dubai Marina", "province_code": "DU"}})
	require.Equal(t, http.StatusOK, status, "%v", view)
	status, view = s.api(http.MethodPatch, token, "", map[string]any{"add_code": "freeship"})
	require.Equal(t, http.StatusOK, status, "%v", view)

	var raw []byte
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT pricing FROM checkouts WHERE token = $1`, token).Scan(&raw))
	var b checkout.Breakdown
	require.NoError(t, json.Unmarshal(raw, &b))
	assert.Equal(t, int64(10000), b.Subtotal, "2 × 50.00")
	assert.Equal(t, int64(1000), b.OrderDiscount, "10% off the order")
	require.NotNil(t, b.Shipping)
	assert.Equal(t, int64(2000), b.Shipping.Price)
	assert.Equal(t, int64(0), b.Shipping.Final, "free with the code")
	assert.Equal(t, int64(450), b.Tax, "5% VAT on 90.00")
	assert.Equal(t, int64(9450), b.Total)
	assert.Equal(t, int64(1000+2000), b.DiscountTotal)
	assert.Contains(t, view["html"].(map[string]any)["summary"], "94.50")
}

// Card testing (specs 34 T4): a checkout gets 30 completion attempts an hour.
func TestCheckoutCompleteVelocity(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	e.svc.Checkout.SetPayments(fakePayments{})
	e.svc.Checkout.SetOrders(&fakeOrders{})
	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	for i := range 30 {
		status, out := s.api(http.MethodPost, token, "/complete", map[string]any{"signature": "x", "payment_method": "cod"})
		require.Equal(t, http.StatusUnprocessableEntity, status, "attempt %d: %v", i+1, out)
	}
	status, out := s.api(http.MethodPost, token, "/complete", map[string]any{"signature": "x", "payment_method": "cod"})
	assert.Equal(t, http.StatusTooManyRequests, status, "%v", out)
	assert.Equal(t, "too_many_attempts", out["code"])
}

// Regional address fields: the merchant turns on Qatar's national address
// and makes the address line optional; checkout shows the fields, requires
// them, keeps their values, and the admin lists every country's fields.
func TestCheckoutRegionalAddressFields(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	e.svc.Checkout.SetPayments(fakePayments{})
	e.svc.Checkout.SetOrders(&fakeOrders{})
	owner := plain(e.ownerID)

	status, list := e.do(owner, http.MethodGet, e.store("/address-schemas"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	countries := []string{}
	for _, s := range list["data"].([]any) {
		countries = append(countries, s.(map[string]any)["country"].(string))
	}
	assert.Equal(t, []string{"AE", "BH", "KW", "OM", "QA", "SA", "*"}, countries)

	status, st := e.do(owner, http.MethodGet, e.store("/checkout/settings"), nil)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Equal(t, map[string]any{}, st["address_fields"], "off by default: the standard form")
	bad := map[string]any{}
	for k, v := range st {
		bad[k] = v
	}
	bad["address_fields"] = map[string]any{"GB": map[string]any{"zone": "required"}}
	status, out := e.do(owner, http.MethodPatch, e.store("/checkout/settings"), bad)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "Britain has no zones: %v", out)
	st["address_fields"] = map[string]any{"QA": map[string]any{"zone": "required", "street": "required", "building": "required",
		"unit": "optional", "landmark": "hidden", "address1": "optional"}}
	status, st = e.do(owner, http.MethodPatch, e.store("/checkout/settings"), st)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Equal(t, map[string]any{"QA": map[string]any{"zone": "required", "street": "required", "building": "required", "unit": "optional",
		"address1": "optional"}}, st["address_fields"], "hidden fields aren't stored")

	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	res, page := s.do(http.MethodGet, "/checkouts/"+token, "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(page), `name="shipping_address[extra.zone]"`, "the store is in Qatar: its fields show")
	assert.Contains(t, string(page), "Building number")
	assert.NotContains(t, string(page), `name="shipping_address[extra.landmark]"`)

	// Without the regional fields: they're required.
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "noor@example.com",
		"shipping_address": map[string]any{"country_code": "QA", "last_name": "Hassan", "city": "Doha", "extra": map[string]any{"zone": "66"}}})
	require.Equal(t, http.StatusOK, status, "%v", view)
	status, out = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
	require.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	fields := map[string]bool{}
	for _, fe := range out["errors"].([]any) {
		fields[fe.(map[string]any)["field"].(string)] = true
	}
	assert.True(t, fields["shipping_address.extra.street"])
	assert.True(t, fields["shipping_address.extra.building"])
	assert.False(t, fields["shipping_address.address1"], "the address line is optional")

	// With them, and no address line: the order goes through and keeps them.
	status, view = s.api(http.MethodPatch, token, "", map[string]any{
		"shipping_address": map[string]any{"country_code": "QA", "last_name": "Hassan", "city": "Doha",
			"extra": map[string]any{"zone": "66", "street": "950", "building": "12", "colour": "blue"}}})
	require.Equal(t, http.StatusOK, status, "%v", view)
	status, out = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	var extra map[string]string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT shipping_address->'extra' FROM checkouts WHERE token = $1`, token).Scan(&extra))
	assert.Equal(t, map[string]string{"zone": "66", "street": "950", "building": "12"}, extra, "known fields only")

	// Another country: its own form (the UAE has nothing turned on).
	status, form := s.api(http.MethodGet, token, "/address?prefix=shipping_address&country=AE", nil)
	require.Equal(t, http.StatusOK, status, "%v", form)
	assert.NotContains(t, form["html"], "extra.")
}

// The pricing pipeline's extension point (specs-v2/00 §4): a stage inserted
// after "lines" (as bundles and B2B price lists will be) changes a price,
// and discounts, tax and totals all follow it.
func TestPricingStageInsert(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	require.ErrorContains(t, e.svc.Checkout.InsertPricingStage("nope", checkout.PricingStageFunc("x", nil)), "no pricing stage")
	var seen []string
	require.NoError(t, e.svc.Checkout.InsertPricingStage("lines", checkout.PricingStageFunc("bundle-price", func(_ context.Context, r *checkout.PricingRun) error {
		seen = append(seen, "bundle-price")
		for i := range r.Out.Lines {
			r.Out.Lines[i].UnitPrice = 4000 // a bundle price instead of 50.00
			r.Out.Lines[i].OriginalLinePrice = 4000 * r.Out.Lines[i].Quantity
			r.Cart.Lines[i].UnitPrice = 4000
			r.Out.OriginalSubtotal = r.Out.Lines[i].OriginalLinePrice
		}
		return nil
	})))
	require.NoError(t, e.svc.Checkout.InsertPricingStage("totals", checkout.PricingStageFunc("last", func(_ context.Context, r *checkout.PricingRun) error {
		seen = append(seen, "last")
		return nil
	})))

	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 2})
	_, cart := s.json(http.MethodGet, "/cart.js", nil)
	assert.Equal(t, float64(8000), cart["total_price"], "2 × 40.00 from the inserted stage")
	assert.Equal(t, []string{"bundle-price", "last"}, seen[:2], "in pipeline order")
}
