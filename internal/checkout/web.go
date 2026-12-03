package checkout

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/tenancy"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

//go:embed locales/*.json
var localesFS embed.FS

var msgs = i18n.MustLoad(localesFS, "locales")

// staticVersion hashes the checkout's CSS and JS (cache busting).
func staticVersion() string {
	h := sha256.New()
	_ = fs.WalkDir(staticFS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := staticFS.ReadFile(p)
		h.Write([]byte(p))
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// StorefrontRoutes mounts the cart API, the cart page and checkout on the
// store domain (the store is resolved from the Host header).
func (s *Service) StorefrontRoutes(r chi.Router) {
	static, _ := fs.Sub(staticFS, "static")
	r.Handle("/checkout-assets/*", http.StripPrefix("/checkout-assets/", workerHeaders(immutable(http.FileServerFS(static)))))

	r.Get("/cart.js", s.httpCartJS)
	r.Get("/cart.json", s.httpCartJS)
	r.Post("/cart/add.js", s.httpAdd)
	r.Post("/cart/add", s.httpAdd)
	r.Post("/cart/change.js", s.httpChange)
	r.Post("/cart/update.js", s.httpUpdate)
	r.Post("/cart/clear.js", s.httpClear)

	r.Group(func(r chi.Router) {
		r.Use(pageHeaders)
		if !s.themedCart { // the storefront theme renders /cart (module 18)
			r.Get("/cart", s.httpCartPage)
		}
		r.Post("/cart", s.httpCartForm)
		r.Get("/cart/add", s.httpAddLink)
		r.Get("/checkout", s.httpStart)
		r.Get("/cart/c/{cart_token}", s.httpCartHandoff)
		r.Get("/cart/{items}", s.httpPermalink) // cart permalinks (specs-v2/63)
		r.Get("/checkouts/{token}", s.httpCheckoutPage)
		r.Get("/checkouts/{token}/thank-you", s.httpThankYou)
		r.Get("/checkouts/{token}/offer", s.httpOffer)
		r.Post("/checkouts/{token}/offer", s.httpOfferRespond)
		r.Get("/checkouts/{token}/brand.css", s.httpBrandCSS)
		r.Get("/invoices/{token}", s.httpInvoice)
		r.Post("/invoices/{token}/pay", s.httpInvoicePay)
	})
	r.Route("/checkouts/{token}/api", func(r chi.Router) {
		r.Use(checkoutCSRF)
		r.Get("/", s.httpAPIView)
		r.Patch("/", s.httpAPIUpdate)
		r.Post("/complete", s.httpAPIComplete)
		r.Get("/address", s.httpAPIAddress)
	})
}

// WorkerCSP is the policy of the Web Worker checkout UI extensions run in
// (specs-v2/43 §5): scripts from the store's domain only (the worker and
// the app's extension, served from /cdn/apps/), and nothing else: no
// fetch, XHR, WebSocket, EventSource, beacons or imports from elsewhere.
// The worker has no DOM; it reaches the page only through apps.js.
const WorkerCSP = "default-src 'none'; script-src 'self'"

func workerHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "extension-worker.js" {
			w.Header().Set("Content-Security-Policy", WorkerCSP)
		}
		next.ServeHTTP(w, r)
	})
}

func immutable(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		next.ServeHTTP(w, r)
	})
}

// pageHeaders: checkout is our page, not the theme's (specs 11 §2): strict
// CSP, no framing, never cached.
func pageHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' https: data:; connect-src 'self'; " +
		"font-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// checkoutCSRF: the API needs a header a cross-site form can't send, and a
// same-origin Origin when one is present. The token in the URL is the secret.
func checkoutCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			if r.Header.Get("X-Sooquna-Checkout") == "" {
				httpx.WriteError(w, r, errs.Forbidden("csrf", "Reload the page and try again."))
				return
			}
			if o := r.Header.Get("Origin"); o != "" && !sameHost(o, r.Host) {
				httpx.WriteError(w, r, errs.Forbidden("csrf", "Reload the page and try again."))
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func sameHost(origin, host string) bool {
	o := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	return strings.EqualFold(o, host)
}

// ---------- page data ----------

type countryOption struct{ Code, Name string }

type page struct {
	Lang, Dir    string
	Store        tenancy.StoreContext
	Token        string
	AssetVersion string
	View         View
	Countries    []countryOption
	Shipping     addressForm
	Billing      addressForm
	Cart         *cartPage
	OrderName    string
	Invoices     []InvoiceLink
	// PaymentNotice: back from a gateway whose payment failed or is still pending.
	PaymentNotice string
	// Post-purchase offers (specs-v2/61): the offer on its page; on the
	// thank-you page, what was added and how the offer ended.
	Offer       *OfferPage
	Added       *OfferAdded
	OfferNotice string
	// Apps: the page's checkout UI extensions and pixels (specs-v2/43).
	Apps *AppsPage
}

type addressForm struct {
	Prefix   string
	Address  address.Address
	Schema   address.Schema
	Settings Settings
}

// formCtx renders one address form inside the page.
type formCtx struct {
	page
	Form addressForm
}

func (p page) ShippingForm() formCtx { return formCtx{p, p.Shipping} }
func (p page) BillingForm() formCtx  { return formCtx{p, p.Billing} }

type cartPage struct {
	JSON     cartJSON
	Problems []Problem
}

func (p page) T(key string, args ...any) string {
	pairs := make([]string, 0, len(args))
	for _, a := range args {
		pairs = append(pairs, fmt.Sprint(a))
	}
	return msgs.T(p.Lang, key, pairs...)
}

// ManualPayment is the chosen manual method (bank transfer, a custom
// method, cash on delivery) when it has instructions for the buyer.
func (p page) ManualPayment() *PaymentMethod {
	for i, m := range p.View.PaymentMethods {
		if m.Handle == p.View.PaymentMethod && (m.Kind == "manual" || m.Kind == "cod") && m.Description != "" {
			return &p.View.PaymentMethods[i]
		}
	}
	return nil
}

// Money formats minor units in the checkout currency ("QAR 12.50").
func (p page) Money(amount int64) string {
	cur := p.View.Currency
	if cur == "" {
		cur = p.Store.Currency
	}
	m, err := money.New(amount, cur)
	if err != nil {
		return ""
	}
	sign := ""
	if amount < 0 {
		sign = "-"
		m, _ = money.New(-amount, cur)
	}
	return sign + cur + " " + m.Decimal()
}

// Amount formats minor units without the currency code (the total shows
// the code separately, small, as Sooquna does).
func (p page) Amount(amount int64) string {
	cur := p.View.Currency
	if cur == "" {
		cur = p.Store.Currency
	}
	m, err := money.New(amount, cur)
	if err != nil {
		return ""
	}
	return m.Decimal()
}

// CountryName names a country in the page's language.
func (p page) CountryName(code string) string {
	if reg, err := language.ParseRegion(code); err == nil {
		if n := display.Regions(language.Make(p.Lang)).Name(reg); n != "" {
			return n
		}
	}
	return code
}

var funcs = template.FuncMap{
	"field": func(a address.Address, key string) string {
		switch key {
		case "address1":
			return a.Address1
		case "address2":
			return a.Address2
		case "city":
			return a.City
		case "province_code":
			return a.ProvinceCode
		case "zip":
			return a.Zip
		}
		if k, ok := strings.CutPrefix(key, "extra."); ok {
			return a.Extra[k]
		}
		return ""
	},
	"label": func(m map[string]string, lang string) string { return i18n.Text(m).Get(lang) },
	"has":   slices.Contains[[]string, string],
	// digits: a field that only takes numbers (a number keypad on phones).
	"digits":  func(pattern string) bool { return strings.HasPrefix(pattern, "[0-9]") },
	"add":     func(a, b int) int { return a + b },
	"neg":     func(n int64) int64 { return -n },
	"nonzero": func(n int64) bool { return n != 0 },
	"sub":     func(a, b int64) int64 { return a - b },
	"deref": func(f *float64) float64 {
		if f == nil {
			return 0
		}
		return *f
	},
}

var tmpl = template.Must(template.New("checkout").Funcs(funcs).ParseFS(templatesFS, "templates/*.html"))

func (s *Service) basePage(r *http.Request, locale string) page {
	sc := current(r.Context())
	lang := i18n.Negotiate(r.URL.Query().Get("locale"), r.Header.Get("Accept-Language"))
	if i18n.Known(locale) {
		if q := r.URL.Query().Get("locale"); q == "" {
			lang = locale
		}
	}
	return page{Lang: lang, Dir: i18n.Dir(lang), Store: sc, AssetVersion: s.cfg.AssetVersion}
}

func (s *Service) countries(r *http.Request, tx db.TenantTx, lang string) ([]countryOption, error) {
	codes, all, err := s.shipping.ShipsTo(r.Context(), tx)
	if err != nil {
		return nil, err
	}
	if all || len(codes) == 0 {
		codes = allCountries
	}
	names := display.Regions(language.Make(lang))
	out := make([]countryOption, 0, len(codes))
	for _, c := range codes {
		n := c
		if reg, err := language.ParseRegion(c); err == nil {
			if name := names.Name(reg); name != "" {
				n = name
			}
		}
		out = append(out, countryOption{Code: c, Name: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Service) fillPage(r *http.Request, tx db.TenantTx, p *page) error {
	var err error
	if p.Countries, err = s.countries(r, tx, p.Lang); err != nil {
		return err
	}
	v := p.View
	ship := address.Address{CountryCode: p.Store.Country}
	if v.ShippingAddress != nil {
		ship = *v.ShippingAddress
	}
	if ship.CountryCode == "" {
		ship.CountryCode = p.Store.Country
	}
	bill := ship
	if v.BillingAddress != nil {
		bill = *v.BillingAddress
	}
	p.Shipping = addressForm{Prefix: "shipping_address", Address: ship, Schema: v.Settings.AddressSchema(ship.CountryCode), Settings: v.Settings}
	p.Billing = addressForm{Prefix: "billing_address", Address: bill, Schema: v.Settings.AddressSchema(bill.CountryCode), Settings: v.Settings}
	return nil
}

func render(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, "page error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func fragment(name string, data any) string {
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		return ""
	}
	return buf.String()
}

// ---------- cart page (until the theme's cart template, 17) ----------

func (s *Service) httpCartPage(w http.ResponseWriter, r *http.Request) {
	req := s.cartRequest(r)
	c, err := s.GetCart(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	b := Breakdown{Currency: current(r.Context()).Currency}
	if c != nil {
		if b, err = s.PriceCart(r.Context(), c); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	p := s.basePage(r, req.Locale)
	p.View.Currency = b.Currency
	p.View.Pricing = b
	p.Cart = &cartPage{JSON: toCartJSON(c, b), Problems: b.Problems}
	render(w, "cart.html", p)
}

// httpCartForm: the cart page's form (quantities; "checkout" starts checkout).
func (s *Service) httpCartForm(w http.ResponseWriter, r *http.Request) {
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
	setCartCookie(w, c)
	if _, ok := body["checkout"]; ok {
		s.httpStart(w, r)
		return
	}
	http.Redirect(w, r, "/cart", http.StatusSeeOther)
}

// httpStart: GET /checkout -> a checkout for the cart.
func (s *Service) httpStart(w http.ResponseWriter, r *http.Request) {
	req := s.cartRequest(r)
	token, err := s.Start(r.Context(), StartInput{Cart: req, IP: httpx.ClientIP(r, s.cfg.ClientIPSource).String(), UserAgent: r.UserAgent(),
		AnalyticsSession: analytics.SessionOf(r)})
	if errors.Is(err, ErrEmptyCart) {
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	s.track(w, r, analytics.Event{Type: "checkout_started", Path: "/checkout", PageType: "checkout"})
	http.Redirect(w, r, "/checkouts/"+token, http.StatusSeeOther)
}

// httpCartHandoff continues a cart made elsewhere (Storefront API,
// headless storefronts) on the store: it becomes the visitor's cart and
// checkout starts.
func (s *Service) httpCartHandoff(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "cart_token")
	c, err := s.GetCart(r.Context(), CartRequest{Token: token})
	if err != nil || c == nil || c.Token != token {
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	setCartCookie(w, c)
	http.Redirect(w, r, "/checkout", http.StatusSeeOther)
}

// ---------- checkout page ----------

// ReturnTo brings a buyer who signs in back to this checkout.
func (p page) ReturnTo() string { return url.QueryEscape("/checkouts/" + p.Token) }

func (s *Service) checkoutPage(r *http.Request, token string) (page, error) {
	var p page
	ctx := r.Context()
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := loadCheckout(ctx, tx, token, false)
		if err != nil {
			return err
		}
		p = s.basePage(r, c.Locale)
		p.Token = token
		if p.View, err = s.compute(ctx, tx, c); err != nil {
			return err
		}
		localizeView(ctx, tx, &p.View)
		if err := s.fillPage(r, tx, &p); err != nil {
			return err
		}
		targets := checkoutTargets
		if p.View.Status == "completed" {
			targets = []string{TargetThankYou}
		}
		if p.Apps, err = s.appsPage(ctx, tx, targets); err != nil {
			s.log.WarnContext(ctx, "checkout: apps", "error", err) // checkout goes on without them
			p.Apps = nil
		}
		if p.Apps != nil {
			p.Apps.Checkout, p.Apps.Editable = token, p.View.Status == "open"
			p.Apps.Data = extensionData(&p)
		}
		return nil
	})
	return p, err
}

func (s *Service) httpCheckoutPage(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	// From a reminder (?recover=) and with a code (?discount=, as Sooquna).
	if q := r.URL.Query(); q.Get("recover") != "" || q.Get("discount") != "" {
		ctx := r.Context()
		if q.Get("recover") != "" {
			_ = s.inStore(ctx, func(tx db.TenantTx) error {
				_, err := tx.Exec(ctx, `UPDATE checkouts SET recovery_clicked_at = coalesce(recovery_clicked_at, now()), last_activity_at = now()
					WHERE token = $1 AND status = 'open'`, token)
				return err
			})
		}
		if code := strings.TrimSpace(q.Get("discount")); code != "" && len(code) <= 255 {
			_, _ = s.Update(ctx, token, UpdateCheckout{AddCode: &code}) // a code that doesn't apply is just not added
		}
	}
	p, err := s.checkoutPage(r, token)
	if errors.Is(err, ErrNotFound) {
		w.WriteHeader(http.StatusNotFound)
		render(w, "gone.html", s.basePage(r, ""))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if p.View.Status == "completed" {
		http.Redirect(w, r, "/checkouts/"+p.Token+"/thank-you", http.StatusSeeOther) //nolint:gosec // p.Token was loaded from the database
		return
	}
	if n := r.URL.Query().Get("payment"); n == "failed" || n == "pending" {
		p.PaymentNotice = n
	}
	if p.Apps != nil && p.Apps.Pixels != nil {
		p.Apps.Events = []PixelEvent{checkoutEvent("checkout_started", p.View, nil)}
	}
	render(w, "checkout.html", p)
}

func (s *Service) httpThankYou(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	p, err := s.checkoutPage(r, token)
	if errors.Is(err, ErrNotFound) {
		w.WriteHeader(http.StatusNotFound)
		render(w, "gone.html", s.basePage(r, ""))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if p.View.Status != "completed" {
		http.Redirect(w, r, "/checkouts/"+p.Token, http.StatusSeeOther) //nolint:gosec // p.Token was loaded from the database
		return
	}
	// The pricing the buyer paid (the order's own page arrives with 13).
	ctx := r.Context()
	if s.offers != nil && p.View.OrderID != nil {
		var open bool
		_ = s.inStore(ctx, func(tx db.TenantTx) error {
			o, err := s.offers.Offer(ctx, tx, *p.View.OrderID)
			open = err == nil && o != nil
			if p.Added, err = s.offers.Added(ctx, tx, *p.View.OrderID); err != nil {
				p.Added = nil
			}
			return nil
		})
		if open {
			http.Redirect(w, r, "/checkouts/"+p.Token+"/offer", http.StatusSeeOther) //nolint:gosec // p.Token was loaded from the database
			return
		}
		switch n := r.URL.Query().Get("offer"); n {
		case "payment_failed", "unavailable", "expired":
			p.OfferNotice = n
		}
	}
	_ = s.inStore(ctx, func(tx db.TenantTx) error {
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT pricing FROM checkouts WHERE token = $1`, token).Scan(&raw); err == nil && len(raw) > 0 {
			_ = json.Unmarshal(raw, &p.View.Pricing)
		}
		if n, ok := s.orders.(OrderNamer); ok && p.View.OrderID != nil {
			p.OrderName = n.OrderName(ctx, tx, *p.View.OrderID)
		}
		if s.invoices != nil && p.View.OrderID != nil {
			p.Invoices = s.invoices(ctx, tx, *p.View.OrderID)
		}
		return nil
	})
	// The purchase, once per checkout (a reload of this page isn't another).
	if p.View.OrderID != nil {
		if c, err := r.Cookie("_sooquna_done"); err != nil || c.Value != token {
			http.SetCookie(w, &http.Cookie{Name: "_sooquna_done", Value: token, Path: "/", MaxAge: 86400, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			s.track(w, r, analytics.Event{Type: "checkout_completed", PageType: "thank_you", Value: p.View.Pricing.Total, Currency: p.View.Currency,
				Data: map[string]any{"order_id": p.View.OrderID.String()}})
			if p.Apps != nil && p.Apps.Pixels != nil {
				p.Apps.Events = []PixelEvent{checkoutEvent("checkout_completed", p.View, p.View.OrderID)}
			}
		}
	}
	if p.Apps != nil {
		p.Apps.Data = extensionData(&p) // with what was paid and the order's name
	}
	render(w, "thanks.html", p)
}

// httpBrandCSS serves the store's checkout branding (no inline styles under CSP).
func (s *Service) httpBrandCSS(w http.ResponseWriter, r *http.Request) {
	var st Settings
	ctx := r.Context()
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		st, err = s.settingsIn(ctx, tx)
		return err
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=60")
	_, _ = fmt.Fprintf(w, ":root{--accent:%s;--radius:%dpx}\n", st.AccentColor, st.ButtonRadius)
}

// ---------- JSON API ----------

// apiResponse carries the view and the re-rendered page parts.
type apiResponse struct {
	Status    string            `json:"status"`
	Signature string            `json:"signature"`
	Blockers  []string          `json:"blockers"`
	Total     int64             `json:"total"`
	HTML      map[string]string `json:"html"`
	// Apps: the checkout snapshot for the page's extensions (when it has any).
	Apps map[string]any `json:"apps,omitempty"`
}

func (s *Service) respondView(w http.ResponseWriter, r *http.Request, token string) {
	p, err := s.checkoutPage(r, token)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, s.apiOf(p))
}

func (s *Service) apiOf(p page) apiResponse {
	var apps map[string]any
	if p.Apps != nil && len(p.Apps.Extensions) > 0 {
		apps = p.Apps.Data
	}
	return apiResponse{Status: p.View.Status, Signature: p.View.Signature, Blockers: p.View.Blockers, Total: p.View.Pricing.Total, Apps: apps,
		HTML: map[string]string{
			"summary":  fragment("summary", p),
			"total":    fragment("summary_total", p),
			"options":  fragment("options", p),
			"payment":  fragment("payment", p),
			"tip":      fragment("tip", p),
			"pay":      fragment("pay", p),
			"problems": fragment("problems", p),
		}}
}

func (s *Service) httpAPIView(w http.ResponseWriter, r *http.Request) {
	s.respondView(w, r, chi.URLParam(r, "token"))
}

func (s *Service) httpAPIUpdate(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	var in UpdateCheckout
	if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if _, err := s.Update(r.Context(), token, in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	switch {
	case in.PaymentMethod != nil:
		s.track(w, r, analytics.Event{Type: "payment_info_submitted", PageType: "checkout"})
	case in.ShippingHandle != nil:
		s.track(w, r, analytics.Event{Type: "checkout_shipping_info_submitted", PageType: "checkout"})
	case in.Email != nil || in.Phone != nil:
		s.track(w, r, analytics.Event{Type: "checkout_contact_info_submitted", PageType: "checkout"})
	}
	s.respondView(w, r, token)
}

func (s *Service) httpAPIComplete(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	var in CompleteInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.completeAllowed(r.Context(), token, httpx.ClientIP(r, s.cfg.ClientIPSource)); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := s.Complete(r.Context(), token, in)
	var pc *ErrPriceChanged
	if errors.As(err, &pc) {
		p, perr := s.checkoutPage(r, token)
		if perr != nil {
			httpx.WriteError(w, r, perr)
			return
		}
		body := s.apiOf(p)
		httpx.WriteJSON(w, http.StatusConflict, map[string]any{"code": "price_changed", "detail": pc.Error(), "view": body})
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

// Card testing (specs 34 T4): every completion can open a payment with the
// provider, so a checkout gets completeLimit tries an hour and an address
// completeIPLimit. The limiter fails open: a Valkey outage mustn't stop sales.
const (
	completeLimit   = 30
	completeIPLimit = 60
)

func (s *Service) completeAllowed(ctx context.Context, token string, ip netip.Addr) error {
	if s.rc == nil {
		return nil
	}
	type bucket struct {
		key string
		n   int
	}
	buckets := []bucket{{cache.GlobalKey("rl", "checkout_complete", token), completeLimit}}
	if ip.IsValid() {
		buckets = append(buckets, bucket{cache.GlobalKey("rl", "checkout_complete_ip", ip.String()), completeIPLimit})
	}
	l := ratelimit.New(s.rc)
	for _, b := range buckets {
		res, err := l.Allow(ctx, b.key, ratelimit.Limit{Rate: float64(b.n) / 3600, Burst: b.n})
		if err == nil && !res.Allowed {
			return errs.RateLimited("too_many_attempts", "Too many payment attempts. Wait a few minutes and try again.", res.RetryAfter)
		}
	}
	return nil
}

// httpAPIAddress renders the address fields for another country.
func (s *Service) httpAPIAddress(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	if prefix != "shipping_address" && prefix != "billing_address" {
		httpx.WriteError(w, r, errs.NotFound("not_found", "Not found."))
		return
	}
	country := strings.ToUpper(r.URL.Query().Get("country"))
	p, err := s.checkoutPage(r, chi.URLParam(r, "token"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	f := addressForm{Prefix: prefix, Address: address.Address{CountryCode: country}, Schema: p.View.Settings.AddressSchema(country), Settings: p.View.Settings}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"html": fragment("address_fields", formCtx{p, f})})
}

var _ = shipping.KindPickup

// ---------- post-purchase offer (specs-v2/61) ----------

// httpOffer shows the order's open offer; without one (none, answered,
// expired) the buyer goes on to the thank-you page.
func (s *Service) httpOffer(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	thanks := "/checkouts/" + token + "/thank-you"
	if s.offers == nil {
		http.Redirect(w, r, thanks, http.StatusSeeOther) //nolint:gosec // our own path
		return
	}
	p, err := s.checkoutPage(r, token)
	if errors.Is(err, ErrNotFound) {
		w.WriteHeader(http.StatusNotFound)
		render(w, "gone.html", s.basePage(r, ""))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if p.View.Status != "completed" || p.View.OrderID == nil {
		http.Redirect(w, r, "/checkouts/"+p.Token, http.StatusSeeOther) //nolint:gosec // p.Token was loaded from the database
		return
	}
	ctx := r.Context()
	_ = s.inStore(ctx, func(tx db.TenantTx) error {
		o, err := s.offers.Offer(ctx, tx, *p.View.OrderID)
		if err == nil {
			p.Offer = o
		}
		if n, ok := s.orders.(OrderNamer); ok {
			p.OrderName = n.OrderName(ctx, tx, *p.View.OrderID)
		}
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT pricing FROM checkouts WHERE token = $1`, token).Scan(&raw); err == nil && len(raw) > 0 {
			_ = json.Unmarshal(raw, &p.View.Pricing)
		}
		return nil
	})
	if p.Offer == nil {
		http.Redirect(w, r, "/checkouts/"+p.Token+"/thank-you", http.StatusSeeOther) //nolint:gosec // p.Token was loaded from the database
		return
	}
	render(w, "offer.html", p)
}

// httpOfferRespond takes the buyer's answer (a plain form: works without
// script). Answering twice (a reload, a double click) changes nothing.
func (s *Service) httpOfferRespond(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || !strings.EqualFold(u.Hostname(), hostname(r.Host)) {
			httpx.WriteError(w, r, errs.Forbidden("csrf", "Reload the page and try again."))
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		httpx.WriteError(w, r, errs.Invalid("invalid_form", "Reload the page and try again."))
		return
	}
	thanks := "/checkouts/" + token + "/thank-you"
	if s.offers == nil {
		http.Redirect(w, r, thanks, http.StatusSeeOther) //nolint:gosec // our own path
		return
	}
	var orderID *uuid.UUID
	ctx := r.Context()
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := loadCheckout(ctx, tx, token, false)
		if err != nil {
			return err
		}
		orderID = c.CompletedOrderID
		return nil
	})
	if errors.Is(err, ErrNotFound) || (err == nil && orderID == nil) {
		w.WriteHeader(http.StatusNotFound)
		render(w, "gone.html", s.basePage(r, ""))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in := OfferResponse{Accept: r.PostFormValue("answer") == "accept"}
	if in.ViewID, err = uuid.Parse(r.PostFormValue("view")); err != nil {
		http.Redirect(w, r, thanks, http.StatusSeeOther) //nolint:gosec // our own path
		return
	}
	if v, err := uuid.Parse(r.PostFormValue("variant")); err == nil {
		in.VariantID = &v
	}
	out, err := s.offers.Respond(ctx, *orderID, in)
	if err != nil {
		s.log.WarnContext(ctx, "post-purchase offer answer", "order_id", *orderID, "error", err)
		out = OfferOutcome{Result: "unavailable"}
	}
	if out.Redirect != "" { // confirm with the saved card on the provider's page
		http.Redirect(w, r, out.Redirect, http.StatusSeeOther) //nolint:gosec // the payment page the provider gave us
		return
	}
	if out.Next || out.Result == "paying" {
		http.Redirect(w, r, "/checkouts/"+token+"/offer", http.StatusSeeOther) //nolint:gosec // our own path
		return
	}
	switch out.Result {
	case "payment_failed", "unavailable", "expired":
		thanks += "?offer=" + out.Result
	}
	http.Redirect(w, r, thanks, http.StatusSeeOther) //nolint:gosec // our own path
}

func hostname(h string) string {
	if i := strings.LastIndex(h, ":"); i > 0 && !strings.Contains(h[i:], "]") {
		return h[:i]
	}
	return h
}
