// Package engage holds the store features that keep customers buying
// (specs 39, 27 §7): wishlist, product reviews, back-in-stock alerts, cash
// on delivery confirmation, return requests and bestseller ranks. Each is
// switched on in Store features; while off its endpoints answer 404 and its
// jobs skip the store.
//
// Storefront endpoints live under /apps/* on the store's domain (as Sooquna
// app proxies do): same-origin JSON with the storefront header, rate
// limited, honeypot-checked where anyone can write.
package engage

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

//go:embed locales/*.json
var localesFS embed.FS

//go:embed templates/*.html
var templatesFS embed.FS

var msgs = i18n.MustLoad(localesFS, "locales")

var (
	ErrOff      = errs.NotFound("feature_off", "This feature isn't available in this store.")
	ErrNotFound = errs.NotFound("not_found", "Not found.")
	errCSRF     = errs.Forbidden("csrf", "Reload the page and try again.")
)

type Config struct {
	ClientIPSource httpx.ClientIPSource
	// StorefrontURL is a store's public URL (links in emails).
	StorefrontURL func(handle string) string
}

type Service struct {
	cfg       Config
	tdb       *db.TenantDB
	features  *features.Service
	notify    *notify.Service
	orders    *orders.Service
	customers *customers.Service
	account   *account.Service
	stores    *tenancy.Resolver
	jobs      *jobs.Client
	events    outbox.Emitter
	limiter   *ratelimit.Limiter
	replier   Replier            // WhatsApp inbox (specs-v2/58); nil: off
	media     *media.Service     // review photos (specs-v2/48)
	discounts *discounts.Service // photo-review thank-you codes
	log       *slog.Logger
}

func NewService(cfg Config, tdb *db.TenantDB, feat *features.Service, n *notify.Service, ord *orders.Service, cust *customers.Service,
	acct *account.Service, stores *tenancy.Resolver, jc *jobs.Client, limiter *ratelimit.Limiter, log *slog.Logger) *Service {
	s := &Service{cfg: cfg, tdb: tdb, features: feat, notify: n, orders: ord, customers: cust, account: acct, stores: stores, jobs: jc,
		events: outbox.Emitter{Jobs: jc}, limiter: limiter, log: log}
	if acct != nil {
		acct.AddOrderPanel(s.codPanel)
		acct.AddOrderPanel(s.returnsPanel)
		acct.AddOrderPanel(s.giftPanel)
		acct.AddNav(account.NavItem{Feature: features.Wishlist, Label: "nav.wishlist", Href: "/wishlist"})
	}
	if ord != nil {
		ord.SetCODConfirmation(func(ctx context.Context, tx db.TenantTx) bool {
			set, err := feat.Enabled(ctx, tx)
			return err == nil && set.On(features.CODConfirmation)
		})
	}
	return s
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

// forStore gives event handlers and jobs the store's context.
func (s *Service) forStore(ctx context.Context, storeID uuid.UUID) (context.Context, error) {
	if sc, ok := tenancy.FromContext(ctx); ok && sc.ID == storeID {
		return ctx, nil
	}
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, err
	}
	return tenancy.NewContext(ctx, sc), nil
}

// system acts for the platform (jobs, buyers' own actions) on orders.
func system(ctx context.Context, name string) context.Context {
	return authz.WithEffective(ctx, authz.Effective{StoreID: current(ctx).ID, Kind: "system", ActorName: name,
		Permissions: []authz.Permission{authz.OrdersView, authz.OrdersEdit, authz.OrdersFulfill, authz.OrdersCancel, authz.OrdersRefund, authz.OrdersViewAll}})
}

func (s *Service) set(ctx context.Context, tx db.TenantTx) features.Set {
	set, err := s.features.Enabled(ctx, tx)
	if err != nil {
		s.log.WarnContext(ctx, "features", "error", err)
	}
	return set
}

func (s *Service) on(ctx context.Context, key string) (features.Set, bool) {
	set, err := s.features.EnabledFor(ctx, current(ctx).ID)
	if err != nil {
		return set, false
	}
	return set, set.On(key)
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

// links is the store's customer-facing links (storelinks).
func (s *Service) links(ctx context.Context) storelinks.Links {
	if s.cfg.StorefrontURL == nil {
		return storelinks.Links{}
	}
	return storelinks.For(current(ctx), s.cfg.StorefrontURL(current(ctx).Handle))
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+field, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// ---------- storefront API plumbing ----------

// StorefrontRoutes mounts /apps/* (JSON) and the buyers' feature pages.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Route("/apps", func(r chi.Router) {
		r.Use(s.apiGuard)
		r.Get("/wishlist", s.httpWishlist)
		r.Post("/wishlist", s.httpWishlistAdd)
		r.Delete("/wishlist/{product_id}", s.httpWishlistRemove)
		r.Post("/wishlist/merge", s.httpWishlistMerge)
		r.Post("/reviews", s.httpReviewCreate)
		r.Post("/reviews/{id}/vote", s.httpReviewVote)
		r.Post("/back-in-stock", s.httpStockSubscribe)
		r.Post("/cod/{token}/confirm", s.httpCODConfirm)
		r.Post("/cod/{token}/decline", s.httpCODDecline)
		r.Post("/returns/{token}", s.httpReturnRequest)
	})
	r.Group(func(r chi.Router) {
		r.Use(account.PageHeaders)
		r.Get("/account/review", s.httpReviewPage)
		// Back-in-stock alert links (specs-v2/49): plain links from email
		// and WhatsApp, the token is the credential.
		r.Get("/apps/back-in-stock/{token}", s.httpStockClick)
		r.Get("/apps/back-in-stock/{token}/unsubscribe", s.httpStockUnsubscribe)
		r.Post("/apps/back-in-stock/{token}/unsubscribe", s.httpStockUnsubscribe)
	})
}

// apiGuard: a header a cross-site form can't send, a same-origin Origin,
// no caching, and a per-visitor rate on writes.
func (s *Service) apiGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			if r.Header.Get("X-Sooquna-Storefront") == "" {
				httpx.WriteError(w, r, errCSRF)
				return
			}
			if o := r.Header.Get("Origin"); o != "" {
				u, err := url.Parse(o)
				if err != nil || !strings.EqualFold(hostOnly(u.Host), hostOnly(r.Host)) {
					httpx.WriteError(w, r, errCSRF)
					return
				}
			}
			if s.limiter != nil {
				key := cache.GlobalKey("rl", "apps", current(r.Context()).ID.String(), httpx.ClientIP(r, s.cfg.ClientIPSource).String())
				if res, err := s.limiter.Allow(r.Context(), key, ratelimit.PerMinute(120, 40)); err == nil && !res.Allowed {
					httpx.WriteError(w, r, errs.RateLimited("rate_limited", "Too many requests. Try again in a minute.", time.Minute))
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func hostOnly(h string) string {
	if i := strings.LastIndex(h, ":"); i > 0 && !strings.Contains(h[i:], "]") {
		return h[:i]
	}
	return h
}

// limit applies a stricter per-visitor rate (reviews, alerts).
func (s *Service) limit(r *http.Request, name string, perMinute, burst int) error {
	if s.limiter == nil {
		return nil
	}
	key := cache.GlobalKey("rl", "apps_"+name, current(r.Context()).ID.String(), httpx.ClientIP(r, s.cfg.ClientIPSource).String())
	res, err := s.limiter.Allow(r.Context(), key, ratelimit.PerMinute(perMinute, burst))
	if err == nil && !res.Allowed {
		return errs.RateLimited("rate_limited", "Too many requests. Try again in a minute.", time.Minute)
	}
	return nil
}

func decode[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var v T
	err := httpx.DecodeJSON(w, r, &v, 32<<10)
	return v, err
}

func reply(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpx.WriteJSON(w, status, v)
}

// session is the signed-in buyer, if any.
func (s *Service) session(r *http.Request) (customers.Session, bool) {
	c, err := r.Cookie(customers.SessionCookie)
	if err != nil || c.Value == "" {
		return customers.Session{}, false
	}
	sess, err := s.customers.SessionFor(r.Context(), c.Value)
	return sess, err == nil
}

// lang is the buyer's language for a storefront request.
func lang(r *http.Request) string {
	if l := i18n.PathLocale(r.Context()); l != "" {
		return l
	}
	if l := r.Header.Get("X-Sooquna-Locale"); l != "" {
		return i18n.Negotiate(l, "")
	}
	return i18n.Negotiate(strings.ToLower(current(r.Context()).PrimaryLocale), r.Header.Get("Accept-Language"))
}

// ---------- buyer-facing templates ----------

type view struct {
	Lang string
	Root string
	Data any
}

func (v view) T(key string, args ...any) string {
	pairs := make([]string, 0, len(args))
	for _, a := range args {
		pairs = append(pairs, fmt.Sprint(a))
	}
	return msgs.T(v.Lang, key, pairs...)
}

var tmpl = template.Must(template.New("engage").Funcs(template.FuncMap{
	"json": func(v any) string { b, _ := json.Marshal(v); return string(b) },
	"seq": func(v any) []int {
		var n int
		switch x := v.(type) {
		case int:
			n = x
		case int64:
			n = int(x)
		}
		n = min(max(n, 0), 100)
		out := make([]int, n)
		for i := range out {
			out[i] = i + 1
		}
		return out
	},
}).ParseFS(templatesFS, "templates/*.html"))

// Reason names a return reason in the buyer's language; the store's own
// reasons show as typed.
func (v view) Reason(r string) string {
	k := "returns.reason." + r
	if out := v.T(k); out != k {
		return out
	}
	return r
}

func renderHTML(name string, v view) template.HTML {
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, name, v); err != nil {
		slog.Default().Error("engage template", "name", name, "error", err)
		return ""
	}
	return template.HTML(b.String()) //nolint:gosec // html/template output
}

func t(lang, key string) string { return msgs.T(lang, key) }
