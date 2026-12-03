// Package account is the buyer's side after checkout, hosted by the
// platform on the store's domain (Sooquna's "new customer accounts"): sign
// in by code or password, order history, the order status page with
// tracking and invoices, buy again, addresses and profile. It works the same
// with every theme; themes link to it through routes.account_url.
//
// Store features (specs 39) add to it: wishlist, return requests, cash on
// delivery confirmation, order lookup.
package account

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/tenancy"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

//go:embed locales/*.json
var localesFS embed.FS

var msgs = i18n.MustLoad(localesFS, "locales")

// InvoiceLinks lists an order's invoices for the buyer (module 15).
type InvoiceLinks func(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) []checkout.InvoiceLink

// OrderPanel adds a card to the order status page (a store feature: COD
// confirmation, returns, gift cards). It returns nil when it has nothing
// to show for this order.
type OrderPanel func(ctx context.Context, tx db.TenantTx, set features.Set, o orders.Order, v *Viewer) *Panel

// Panel is one feature's card on the order page. Body is trusted HTML the
// feature rendered from its own escaped template.
type Panel struct {
	Key   string
	Title string
	Body  template.HTML
	Tone  string // "" | "warning" | "success"
	Order int    // lower first
}

// Viewer is who's looking at an order: its signed-in owner, or anyone with
// the order's private link.
type Viewer struct {
	CustomerID *uuid.UUID // set only for the order's owner
	Lang       string
	Token      string // the order token (status links)
	// Request is the page's request (a feature reads its own cookies, e.g.
	// a guest's verification for order changes).
	Request *http.Request
}

type Config struct {
	ClientIPSource httpx.ClientIPSource
}

type Service struct {
	cfg       Config
	tdb       *db.TenantDB
	customers *customers.Service
	orders    *orders.Service
	checkout  *checkout.Service
	features  *features.Service
	invoices  InvoiceLinks
	panels    []OrderPanel
	nav       []NavItem
	limiter   *ratelimit.Limiter
	version   string
	log       *slog.Logger
}

func NewService(cfg Config, tdb *db.TenantDB, cust *customers.Service, ord *orders.Service, co *checkout.Service, feat *features.Service,
	limiter *ratelimit.Limiter, log *slog.Logger) *Service {
	return &Service{cfg: cfg, tdb: tdb, customers: cust, orders: ord, checkout: co, features: feat, limiter: limiter, version: staticVersion(), log: log}
}

// SetInvoiceLinks connects module 15's invoices.
func (s *Service) SetInvoiceLinks(fn InvoiceLinks) { s.invoices = fn }

// AddOrderPanel lets a store feature add a card to the order page.
func (s *Service) AddOrderPanel(p OrderPanel) { s.panels = append(s.panels, p) }

// NavItem is an extra account page a feature adds (wishlist).
type NavItem struct {
	Feature string // shown while this store feature is on
	Label   string // message key
	Href    string
	// Show decides instead of Feature (a module's own setting, e.g. the
	// rewards program being on).
	Show func(ctx context.Context) bool
}

// AddNav adds a link to the account navigation.
func (s *Service) AddNav(n NavItem) { s.nav = append(s.nav, n) }

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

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

// Routes mounts the account pages and the order status page on the store's
// domain. Mount before the theme (it owns everything else).
func (s *Service) Routes(r chi.Router) {
	static, _ := fs.Sub(staticFS, "static")
	r.Handle("/account-assets/*", http.StripPrefix("/account-assets/", immutable(http.FileServerFS(static))))
	r.Group(func(r chi.Router) {
		r.Use(pageHeaders)
		r.Get("/account/brand.css", s.httpBrandCSS)
		r.Get("/account/login", s.httpLogin)
		r.Get("/account/register", s.httpLogin)
		r.Get("/account/recover", s.httpLogin)
		r.Get("/account/activate", s.httpTokenPage("activate"))
		r.Get("/account/reset", s.httpTokenPage("reset"))
		r.Get("/account/logout", s.httpLogout)
		r.Get("/account", s.signedIn(s.httpOrders))
		r.Get("/account/orders", s.signedIn(s.httpOrders))
		r.Get("/account/orders/{id}", s.signedIn(s.httpAccountOrder))
		r.Get("/account/profile", s.signedIn(s.httpProfile))
		r.Get("/account/addresses", s.signedIn(s.httpAddresses))
		r.Get("/account/address-form", s.httpAddressSchema)
		r.Get("/orders/{token}", s.httpOrderStatus)
		r.Get("/orders/lookup", s.httpLookup)
		r.Post("/orders/lookup", s.httpLookupPost)
	})
}

func immutable(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		next.ServeHTTP(w, r)
	})
}

// pageHeaders: account pages are ours, not the theme's (as checkout):
// strict CSP, no framing, never cached.
func pageHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' https: data:; connect-src 'self'; " +
		"font-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Robots-Tag", "noindex")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// ---------- sessions ----------

type sessionKey struct{}

func (s *Service) session(r *http.Request) (customers.Session, bool) {
	c, err := r.Cookie(customers.SessionCookie)
	if err != nil || c.Value == "" {
		return customers.Session{}, false
	}
	sess, err := s.customers.SessionFor(r.Context(), c.Value)
	return sess, err == nil
}

// signedIn sends guests to sign in, then back.
func (s *Service) signedIn(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := s.session(r)
		if !ok {
			back := r.URL.Path
			if r.URL.RawQuery != "" {
				back += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, s.localized(r, "/account/login")+"?return_to="+url.QueryEscape(s.localized(r, back)), http.StatusSeeOther)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, sess)))
	}
}

func sessionOf(r *http.Request) customers.Session {
	sess, _ := r.Context().Value(sessionKey{}).(customers.Session)
	return sess
}

// ---------- pages ----------

type page struct {
	Lang, Dir    string
	Root         string // "" or "/ar": the storefront language prefix
	Store        tenancy.StoreContext
	AssetVersion string
	LogoURL      string
	Title        string
	Active       string // nav item
	SignedIn     bool
	Customer     *customers.Profile
	Nav          []NavItem
	Features     map[string]bool
	ReturnTo     string
	Notice       string
	Data         any
	// Apps: checkout UI extensions at the order status target and the
	// store's pixels (specs-v2/43), on order pages.
	Apps *checkout.AppsPage
}

func (p page) T(key string, args ...any) string {
	pairs := make([]string, 0, len(args))
	for _, a := range args {
		pairs = append(pairs, fmt.Sprint(a))
	}
	return msgs.T(p.Lang, key, pairs...)
}

// Href is a storefront path in the page's language.
func (p page) Href(path string) string { return p.Root + path }

// Feature reports a store feature (templates show links only while on).
func (p page) Feature(key string) bool { return p.Features[key] }

var funcs = template.FuncMap{
	"date": func(v any, lang string) string {
		var t time.Time
		switch x := v.(type) {
		case time.Time:
			t = x
		case *time.Time:
			if x == nil {
				return ""
			}
			t = *x
		default:
			return ""
		}
		return t.Format(msgs.T(lang, "format.date")) // a Go layout per language (locales/<code>.json)
	},
	"datetime": func(t time.Time, lang string) string { return t.Format(msgs.T(lang, "format.datetime")) },
	"join":     strings.Join,
}

var tmpl = template.Must(template.New("account").Funcs(funcs).ParseFS(templatesFS, "templates/*.html"))

func render(w http.ResponseWriter, name string, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, name, p); err != nil {
		slog.Default().Error("account page", "template", name, "error", err)
	}
}

func (s *Service) basePage(r *http.Request, title string) page {
	sc := current(r.Context())
	lang := i18n.PathLocale(r.Context())
	if lang == "" {
		lang = i18n.Negotiate(strings.ToLower(sc.PrimaryLocale), "")
		if q := r.URL.Query().Get("locale"); q != "" {
			lang = i18n.Negotiate(q, r.Header.Get("Accept-Language"))
		}
	}
	root := ""
	if l := i18n.PathLocale(r.Context()); l != "" {
		root = "/" + l
	}
	p := page{Lang: lang, Dir: i18n.Dir(lang), Root: root, Store: sc, AssetVersion: s.version, Features: map[string]bool{}}
	p.Title = p.T(title)
	ctx := r.Context()
	_ = s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		if st, err := s.checkout.Branding(ctx, tx); err == nil {
			p.LogoURL = st.LogoURL
		}
		if s.features != nil {
			if set, err := s.features.Enabled(ctx, tx); err == nil {
				p.Features = set.Keys()
			}
		}
		return nil
	})
	for _, n := range s.nav {
		if (n.Feature != "" && p.Features[n.Feature]) || (n.Show != nil && n.Show(ctx)) {
			p.Nav = append(p.Nav, n)
		}
	}
	if sess, ok := s.session(r); ok {
		p.SignedIn = true
		if me, err := s.customers.Me(ctx, sess); err == nil {
			p.Customer = &me
		}
	}
	return p
}

// localized prefixes a path with the request's storefront language.
func (s *Service) localized(r *http.Request, path string) string {
	if l := i18n.PathLocale(r.Context()); l != "" {
		return "/" + l + path
	}
	return path
}

// safeReturn keeps return_to on this store (a path, never another host).
func safeReturn(v string) string {
	if v == "" || !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") || strings.Contains(v, "\\") {
		return ""
	}
	return v
}

func (s *Service) httpBrandCSS(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var st checkout.Settings
	err := s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		var err error
		st, err = s.checkout.Branding(ctx, tx)
		return err
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=60")
	_, _ = io.WriteString(w, brandCSS(st))
}

// defaultAccent is the checkout accent every store starts with
// (checkout.Settings default); left untouched, account pages keep
// Sooquna's maroon (static/account.css).
const defaultAccent = "#171717"

// brandCSS turns the store's checkout branding into overrides for the
// account pages: its accent (with a tint for hovers and badges, and plain
// headings so they never clash with it) once the merchant has chosen one,
// and its button corner radius.
func brandCSS(st checkout.Settings) string {
	css := fmt.Sprintf(":root{--radius:%dpx}\n", st.ButtonRadius)
	if st.AccentColor != "" && !strings.EqualFold(st.AccentColor, defaultAccent) {
		css += fmt.Sprintf(":root{--accent:%[1]s;--focus:%[1]s;--accent-tint:color-mix(in srgb,%[1]s 9%%,#fff);--heading:var(--text)}\n", st.AccentColor)
	}
	return css
}

// formatMoney renders minor units as "QAR 12.50".
func formatMoney(amount int64, currency string) string {
	sign := ""
	if amount < 0 {
		sign, amount = "-", -amount
	}
	m, err := money.New(amount, currency)
	if err != nil {
		return ""
	}
	return sign + currency + " " + m.Decimal()
}

// Shell renders another module's page body inside the account frame
// (header, navigation, branding, language). body must be trusted HTML the
// caller rendered from an escaping template.
func (s *Service) Shell(w http.ResponseWriter, r *http.Request, status int, title string, body template.HTML) {
	p := s.basePage(r, "")
	p.Title = title
	p.Data = body
	if status != 0 {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	render(w, "shell.html", p)
}

// Lang is the buyer page language for r (path prefix, else the store's).
func (s *Service) Lang(r *http.Request) string {
	if l := i18n.PathLocale(r.Context()); l != "" {
		return l
	}
	return i18n.Negotiate(strings.ToLower(current(r.Context()).PrimaryLocale), "")
}

// Session is the signed-in customer for r, if any.
func (s *Service) Session(r *http.Request) (customers.Session, bool) { return s.session(r) }

// PageHeaders wraps a feature's buyer pages with the account's headers.
func PageHeaders(next http.Handler) http.Handler { return pageHeaders(next) }
