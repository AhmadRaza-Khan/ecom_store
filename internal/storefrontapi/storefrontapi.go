// Package storefrontapi is specs 30 §1c: a public, read-mostly API for
// headless storefronts and mobile apps (/api/storefront/{version}/...).
// The token is safe to ship in a browser or app: it reads published
// catalog and content, manages carts (handing them to the hosted checkout),
// and signs customers in for their own account. Rate limited by IP and
// token; CORS is open.
package storefrontapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/search"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Prefix is where the API is mounted (store domains and the API host).
const Prefix = "/api/storefront/{version}"

var (
	errNoToken  = errs.Unauthenticated("missing_storefront_token", "Send the Storefront API token in the X-Sooquna-Storefront-Access-Token header.")
	errNotFound = errs.NotFound("not_found", "Not found.")
)

type Config struct {
	ClientIPSource httpx.ClientIPSource
	StorefrontURL  func(handle string) string
}

type Service struct {
	cfg       Config
	tdb       *db.TenantDB
	apps      *apps.Service
	checkout  *checkout.Service
	customers *customers.Service
	search    *search.Service
	media     *media.Service
	stores    *tenancy.Resolver
	limiter   *ratelimit.Limiter
	log       *slog.Logger
	graphql   http.Handler // Storefront GraphQL (specs-v2/56)
	innerOnce sync.Once
	inner     http.Handler
}

func NewService(cfg Config, tdb *db.TenantDB, a *apps.Service, co *checkout.Service, cust *customers.Service, srch *search.Service, ms *media.Service,
	stores *tenancy.Resolver, limiter *ratelimit.Limiter, log *slog.Logger) *Service {
	return &Service{cfg: cfg, tdb: tdb, apps: a, checkout: co, customers: cust, search: srch, media: ms, stores: stores, limiter: limiter, log: log}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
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

// Routes mounts the API (r is already at Prefix).
func (s *Service) Routes(r chi.Router) {
	r.Use(s.cors)
	r.Options("/*", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	r.Group(func(r chi.Router) {
		r.Use(s.middleware)
		r.NotFound(func(w http.ResponseWriter, r *http.Request) { httpx.WriteError(w, r, errNotFound) })
		if s.graphql != nil { // specs-v2/56
			r.Handle("/graphql.json", s.graphql)
		}
		s.resourceRoutes(r)
	})
}

// SetGraphQL mounts the Storefront GraphQL endpoint (behind the token).
func (s *Service) SetGraphQL(h http.Handler) { s.graphql = h }

// Call runs a Storefront API route in-process for the request's store
// (GraphQL): customerToken is the X-Sooquna-Customer-Access-Token.
func (s *Service) Call(ctx context.Context, method, path string, body any, customerToken string) (int, []byte, error) {
	s.innerOnce.Do(func() {
		h := chi.NewRouter()
		h.Route(Prefix, func(r chi.Router) {
			r.NotFound(func(w http.ResponseWriter, r *http.Request) { httpx.WriteError(w, r, errNotFound) })
			s.resourceRoutes(r)
		})
		s.inner = h
	})
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	ctx = context.WithValue(ctx, chi.RouteCtxKey, (*chi.Context)(nil))
	req, err := http.NewRequestWithContext(ctx, method, "/api/storefront/"+apps.CurrentVersion+"/"+strings.TrimPrefix(path, "/"), rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if customerToken != "" {
		req.Header.Set("X-Sooquna-Customer-Access-Token", customerToken)
	}
	if lang, ok := ctx.Value(localeKey{}).(string); ok && lang != "" {
		req.Header.Set("Accept-Language", lang)
	}
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	s.inner.ServeHTTP(rec, req)
	return rec.status, rec.body.Bytes(), nil
}

type recorder struct {
	header http.Header
	body   bytes.Buffer
	status int
	wrote  bool
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
}
func (r *recorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.body.Write(b)
}

type localeKey struct{}

// WithLocale carries a GraphQL request's language to its calls.
func WithLocale(ctx context.Context, lang string) context.Context {
	return context.WithValue(ctx, localeKey{}, lang)
}

func (s *Service) resourceRoutes(r chi.Router) {
	{
		r.Get("/shop", s.httpShop)
		r.Get("/localization", s.httpLocalization)
		r.Get("/products", s.httpProducts)
		r.Get("/products/{handle}", s.httpProduct)
		r.Get("/collections", s.httpCollections)
		r.Get("/collections/{handle}", s.httpCollection)
		r.Get("/collections/{handle}/products", s.httpCollectionProducts)
		r.Get("/search", s.httpSearch)
		r.Get("/menus/{handle}", s.httpMenu)
		r.Get("/pages", s.httpPages)
		r.Get("/pages/{handle}", s.httpPage)
		r.Post("/carts", s.httpCreateCart)
		r.Get("/carts/{token}", s.httpCart)
		r.Put("/carts/{token}", s.httpUpdateCart)
		r.Post("/carts/{token}/lines", s.httpAddLines)
		r.Put("/carts/{token}/lines", s.httpUpdateLines)
		r.Delete("/carts/{token}/lines/{key}", s.httpRemoveLine)
		r.Post("/customer", s.httpRegister)
		r.Post("/customer/token", s.httpLogin)
		r.Delete("/customer/token", s.httpLogout)
		r.Get("/customer", s.httpCustomer)
		r.Get("/customer/orders", s.httpCustomerOrders)
	}
}

// cors: the token is public and meant for any origin.
func (s *Service) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Content-Type, X-Sooquna-Storefront-Access-Token, X-Sooquna-Customer-Access-Token, Accept-Language")
		h.Set("Access-Control-Expose-Headers", "X-Sooquna-API-Version, Retry-After")
		h.Set("Access-Control-Max-Age", "86400")
		next.ServeHTTP(w, r)
	})
}

type callerKey struct{}

func (s *Service) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx := r.Context()
		w.Header().Set("Cache-Control", "no-store")
		name := chi.URLParam(r, "version")
		v, ok := apps.VersionOf(name)
		if !ok || !v.Supported(time.Now()) {
			httpx.WriteJSON(w, http.StatusNotFound, map[string]any{"code": "unsupported_version", "detail": "API version " + name + " isn't supported."})
			return
		}
		w.Header().Set("X-Sooquna-API-Version", v.Name)
		token := strings.TrimSpace(r.Header.Get("X-Sooquna-Storefront-Access-Token"))
		if token == "" {
			httpx.WriteError(w, r, errNoToken)
			return
		}
		ip := httpx.ClientIP(r, s.cfg.ClientIPSource)
		if err := s.apps.TokenGuessingBlocked(ctx, ip); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		c, err := s.apps.LookupStorefront(ctx, token)
		if err != nil {
			if errs.As(err).Code == "invalid_access_token" {
				s.apps.WrongToken(ctx, ip)
			}
			httpx.WriteError(w, r, err)
			return
		}
		// On a store's own domain the token must be that store's (the
		// API host and unknown hosts serve any store's token).
		if sc, err := s.stores.ByHost(ctx, r.Host); err == nil && sc.ID != c.StoreID {
			httpx.WriteError(w, r, errs.Unauthenticated("invalid_storefront_token", "This token belongs to another store."))
			return
		}
		sc, err := s.stores.ByID(ctx, c.StoreID)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if sc.StorefrontMode() != tenancy.StorefrontOpen {
			httpx.WriteError(w, r, errs.Unavailable("store_unavailable", "This store isn't open.", nil))
			return
		}
		if s.limiter != nil {
			key := cache.GlobalKey("rl", "storefront_api", c.TokenID.String(), ip.String())
			if res, err := s.limiter.Allow(ctx, key, ratelimit.PerMinute(240, 60)); err == nil && !res.Allowed {
				retry := max(int(res.RetryAfter.Seconds()), 1)
				w.Header().Set("Retry-After", strconv.Itoa(retry))
				httpx.WriteError(w, r, errs.RateLimited("rate_limited", "Too many requests.", time.Duration(retry)*time.Second))
				return
			}
		}
		ctx = tenancy.NewContext(ctx, sc)
		ctx = context.WithValue(ctx, callerKey{}, c)
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r.WithContext(ctx))
		s.apps.LogRequest(ctx, v.Name, r, ww.Status(), time.Since(start), ip, c)
	})
}

// ---------- helpers ----------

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

// page reads ?first= (1-100, default 20) and ?after= (opaque).
func page(r *http.Request) (limit, offset int) {
	limit, _ = strconv.Atoi(r.URL.Query().Get("first"))
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 100)
	if raw, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("after")); err == nil {
		if n, err := strconv.Atoi(strings.TrimPrefix(string(raw), "o:")); err == nil && n > 0 {
			offset = min(n, 10000)
		}
	}
	return limit, offset
}

type PageInfo struct {
	HasNextPage bool   `json:"has_next_page"`
	EndCursor   string `json:"end_cursor"`
}

func pageInfo(offset, got, limit int, more bool) PageInfo {
	if !more && got < limit {
		return PageInfo{}
	}
	return PageInfo{HasNextPage: more, EndCursor: base64.RawURLEncoding.EncodeToString([]byte("o:" + strconv.Itoa(offset+got)))}
}

// locale is the content language asked for (?locale= or the first
// Accept-Language tag), among the store's published ones; "" means the
// primary language. "pt-br" matches "pt-BR", and "ar-QA" falls back to "ar".
func (s *Service) locale(ctx context.Context, r *http.Request) string {
	want := strings.TrimSpace(r.URL.Query().Get("locale"))
	if want == "" {
		want, _, _ = strings.Cut(r.Header.Get("Accept-Language"), ",")
		want, _, _ = strings.Cut(strings.TrimSpace(want), ";")
	}
	want = strings.ToLower(strings.ReplaceAll(want, "_", "-"))
	if want == "" || len(want) > 10 {
		return ""
	}
	base, _, _ := strings.Cut(want, "-")
	primary := strings.ToLower(current(ctx).PrimaryLocale)
	if want == primary || (base == primary && !strings.Contains(primary, "-")) {
		return ""
	}
	var got string
	_ = s.inStore(ctx, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT locale FROM store_locales WHERE published AND lower(locale) IN ($1, $2)
			ORDER BY lower(locale) = $1 DESC LIMIT 1`, want, base).Scan(&got)
	})
	if strings.EqualFold(got, primary) {
		return ""
	}
	return got
}
