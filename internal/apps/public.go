package apps

// The public Admin API (/admin/api/{version}/...). Requests carry an app
// token; the store comes from the token. Routes are the store routes the
// version exposes (rules below), each also needing its resource scope, and
// the app's permissions follow the request: read scopes on GET, read and
// write on changes.

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var (
	errNoToken      = errs.Unauthenticated("missing_access_token", "Send the app's access token in the X-Sooquna-Access-Token header.")
	errBadToken     = errs.Unauthenticated("invalid_access_token", "The access token is invalid or was revoked.")
	errScope        = errs.Forbidden("missing_scope", "The app doesn't have the access scope this needs.")
	errStoreBlocked = errs.Forbidden("store_unavailable", "This store can't be reached through the API right now.")
)

// Caller is the app making a public API request.
type Caller struct {
	StoreID    uuid.UUID
	TokenID    uuid.UUID
	AppID      uuid.UUID
	AppName    string
	Kind       string // admin | storefront
	Scopes     []string
	APIVersion string // the version in the URL
}

type callerKey struct{}

func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}

// tokenFrom reads X-Sooquna-Access-Token, or a bearer token.
func tokenFrom(r *http.Request, header string) string {
	if t := strings.TrimSpace(r.Header.Get(header)); t != "" {
		return t
	}
	if a := r.Header.Get("Authorization"); len(a) > 7 && strings.EqualFold(a[:7], "bearer ") {
		return strings.TrimSpace(a[7:])
	}
	return ""
}

type tokenRow struct {
	StoreID, ID, AppID  uuid.UUID
	Kind                string
	Scopes              []string
	Revoked             bool
	AppName, APIVersion string
	LastUsed            *time.Time
}

func (s *Service) lookupToken(ctx context.Context, token string) (tokenRow, error) {
	var t tokenRow
	// nosemgrep: tenant-query-on-raw-pool -- the token identifies the store: a SECURITY DEFINER lookup by hash
	err := s.tdb.Pool().QueryRow(ctx, `SELECT store_id, id, app_id, kind, scopes, revoked, app_name, api_version, last_used_at FROM api_token_by_hash($1)`,
		HashToken(token)).Scan(&t.StoreID, &t.ID, &t.AppID, &t.Kind, &t.Scopes, &t.Revoked, &t.AppName, &t.APIVersion, &t.LastUsed)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, errBadToken
	}
	if err != nil {
		return t, err
	}
	if t.Revoked {
		return t, errBadToken
	}
	return t, nil
}

// versionHeaders validates {version} and adds its headers.
func (s *Service) versionHeaders(w http.ResponseWriter, r *http.Request) (Version, bool) {
	name := chi.URLParam(r, "version")
	v, ok := VersionOf(name)
	now := s.now()
	if !ok || !v.Supported(now) {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]any{"code": "unsupported_version",
			"detail": "API version " + name + " isn't supported.", "supported_versions": supportedVersions(now)})
		return v, false
	}
	w.Header().Set("X-Sooquna-API-Version", v.Name)
	if v.Deprecated(now) {
		w.Header().Set("Deprecation", "@"+strconv.FormatInt(v.Sunset.Add(-deprecationWindow).Unix(), 10))
		w.Header().Set("Sunset", v.Sunset.UTC().Format(http.TimeFormat))
		if s.cfg.DocsURL != "" {
			w.Header().Set("Link", "<"+s.cfg.DocsURL+"/versioning>; rel=\"deprecation\"; type=\"text/html\"")
		}
	}
	return v, true
}

// Middleware authenticates public Admin API requests and sets the store,
// the app's permissions and the audit actor.
func (s *Service) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := s.now()
		w.Header().Set("Cache-Control", "no-store")
		v, ok := s.versionHeaders(w, r)
		if !ok {
			return
		}
		token := tokenFrom(r, "X-Sooquna-Access-Token")
		if token == "" {
			httpx.WriteError(w, r, errNoToken)
			return
		}
		ctx := r.Context()
		ip := httpx.ClientIP(r, s.cfg.ClientIPSource)
		if err := s.TokenGuessingBlocked(ctx, ip); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		t, err := tokenRow{}, error(errBadToken)
		if strings.HasPrefix(token, PrefixAdmin) {
			if t, err = s.lookupToken(ctx, token); err == nil && t.Kind != "admin" {
				err = errBadToken
			}
		}
		if err != nil {
			if errors.Is(err, errBadToken) {
				s.WrongToken(ctx, ip)
			}
			httpx.WriteError(w, r, err)
			return
		}
		sc, err := s.stores.ByID(ctx, t.StoreID)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if sc.Status == tenancy.StatusClosed || sc.Status == tenancy.StatusFrozen {
			httpx.WriteError(w, r, errStoreBlocked)
			return
		}
		// GraphQL has a cost bucket of its own (specs-v2/56).
		if !strings.HasSuffix(r.URL.Path, "/graphql.json") && !s.rateLimit(w, r, t) {
			return
		}
		write := r.Method != http.MethodGet && r.Method != http.MethodHead
		eff := authz.Effective{StoreID: t.StoreID, Kind: "app", ActorName: t.AppName, Permissions: authz.ScopePermissionsFor(t.Scopes, write), AppID: &t.AppID}
		if !slices.Contains(t.Scopes, authz.ScopeAllOrders) {
			since := s.now().AddDate(0, 0, -60)
			eff.OrdersSince = &since
		}
		ctx = tenancy.NewContext(ctx, sc)
		ctx = authz.WithEffective(ctx, eff)
		ctx = audit.WithActor(ctx, audit.Actor{Type: "api_client", ID: t.AppID.String(), Name: t.AppName, IP: ip, UserAgent: r.UserAgent(),
			RequestID: httpx.RequestID(ctx)})
		ctx = WithCaller(ctx, Caller{StoreID: t.StoreID, TokenID: t.ID, AppID: t.AppID, AppName: t.AppName, Kind: t.Kind, Scopes: t.Scopes, APIVersion: v.Name})
		s.touch(ctx, t, ip)
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r.WithContext(ctx))
		s.logRequest(ctx, "admin", v.Name, r, ww.Status(), s.now().Sub(start), ip, &t.AppID, t.StoreID)
	})
}

// StorefrontCaller is who calls the Storefront API (its public token).
type StorefrontCaller struct {
	StoreID, AppID, TokenID uuid.UUID
	AppName                 string
}

// Wrong tokens are counted per IP address. Guessing can't succeed (40
// random base62 characters), but every guess costs a lookup: past
// wrongTokensPerMinute the address gets 429 for wrongTokenBlock.
const (
	wrongTokensPerMinute = 20
	wrongTokenBlock      = 10 * time.Minute
)

var errTokenGuessing = errs.RateLimited("too_many_invalid_tokens",
	"Too many requests with invalid access tokens from this address: retry later.", wrongTokenBlock)

func wrongTokenKeys(ip netip.Addr) (count, block string) {
	return cache.GlobalKey("rl", "wrong_token", ip.String()), cache.GlobalKey("block", "wrong_token", ip.String())
}

// TokenGuessingBlocked is errTokenGuessing while ip is blocked. It fails open
// when Valkey is unavailable.
func (s *Service) TokenGuessingBlocked(ctx context.Context, ip netip.Addr) error {
	if s.rc == nil || !ip.IsValid() {
		return nil
	}
	_, block := wrongTokenKeys(ip)
	if n, err := s.rc.Exists(ctx, block).Result(); err == nil && n > 0 {
		return errTokenGuessing
	}
	return nil
}

// WrongToken counts an invalid or revoked token sent from ip.
func (s *Service) WrongToken(ctx context.Context, ip netip.Addr) {
	if s.rc == nil || s.limiter == nil || !ip.IsValid() {
		return
	}
	count, block := wrongTokenKeys(ip)
	res, err := s.limiter.Allow(ctx, count, ratelimit.PerMinute(wrongTokensPerMinute, wrongTokensPerMinute))
	if err != nil || res.Allowed {
		return
	}
	if err := s.rc.Set(ctx, block, 1, wrongTokenBlock).Err(); err == nil {
		s.log.WarnContext(ctx, "api: blocking an address sending invalid tokens", slog.String("ip", ip.String()))
	}
}

// LookupStorefront resolves a Storefront API token.
func (s *Service) LookupStorefront(ctx context.Context, token string) (StorefrontCaller, error) {
	if !strings.HasPrefix(token, PrefixStorefront) {
		return StorefrontCaller{}, errBadToken
	}
	t, err := s.lookupToken(ctx, token)
	if err != nil {
		return StorefrontCaller{}, err
	}
	if t.Kind != "storefront" {
		return StorefrontCaller{}, errBadToken
	}
	return StorefrontCaller{StoreID: t.StoreID, AppID: t.AppID, TokenID: t.ID, AppName: t.AppName}, nil
}

// LogRequest samples a Storefront API request into the usage log.
func (s *Service) LogRequest(ctx context.Context, version string, r *http.Request, status int, took time.Duration, ip netip.Addr, c StorefrontCaller) {
	s.logRequest(ctx, "storefront", version, r, status, took, ip, &c.AppID, c.StoreID)
}

// rateLimit is a leaky bucket per app per store: 40 requests, leaking at
// the plan's rate.
func (s *Service) rateLimit(w http.ResponseWriter, r *http.Request, t tokenRow) bool {
	if s.limiter == nil {
		return true
	}
	ctx := r.Context()
	rate := 2.0
	if s.limits != nil {
		if n, err := s.limits.Limit(ctx, t.StoreID, "api_rate_per_sec"); err == nil && n > 0 {
			rate = float64(n)
		}
	}
	const bucket = 40
	res, err := s.limiter.Allow(ctx, cache.GlobalKey("rl", "admin_api", t.StoreID.String(), t.AppID.String()), ratelimit.Limit{Rate: rate, Burst: bucket})
	if err != nil {
		return true // the limiter failing open beats an outage
	}
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(bucket))
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(max(res.Remaining, 0)))
	w.Header().Set("X-RateLimit-Reset", strconv.Itoa(int(math.Ceil(float64(bucket-max(res.Remaining, 0))/rate))))
	if !res.Allowed {
		retry := max(int(math.Ceil(res.RetryAfter.Seconds())), 1)
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		httpx.WriteError(w, r, errs.RateLimited("rate_limited", "Too many requests: slow down and retry after the Retry-After seconds.",
			time.Duration(retry)*time.Second))
		return false
	}
	return true
}

// touch records when a token was last used (at most once a minute).
func (s *Service) touch(ctx context.Context, t tokenRow, ip netip.Addr) {
	if t.LastUsed != nil && s.now().Sub(*t.LastUsed) < time.Minute {
		return
	}
	bg := context.WithoutCancel(ctx)
	go func() {
		var addr *string
		if ip.IsValid() {
			a := ip.String()
			addr = &a
		}
		_ = s.tdb.WithStore(bg, t.StoreID, func(tx db.TenantTx) error {
			_, err := tx.Exec(bg, `UPDATE api_tokens SET last_used_at = now(), last_used_ip = $2::inet WHERE id = $1`, t.ID, addr)
			return err
		})
	}()
}

// routePattern is the matched route ("/products/{id}"), so logs group by
// endpoint and never keep ids or query strings.
func routePattern(r *http.Request) string {
	if rc := chi.RouteContext(r.Context()); rc != nil && rc.RoutePattern() != "" {
		return rc.RoutePattern()
	}
	return r.URL.Path
}

// logSample: one request in ten, and every error, is kept for 30 days.
const logSample = 10

func (s *Service) logRequest(ctx context.Context, surface, version string, r *http.Request, status int, took time.Duration, ip netip.Addr,
	appID *uuid.UUID, storeID uuid.UUID) {
	id := ids.New()
	if status < 400 && id[15]%logSample != 0 {
		return
	}
	pattern := routePattern(r)
	bg := context.WithoutCancel(ctx)
	go func() {
		var addr *string
		if ip.IsValid() {
			a := ip.String()
			addr = &a
		}
		err := s.tdb.WithStore(bg, storeID, func(tx db.TenantTx) error {
			_, err := tx.Exec(bg, `INSERT INTO api_request_logs (store_id, id, app_id, surface, api_version, method, path, status, latency_ms, ip)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::inet)`, storeID, id, appID, surface, version, r.Method, pattern, status,
				int(took.Milliseconds()), addr)
			return err
		})
		if err != nil {
			s.log.DebugContext(bg, "api request log", "error", err)
		}
	}()
}

// ---------- which store routes are public ----------

// rule maps a store route path to its resource scope in the public API.
type rule struct {
	prefix   string // chi pattern prefix, matched on whole segments
	resource string // scope key; "" excludes
	readOnly bool   // only GET is public
}

// rules for 2026-10, first match wins. Exclusions come first.
var rules = []rule{
	// Admin-UI workflows and previews stay internal.
	{prefix: "/products/facets"}, {prefix: "/product-imports"}, {prefix: "/product-exports"}, {prefix: "/customer-imports"},
	{prefix: "/inventory/imports"}, {prefix: "/inventory/export"}, {prefix: "/stock-counts"}, {prefix: "/orders/counts"},
	{prefix: "/orders/{id}/comments"}, {prefix: "/orders/{id}/timeline"}, {prefix: "/orders/{id}/duplicate"}, {prefix: "/orders/carriers"},
	{prefix: "/themes/library"}, {prefix: "/themes/live"}, {prefix: "/themes/{id}/preview"}, {prefix: "/themes/{id}/preview-links"},
	{prefix: "/themes/{id}/errors"}, {prefix: "/themes/{id}/editor"}, {prefix: "/translations/auto"}, {prefix: "/translations/export"},
	{prefix: "/translations/import"}, {prefix: "/redirects/export"}, {prefix: "/redirects/import"}, {prefix: "/segments/preview"},
	{prefix: "/discounts/preview"}, {prefix: "/files/storage"}, {prefix: "/analytics/reports/{key}/export"},
	{prefix: "/customers/{id}/loyalty", resource: "loyalty"}, {prefix: "/loyalty/program", resource: "loyalty"},
	{prefix: "/loyalty/members", resource: "loyalty"}, {prefix: "/loyalty/referrals", resource: "loyalty"},
	{prefix: "/customers/{id}/comments"}, {prefix: "/customers/{id}/timeline"}, {prefix: "/customers/{id}/duplicates"},
	{prefix: "/customers/{id}/merge-preview"}, {prefix: "/customers/{id}/merge"}, {prefix: "/customers/{id}/erase"},
	// Product media are set with the product (media on create and update).
	{prefix: "/products/{id}/media"},
	{prefix: "/discounts/{id}/codes/export"}, {prefix: "/inventory/settings"}, {prefix: "/invoices/export"}, {prefix: "/themes/{id}/presence"},
	{prefix: "/launch-events/{id}/preview"}, {prefix: "/themes/{id}/github"}, {prefix: "/themes/{id}/update"}, {prefix: "/theme-store"},

	{prefix: "/products", resource: "products"},
	{prefix: "/variants", resource: "products"},
	{prefix: "/collections", resource: "products"},
	{prefix: "/taxonomy", resource: "products"},
	{prefix: "/metafield-definitions", resource: "metaobjects"},
	{prefix: "/metafields", resource: "metaobjects"},
	{prefix: "/metaobject-definitions", resource: "metaobjects"},
	{prefix: "/metaobjects", resource: "metaobjects"},
	{prefix: "/inventory", resource: "inventory"},
	{prefix: "/inventory-transfers", resource: "inventory"},
	{prefix: "/suppliers", resource: "inventory"},
	{prefix: "/purchase-orders", resource: "inventory"},
	{prefix: "/locations", resource: "locations"},
	{prefix: "/customers", resource: "customers"},
	{prefix: "/segments", resource: "customers"},
	{prefix: "/orders/{id}/fulfillments", resource: "fulfillments"},
	{prefix: "/orders/{id}/fulfillment-orders", resource: "fulfillments"},
	{prefix: "/orders/{id}/shipping-labels", resource: "fulfillments"},
	{prefix: "/orders/{id}/shipments", resource: "fulfillments"},
	{prefix: "/shipments", resource: "fulfillments"},
	{prefix: "/orders/{id}/returns", resource: "returns"},
	{prefix: "/returns", resource: "returns"},
	{prefix: "/orders", resource: "orders"},
	{prefix: "/abandoned-checkouts", resource: "orders", readOnly: true},
	{prefix: "/invoices", resource: "orders", readOnly: true},
	{prefix: "/draft-orders", resource: "draft_orders"},
	{prefix: "/discounts", resource: "discounts"},
	{prefix: "/gift-cards", resource: "gift_cards"},
	{prefix: "/pages", resource: "content"},
	{prefix: "/blogs", resource: "content"},
	{prefix: "/articles", resource: "content"},
	{prefix: "/menus", resource: "content"},
	{prefix: "/redirects", resource: "content"},
	{prefix: "/policies", resource: "content"},
	{prefix: "/themes", resource: "themes"},
	{prefix: "/theme-schedules", resource: "themes"},
	{prefix: "/launch-events", resource: "launchpad"},
	{prefix: "/files", resource: "files"},
	{prefix: "/locales", resource: "translations", readOnly: true},
	{prefix: "/translations", resource: "translations"},
	{prefix: "/analytics/reports", resource: "reports", readOnly: true},
	{prefix: "/shipping", resource: "shipping", readOnly: true},
}

func hasPrefixSegments(pattern, prefix string) bool {
	return pattern == prefix || strings.HasPrefix(pattern, prefix+"/")
}

// RouteResource is the scope a public route needs ("" when it isn't public).
func RouteResource(method, pattern string) (string, bool) {
	for _, ru := range rules {
		if !hasPrefixSegments(pattern, ru.prefix) {
			continue
		}
		if ru.resource == "" {
			return "", false
		}
		if ru.readOnly && method != http.MethodGet {
			return "", false
		}
		sc, ok := authz.ScopeResource(ru.resource)
		if !ok || (sc.ReadOnly && method != http.MethodGet) {
			return "", false
		}
		return ru.resource, true
	}
	return "", false
}

// RouteFilter mounts the public store routes, each guarded by its scope.
func (s *Service) RouteFilter() authz.RouteFilter {
	return func(method, pattern string, d authz.Decl) ([]func(http.Handler) http.Handler, bool) {
		if d.Public || d.Authenticated || authz.StepUp[d.Permission] {
			return nil, false
		}
		resource, ok := RouteResource(method, pattern)
		if !ok {
			return nil, false
		}
		// The declared permission must be one the resource's scope grants
		// for this kind of request (a GET only has read permissions).
		if d.Permission != "" {
			sc, _ := authz.ScopeResource(resource)
			write := method != http.MethodGet && method != http.MethodHead
			if !slices.Contains(sc.Read, d.Permission) && (!write || !slices.Contains(sc.Write, d.Permission)) {
				return nil, false
			}
		}
		return []func(http.Handler) http.Handler{RequireScope(resource, method != http.MethodGet && method != http.MethodHead)}, true
	}
}

// RequireScope checks the caller's resource scope.
func RequireScope(resource string, write bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, ok := CallerFrom(r.Context())
			if !ok || !authz.HasScope(c.Scopes, resource, write) {
				httpx.WriteError(w, r, errScope)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
