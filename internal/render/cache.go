package render

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Page cache (specs 17 §3, layer B). Anonymous visitors without a cart get
// pages from Valkey; the theme loads cart counts with JS, so pages stay
// shareable. Keys hang off the store's cache epoch: any change that can show
// on the storefront bumps it (Subscribe), so nothing is ever stale for long;
// the TTL bounds the rest.
const (
	pageTTL      = 5 * time.Minute
	maxCacheBody = 1 << 20
	cdnMaxAge    = 60 // seconds (no tag purge at the CDN yet: keep it short)
)

// ignoredParams don't change the page (tracking).
func ignoredParam(k string) bool {
	k = strings.ToLower(k)
	return strings.HasPrefix(k, "utm_") || k == "fbclid" || k == "gclid" || k == "_ga" || k == "ttclid" || k == "_pos" || k == "_sid" || k == "_ss"
}

// cacheableRequest: GET, no cart, no signed-in customer, no preview, no
// posted-form message.
func cacheableRequest(req *http.Request) bool {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return false
	}
	for _, name := range []string{checkout.CartCookie, customers.SessionCookie, previewCookie, passwordCookie, launchCookie} {
		if c, err := req.Cookie(name); err == nil && c.Value != "" {
			return false
		}
	}
	q := req.URL.Query()
	return !q.Has("preview_theme") && !q.Has("preview_launch") && !q.Has("design_token") && !q.Has("form_type") && !q.Has("contact_posted")
}

// normalizedQuery sorts parameters and drops tracking ones.
func normalizedQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		if !ignoredParam(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		vals := append([]string{}, q[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			b.WriteString(url.QueryEscape(k) + "=" + url.QueryEscape(v) + "&")
		}
	}
	return b.String()
}

func (r *Renderer) pageKey(ctx context.Context, sc tenancy.StoreContext, req *http.Request) (string, error) {
	lang, _ := ctx.Value(langKey{}).(string)
	h := sha256.Sum256([]byte(req.Host + "|" + req.URL.Path + "?" + normalizedQuery(req.URL.Query())))
	return cache.ForStore(sc.ID).Versioned(ctx, r.rc, "page", string(sc.Status), lang, hex.EncodeToString(h[:16]))
}

type cachedPage struct {
	status int
	ctype  string
	body   []byte
}

func (r *Renderer) cacheGet(ctx context.Context, key string) (cachedPage, bool) {
	m, err := r.rc.HGetAll(ctx, key).Result()
	if err != nil || len(m) == 0 {
		return cachedPage{}, false
	}
	status, _ := strconv.Atoi(m["s"])
	if status == 0 {
		return cachedPage{}, false
	}
	return cachedPage{status: status, ctype: m["t"], body: []byte(m["b"])}, true
}

func (r *Renderer) cacheSet(ctx context.Context, key string, p cachedPage) {
	if len(p.body) > maxCacheBody {
		return
	}
	pipe := r.rc.Pipeline()
	pipe.HSet(ctx, key, "s", p.status, "t", p.ctype, "b", p.body)
	pipe.Expire(ctx, key, pageTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		r.log.WarnContext(ctx, "page cache write failed", "error", err)
	}
}

// cacheHeaders: shareable pages may sit briefly at the CDN; personal ones
// never.
func cacheHeaders(h http.Header, shared bool, storeID string) {
	if shared {
		h.Set("Cache-Control", "public, max-age=0, s-maxage="+strconv.Itoa(cdnMaxAge)+", stale-while-revalidate=86400")
		h.Set("Cache-Tag", "store-"+storeID)
		return
	}
	h.Set("Cache-Control", "private, no-store")
}

// invalidating lists the events that can change what the storefront shows.
var invalidating = []string{"product.*", "collection.*", "inventory_level.*", "location.*", "metaobject.*", "store.*", "theme.*",
	"page.*", "menu.*", "blog.*", "article.*", "redirect.*", "domain.*", "policy.*", "store_feature.*"}

// Subscribe purges a store's pages when its catalog, theme or settings
// change (worker side). The epoch bump orphans every cached page at once.
func Subscribe(bus *outbox.Bus, rc redis.Cmdable) {
	for _, pattern := range invalidating {
		name := "storefront.page_cache." + strings.TrimSuffix(pattern, ".*")
		bus.Subscribe(name, pattern, func(ctx context.Context, _ db.TenantTx, e outbox.Event) error {
			return cache.ForStore(e.StoreID).BumpEpoch(ctx, rc)
		})
	}
}
