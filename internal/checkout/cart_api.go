package checkout

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/storelinks"
)

// CartCookie holds the cart token on the store domain (Sooquna: "cart").
// Themes read it, so it isn't HttpOnly; it only identifies the cart.
const CartCookie = "cart"

// ---------- Sooquna cart JSON ----------

type cartItemJSON struct {
	ID                 uuid.UUID            `json:"id"` // the variant id (Sooquna)
	Key                string               `json:"key"`
	Quantity           int64                `json:"quantity"`
	VariantID          uuid.UUID            `json:"variant_id"`
	ProductID          uuid.UUID            `json:"product_id"`
	Title              string               `json:"title"`
	ProductTitle       string               `json:"product_title"`
	VariantTitle       *string              `json:"variant_title"`
	SKU                string               `json:"sku"`
	Vendor             string               `json:"vendor"`
	ProductType        string               `json:"product_type"`
	Handle             string               `json:"handle"`
	URL                string               `json:"url"`
	Image              *string              `json:"image"`
	Properties         map[string]string    `json:"properties"`
	Price              int64                `json:"price"`
	OriginalPrice      int64                `json:"original_price"`
	DiscountedPrice    int64                `json:"discounted_price"`
	LinePrice          int64                `json:"line_price"`
	OriginalLinePrice  int64                `json:"original_line_price"`
	FinalPrice         int64                `json:"final_price"`
	FinalLinePrice     int64                `json:"final_line_price"`
	TotalDiscount      int64                `json:"total_discount"`
	Discounts          []cartDiscountJSON   `json:"discounts"`
	LineLevelDiscounts []DiscountAllocation `json:"line_level_discount_allocations"`
	RequiresShipping   bool                 `json:"requires_shipping"`
	GiftCard           bool                 `json:"gift_card"`
	Grams              int64                `json:"grams"`
	Taxable            bool                 `json:"taxable"`
}

type cartDiscountJSON struct {
	Title  string `json:"title"`
	Amount int64  `json:"amount"`
}

type cartJSON struct {
	Token                         string             `json:"token"`
	Note                          string             `json:"note"`
	Attributes                    map[string]string  `json:"attributes"`
	OriginalTotalPrice            int64              `json:"original_total_price"`
	TotalPrice                    int64              `json:"total_price"`
	TotalDiscount                 int64              `json:"total_discount"`
	TotalWeight                   int64              `json:"total_weight"`
	ItemCount                     int64              `json:"item_count"`
	Items                         []cartItemJSON     `json:"items"`
	RequiresShipping              bool               `json:"requires_shipping"`
	Currency                      string             `json:"currency"`
	ItemsSubtotalPrice            int64              `json:"items_subtotal_price"`
	CartLevelDiscountApplications []AppliedDiscount  `json:"cart_level_discount_applications"`
	DiscountCodes                 []discountCodeJSON `json:"discount_codes"`
	Problems                      []Problem          `json:"problems,omitempty"`
}

type discountCodeJSON struct {
	Code       string `json:"code"`
	Applicable bool   `json:"applicable"`
}

// toCartJSON builds Sooquna's /cart.js body. Amounts are minor units.
func toCartJSON(c *Cart, b Breakdown) cartJSON {
	out := cartJSON{Token: "", Note: "", Attributes: map[string]string{}, Items: []cartItemJSON{}, Currency: b.Currency,
		CartLevelDiscountApplications: []AppliedDiscount{}, DiscountCodes: []discountCodeJSON{}, Problems: b.Problems}
	if c != nil {
		out.Token, out.Note, out.Attributes = c.Token, c.Note, c.Attributes
		applied := map[string]bool{}
		for _, d := range b.Discounts {
			if d.Code != "" {
				applied[strings.ToLower(d.Code)] = true
			}
		}
		for _, code := range c.DiscountCodes {
			out.DiscountCodes = append(out.DiscountCodes, discountCodeJSON{Code: code, Applicable: applied[strings.ToLower(code)]})
		}
	}
	for _, l := range b.Lines {
		it := cartItemJSON{ID: l.VariantID, Key: l.Key, Quantity: l.Quantity, VariantID: l.VariantID, ProductID: l.ProductID,
			ProductTitle: l.ProductTitle, Title: l.ProductTitle, SKU: l.SKU, Vendor: l.Vendor, ProductType: l.ProductType, Handle: l.Handle,
			URL: storelinks.VariantPath(l.Handle, l.VariantID), Properties: l.Properties, Price: l.UnitPrice,
			OriginalPrice: l.UnitPrice, LinePrice: l.FinalLinePrice, OriginalLinePrice: l.OriginalLinePrice, FinalLinePrice: l.FinalLinePrice,
			TotalDiscount: l.LineDiscount, Discounts: []cartDiscountJSON{}, LineLevelDiscounts: []DiscountAllocation{},
			RequiresShipping: l.RequiresShipping, GiftCard: l.GiftCard, Grams: l.WeightGrams, Taxable: l.Taxable}
		if l.VariantTitle != "" {
			vt := l.VariantTitle
			it.VariantTitle, it.Title = &vt, l.ProductTitle+" - "+vt
		}
		if l.Image != "" {
			img := l.Image
			it.Image = &img
		}
		if l.Quantity > 0 {
			it.FinalPrice = l.FinalLinePrice / l.Quantity
			it.DiscountedPrice = it.FinalPrice
		}
		for _, d := range l.Discounts {
			if d.Class == "product" {
				it.Discounts = append(it.Discounts, cartDiscountJSON{Title: d.Title, Amount: d.Amount})
				it.LineLevelDiscounts = append(it.LineLevelDiscounts, d)
			}
		}
		out.Items = append(out.Items, it)
	}
	for _, d := range b.Discounts {
		if d.Class != "product" {
			out.CartLevelDiscountApplications = append(out.CartLevelDiscountApplications, d)
		}
	}
	out.OriginalTotalPrice = b.OriginalSubtotal
	out.ItemsSubtotalPrice = b.Subtotal
	out.TotalPrice = b.Subtotal - b.OrderDiscount
	out.TotalDiscount = b.OriginalSubtotal - out.TotalPrice
	out.TotalWeight, out.ItemCount, out.RequiresShipping = b.TotalWeight, b.ItemCount, b.RequiresShipping
	return out
}

// ---------- requests ----------

func (s *Service) cartRequest(r *http.Request) CartRequest {
	// The shopper's language: the URL (/ar/cart/add.js), their saved choice,
	// then the browser's (specs 28 §1).
	req := CartRequest{Locale: i18n.Negotiate("", r.Header.Get("Accept-Language"))}
	if l := i18n.PathLocale(r.Context()); l != "" {
		req.Locale, req.LocaleChosen = l, true
	} else if c, err := r.Cookie("localization"); err == nil && c.Value != "" {
		req.Locale, req.LocaleChosen = c.Value, true
	}
	if c, err := r.Cookie(CartCookie); err == nil {
		req.Token = c.Value
	}
	if c, err := r.Cookie(customers.SessionCookie); err == nil && s.customers != nil {
		if sess, err := s.customers.SessionFor(r.Context(), c.Value); err == nil {
			id := sess.CustomerID
			req.CustomerID = &id
		}
	}
	return req
}

func setCartCookie(w http.ResponseWriter, c *Cart) {
	if c == nil {
		return
	}
	// Not HttpOnly: themes read the cart token (as on Sooquna); it only names the cart.
	http.SetCookie(w, &http.Cookie{Name: CartCookie, Value: c.Token, Path: "/", Expires: time.Now().Add(cartTTL), //nolint:gosec // see above
		MaxAge: int(cartTTL.Seconds()), Secure: true, SameSite: http.SameSiteLaxMode})
}

// writeCartError answers in Sooquna's AJAX error shape.
func writeCartError(w http.ResponseWriter, r *http.Request, err error) {
	var ce *CartError
	if errors.As(err, &ce) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(ce.Status)
		_ = json.NewEncoder(w).Encode(ce)
		return
	}
	httpx.WriteError(w, r, err)
}

func (s *Service) writeCart(w http.ResponseWriter, r *http.Request, c *Cart) {
	b := Breakdown{Currency: current(r.Context()).Currency}
	if c != nil {
		var err error
		if b, err = s.PriceCart(r.Context(), c); err != nil {
			writeCartError(w, r, err)
			return
		}
	}
	setCartCookie(w, c)
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, toCartJSON(c, b))
}

// readBody accepts JSON or a form (themes post product forms to add.js).
func readBody(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	out := map[string]any{}
	switch ct {
	case "application/json":
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			return nil, err
		}
		if len(body) > 0 {
			if err := json.Unmarshal(body, &out); err != nil {
				return nil, cartErr(400, "The request body isn't valid JSON.")
			}
		}
	default:
		if err := r.ParseMultipartForm(1 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) { //nolint:gosec // the body is capped by MaxBytesReader above
			return nil, cartErr(400, "The form couldn't be read.")
		}
		out = formToMap(r.Form)
	}
	return out, nil
}

var bracketKey = regexp.MustCompile(`^([a-z_]+)\[([^\]]*)\]$`)

// formToMap turns id=1&properties[Engraving]=Hi&updates[key]=2 into nested maps.
func formToMap(f url.Values) map[string]any {
	out := map[string]any{}
	for k, vs := range f {
		if len(vs) == 0 {
			continue
		}
		if m := bracketKey.FindStringSubmatch(k); m != nil {
			sub, _ := out[m[1]].(map[string]any)
			if sub == nil {
				sub = map[string]any{}
			}
			if m[2] == "" { // updates[]=1&updates[]=2
				arr := make([]any, len(vs))
				for i, v := range vs {
					arr[i] = v
				}
				out[m[1]] = arr
				continue
			}
			sub[m[2]] = vs[0]
			out[m[1]] = sub
			continue
		}
		out[k] = vs[0]
	}
	return out
}

func asInt(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n, err == nil
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	}
	return 0, false
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatInt(int64(x), 10)
	}
	return ""
}

func asProps(v any) map[string]string {
	m, _ := v.(map[string]any)
	if m == nil {
		return nil
	}
	out := map[string]string{}
	for k, x := range m {
		out[k] = asString(x)
	}
	return out
}

func parseItem(m map[string]any) (AddItem, error) {
	id, err := uuid.Parse(asString(m["id"]))
	if err != nil {
		return AddItem{}, cartErr(404, "Product variant not found.")
	}
	q, ok := asInt(m["quantity"])
	if !ok {
		q = 1
	}
	if q < 1 || q > MaxQuantity {
		return AddItem{}, cartErr(422, "Quantity must be between 1 and 9999.")
	}
	return AddItem{VariantID: id, Quantity: q, Properties: asProps(m["properties"])}, nil
}

// ---------- handlers ----------

func (s *Service) httpCartJS(w http.ResponseWriter, r *http.Request) {
	c, err := s.GetCart(r.Context(), s.cartRequest(r))
	if err != nil {
		writeCartError(w, r, err)
		return
	}
	s.writeCart(w, r, c)
}

// httpAdd: POST /cart/add.js {id, quantity, properties} or {items: [...]}.
// One item answers with the line, several with {"items": [...]} (Sooquna).
func (s *Service) httpAdd(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r)
	if err != nil {
		writeCartError(w, r, err)
		return
	}
	var items []AddItem
	if list, ok := body["items"].([]any); ok {
		for _, x := range list {
			m, _ := x.(map[string]any)
			it, err := parseItem(m)
			if err != nil {
				writeCartError(w, r, err)
				return
			}
			items = append(items, it)
		}
	} else {
		it, err := parseItem(body)
		if err != nil {
			writeCartError(w, r, err)
			return
		}
		items = []AddItem{it}
	}
	c, keys, err := s.AddToCart(r.Context(), s.cartRequest(r), items)
	if err != nil {
		writeCartError(w, r, err)
		return
	}
	setCartCookie(w, c)
	for _, it := range items {
		s.track(w, r, analytics.Event{Type: "product_added_to_cart", VariantID: it.VariantID.String(), Quantity: int(it.Quantity), Path: r.Header.Get("X-Page-Path")})
	}
	if !strings.HasSuffix(r.URL.Path, ".js") { // plain form post: to the cart page
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	b, err := s.PriceCart(r.Context(), c)
	if err != nil {
		writeCartError(w, r, err)
		return
	}
	cj := toCartJSON(c, b)
	var added []cartItemJSON
	for _, k := range keys {
		for _, it := range cj.Items {
			if it.Key == k {
				added = append(added, it)
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if len(items) == 1 && len(added) == 1 && body["items"] == nil {
		httpx.WriteJSON(w, http.StatusOK, added[0])
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": added})
}

func (s *Service) httpChange(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r)
	if err != nil {
		writeCartError(w, r, err)
		return
	}
	in := ChangeInput{ID: asString(body["id"]), Properties: asProps(body["properties"])}
	if l, ok := asInt(body["line"]); ok {
		in.Line = int(l)
	}
	if q, ok := asInt(body["quantity"]); ok {
		if q < 0 || q > MaxQuantity {
			writeCartError(w, r, cartErr(422, "Quantity must be between 0 and 9999."))
			return
		}
		in.Quantity = &q
	}
	c, err := s.ChangeCart(r.Context(), s.cartRequest(r), in)
	if err != nil {
		writeCartError(w, r, err)
		return
	}
	s.writeCart(w, r, c)
}

func (s *Service) parseUpdate(body map[string]any) (UpdateInput, error) {
	in := UpdateInput{Updates: map[string]int64{}}
	switch u := body["updates"].(type) {
	case map[string]any:
		for k, v := range u {
			q, ok := asInt(v)
			if !ok || q < 0 || q > MaxQuantity {
				return in, cartErr(422, "Quantity must be between 0 and 9999.")
			}
			in.Updates[k] = q
		}
	case []any:
		for _, v := range u {
			q, ok := asInt(v)
			if !ok || q < 0 || q > MaxQuantity {
				return in, cartErr(422, "Quantity must be between 0 and 9999.")
			}
			in.Ordered = append(in.Ordered, q)
		}
	}
	if n, ok := body["note"]; ok {
		note := asString(n)
		in.Note = &note
	}
	in.Attributes = asProps(body["attributes"])
	if d, ok := body["discount"]; ok {
		code := asString(d)
		in.Discount = &code
	}
	return in, nil
}

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r)
	if err != nil {
		writeCartError(w, r, err)
		return
	}
	in, err := s.parseUpdate(body)
	if err != nil {
		writeCartError(w, r, err)
		return
	}
	c, err := s.UpdateCart(r.Context(), s.cartRequest(r), in)
	if err != nil {
		writeCartError(w, r, err)
		return
	}
	s.writeCart(w, r, c)
}

func (s *Service) httpClear(w http.ResponseWriter, r *http.Request) {
	c, err := s.ClearCart(r.Context(), s.cartRequest(r))
	if err != nil {
		writeCartError(w, r, err)
		return
	}
	s.writeCart(w, r, c)
}

var _ = errs.Invalid

// ThemeCart is the visitor's cart as Sooquna cart JSON (amounts in minor
// units), for the theme's `cart` object.
func (s *Service) ThemeCart(r *http.Request) (map[string]any, error) {
	c, err := s.GetCart(r.Context(), s.cartRequest(r))
	if err != nil {
		return nil, err
	}
	b := Breakdown{Currency: current(r.Context()).Currency}
	if c != nil && len(c.Lines) > 0 {
		if b, err = s.PriceCart(r.Context(), c); err != nil {
			return nil, err
		}
	}
	raw, err := json.Marshal(toCartJSON(c, b))
	if err != nil {
		return nil, err
	}
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return intNumbers(out).(map[string]any), nil
}

// intNumbers turns JSON numbers into int64 (Liquid money filters) or float64.
func intNumbers(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			t[k] = intNumbers(x)
		}
		return t
	case []any:
		for i, x := range t {
			t[i] = intNumbers(x)
		}
		return t
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return n
		}
		f, _ := t.Float64()
		return f
	}
	return v
}

// httpAddLink is an add-to-cart link (GET /cart/add?id=…&quantity=…&return_to=…),
// as in back-in-stock alerts: the item goes in the cart and the shopper goes
// to return_to (a path on this store) or the cart. A link that can't add
// (sold out again) still lands on the cart, which says why.
func (s *Service) httpAddLink(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	dest := "/cart"
	if rt := q.Get("return_to"); strings.HasPrefix(rt, "/") && !strings.HasPrefix(rt, "//") && !strings.HasPrefix(rt, "/\\") && len(rt) <= 200 {
		dest = rt
	}
	it, err := parseItem(map[string]any{"id": q.Get("id"), "quantity": q.Get("quantity")})
	if err != nil {
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	c, _, err := s.AddToCart(r.Context(), s.cartRequest(r), []AddItem{it})
	if err != nil {
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	setCartCookie(w, c)
	s.track(w, r, analytics.Event{Type: "product_added_to_cart", VariantID: it.VariantID.String(), Quantity: int(it.Quantity), Path: "/cart/add"})
	http.Redirect(w, r, dest, http.StatusSeeOther) //nolint:gosec // a path on this store, checked above
}

// httpPermalink: /cart/{variant}:{qty},{variant}:{qty}?discount=CODE (cart
// permalinks, specs-v2/63). The link replaces the visitor's cart with these
// items and opens checkout (with the code applied); ?to=cart opens the cart
// instead. UTM tags on the link are recorded with the visit, so links shared
// by influencers, in WhatsApp chats and in social posts are attributed.
func (s *Service) httpPermalink(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	parts := strings.Split(chi.URLParam(r, "items"), ",")
	if len(parts) == 0 || len(parts) > 50 {
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	var items []AddItem
	for _, p := range parts {
		id, qty, _ := strings.Cut(strings.TrimSpace(p), ":")
		it, err := parseItem(map[string]any{"id": id, "quantity": qty})
		if err != nil {
			http.Redirect(w, r, "/cart", http.StatusSeeOther)
			return
		}
		items = append(items, it)
	}
	req := s.cartRequest(r)
	if req.Token != "" {
		if _, err := s.ClearCart(ctx, req); err != nil {
			req = CartRequest{}
		}
	}
	c, _, err := s.AddToCart(ctx, req, items)
	if err != nil || c == nil {
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	setCartCookie(w, c)
	s.track(w, r, analytics.Event{Type: "product_added_to_cart", VariantID: items[0].VariantID.String(), Quantity: int(items[0].Quantity),
		Path: r.URL.RequestURI()})
	code := strings.TrimSpace(r.URL.Query().Get("discount"))
	if r.URL.Query().Get("to") == "cart" {
		if code != "" && len(code) <= 255 {
			_, _ = s.UpdateCart(ctx, CartRequest{Token: c.Token}, UpdateInput{Discount: &code})
		}
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	token, err := s.Start(ctx, StartInput{Cart: CartRequest{Token: c.Token}, IP: httpx.ClientIP(r, s.cfg.ClientIPSource).String(), UserAgent: r.UserAgent(),
		AnalyticsSession: analytics.SessionOf(r)})
	if err != nil {
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	s.track(w, r, analytics.Event{Type: "checkout_started", Path: "/checkout", PageType: "checkout"})
	dest := "/checkouts/" + url.PathEscape(token)
	if code != "" && len(code) <= 255 {
		dest += "?discount=" + url.QueryEscape(code)
	}
	http.Redirect(w, r, dest, http.StatusSeeOther) //nolint:gosec // a path on this store
}
