package render

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/customers"

	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// FeatureSource tells which store features are on (specs 39).
type FeatureSource interface {
	Enabled(ctx context.Context, tx db.TenantTx) (features.Set, error)
}

// SetFeatures connects store features. Without it every capability-tagged
// section and block renders (themes previewed outside a store).
func (r *Renderer) SetFeatures(f FeatureSource) { r.features = f }

func (st *state) features() *features.Set {
	if st.feat == nil {
		var set features.Set
		if st.r.features != nil {
			var err error
			if set, err = st.r.features.Enabled(st.ctx, st.tx); err != nil {
				st.logErr("features", err)
			}
		}
		st.feat = &set
	}
	return st.feat
}

// featureOn: an untagged section or block always renders; a tagged one only
// while its feature is on.
func (st *state) featureOn(capability string) bool {
	if capability == "" {
		return true
	}
	if st.r.features == nil {
		return true
	}
	return st.features().On(capability)
}

// blockAllowed checks a block's capability: a theme block's own schema, or
// the section's block definition.
func (st *state) blockAllowed(parent *themepkg.Schema, typ string) bool {
	if st.c.has("blocks/" + typ + ".liquid") {
		return st.featureOn(st.c.schema("blocks/" + typ + ".liquid").Capability)
	}
	if parent != nil {
		for _, b := range parent.Blocks {
			if b.Type == typ {
				return st.featureOn(b.Capability)
			}
		}
	}
	return true
}

// featuresObj is the `features` global: features.wishlist is true while
// the store has the wishlist on, and so on for every capability.
func (st *state) featuresObj() *Obj {
	o := newObj("features", "", map[string]any{})
	o.lazy = func(k string) (any, bool) {
		if k == "back_in_stock_whatsapp" {
			// Alerts can go to WhatsApp: the feature allows it and the
			// store has its number connected.
			if !st.featureOn(features.BackInStock) || !st.features().Bool(features.BackInStock, "whatsapp") {
				return false, true
			}
			var on bool
			_ = st.tx.QueryRow(st.ctx, `SELECT EXISTS (SELECT 1 FROM whatsapp_settings WHERE enabled AND status = 'connected')`).Scan(&on)
			return on, true
		}
		if _, ok := features.Lookup(k); !ok {
			return nil, false
		}
		return st.featureOn(k), true
	}
	return o
}

// recentlyViewedObj is the recently_viewed global: the products a shopper
// looked at, from ?recent_ids= (their browser keeps the list; the
// recently-viewed section asks for itself with it).
func (st *state) recentlyViewedObj() *Obj {
	o := newObj("recently_viewed", "", map[string]any{})
	o.lazy = func(k string) (any, bool) {
		if k != "products" && k != "size" {
			return nil, false
		}
		var ids []uuid.UUID
		if st.featureOn(features.RelatedProducts) && st.features().Bool(features.RelatedProducts, "recently_viewed") {
			for _, raw := range strings.Split(st.query("recent_ids"), ",") {
				if id, err := uuid.Parse(strings.TrimSpace(raw)); err == nil && len(ids) < 12 {
					ids = append(ids, id)
				}
			}
		}
		products := []any{}
		if len(ids) > 0 {
			ps, err := st.l.productsByIDs(ids)
			if err != nil {
				st.logErr("recently viewed", err)
			}
			byID := map[string]any{}
			for _, p := range ps {
				byID[p.Str("id")] = p
			}
			for _, id := range ids {
				if p, ok := byID[id.String()]; ok {
					products = append(products, p)
				}
			}
		}
		o.Set("products", products)
		o.Set("size", len(products))
		return o.fields[k], true
	}
	return o
}

// httpBrowsingContext answers /browsing_context_suggestions.json (as
// Sooquna): the visitor's country, for themes that target by country.
func (r *Renderer) httpBrowsingContext(w http.ResponseWriter, req *http.Request) {
	c := strings.ToUpper(req.Header.Get("CF-IPCountry"))
	if len(c) != 2 || c == "XX" || c == "T1" {
		c = ""
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	if c == "" {
		_, _ = w.Write([]byte(`{"detected_values":{}}`))
		return
	}
	b, _ := json.Marshal(map[string]any{"detected_values": map[string]any{"country": map[string]string{"handle": c, "name": c}}})
	_, _ = w.Write(b)
}

// freeShippingThreshold is the cart total that ships free (minor units, 0:
// none): the merchant's figure in Discounts on the storefront, else the
// lowest free-shipping point of the rates to the store's own country.
func (st *state) freeShippingThreshold() int64 {
	if !st.featureOn(features.DiscountsStorefront) {
		return 0
	}
	if n := st.features().Int(features.DiscountsStorefront, "free_shipping_threshold"); n > 0 {
		return n
	}
	var n *int64
	err := st.tx.QueryRow(st.ctx, `SELECT min(CASE WHEN r.free_over IS NOT NULL THEN r.free_over WHEN r.type = 'price_based' AND r.price = 0 THEN coalesce(r.min_value, 0) END)
		FROM shipping_rates r JOIN shipping_zones z ON z.store_id = r.store_id AND z.id = r.zone_id
		WHERE z.countries @> jsonb_build_array(jsonb_build_object('code', $1::text))`, st.sc.Country).Scan(&n)
	if err != nil {
		st.logErr("free shipping threshold", err)
		return 0
	}
	if n == nil {
		return 0
	}
	return *n
}

// prepWishlist is /wishlist (store feature "wishlist"): the signed-in
// customer's saved products, or a guest's from ?ids= (the theme's script
// asks for its browser list that way).
func (r *Renderer) prepWishlist(st *state, w http.ResponseWriter) (int, error) {
	if !st.featureOn(features.Wishlist) {
		return r.prep404(st, w)
	}
	var ids []uuid.UUID
	signedIn := false
	if c, err := st.req.Cookie(customers.SessionCookie); err == nil && r.customers != nil {
		if sess, err := r.customers.SessionFor(st.ctx, c.Value); err == nil {
			signedIn = true
			rows, err := st.tx.Query(st.ctx, `SELECT product_id FROM wishlist_items WHERE customer_id = $1 ORDER BY created_at DESC LIMIT 500`, sess.CustomerID)
			if err != nil {
				return 0, err
			}
			ids, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil {
				return 0, err
			}
		}
	}
	if !signedIn {
		for _, raw := range strings.Split(st.query("ids"), ",") {
			if id, err := uuid.Parse(strings.TrimSpace(raw)); err == nil && len(ids) < 100 {
				ids = append(ids, id)
			}
		}
	}
	products := []any{}
	if len(ids) > 0 {
		ps, err := st.l.productsByIDs(ids)
		if err != nil {
			return 0, err
		}
		// productsByIDs keeps only published ones; keep the saved order.
		byID := map[string]any{}
		for _, p := range ps {
			byID[p.Str("id")] = p
		}
		for _, id := range ids {
			if p, ok := byID[id.String()]; ok {
				products = append(products, p)
			}
		}
	}
	st.globals["wishlist"] = map[string]any{"products": products, "count": len(products), "signed_in": signedIn,
		"guest": st.features().Bool(features.Wishlist, "guest_wishlist"), "api_url": "/apps/wishlist"}
	st.globals["page_title"] = st.translate("templates.wishlist.title", "Wishlist")
	return 0, nil
}

// Analytics adds the storefront tracker, cookie banner and pixels to
// content_for_header (internal/analytics, specs 26).
type Analytics interface {
	HeadTags(ctx context.Context, tx db.TenantTx, pageType string, event map[string]any, lang string) template.HTML
}

// SetAnalytics connects analytics.
func (r *Renderer) SetAnalytics(a Analytics) { r.analytics = a }

// analyticsTags: the page's own facts for the standard events.
func (st *state) analyticsTags() string {
	if st.r.analytics == nil || st.design {
		return ""
	}
	ev := map[string]any{"currency": st.sc.Currency}
	if p, ok := st.globals["product"].(*Obj); ok && st.pageType == "product" {
		ev["product_id"] = p.Str("id")
		if v, ok := p.Get("selected_or_first_available_variant").(*Obj); ok {
			ev["variant_id"] = v.Str("id")
			ev["value"] = toInt(v.Get("price"))
		}
	}
	if c, ok := st.globals["collection"].(*Obj); ok && st.pageType == "collection" {
		ev["collection_id"] = c.Str("id")
	}
	if st.pageType == "search" {
		ev["query"] = st.query("q")
	}
	return string(st.r.analytics.HeadTags(st.ctx, st.tx, st.pageType, ev, st.lang))
}

// verificationTags: search engine and platform ownership tags (Online
// Store > Preferences), on the home page as their checkers expect.
func (st *state) verificationTags() string {
	tags := st.prefs().VerificationTags
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		if name, ok := content.VerificationProviders[k]; ok {
			b.WriteString(`<meta name="` + esc(name) + `" content="` + esc(tags[k]) + `">`)
		}
	}
	return b.String()
}

// Loyalty is the rewards program on the storefront (specs-v2/50): the
// Liquid objects loyalty and customer.loyalty, and the rewards button.
type Loyalty interface {
	Liquid(ctx context.Context, tx db.TenantTx, customerID *uuid.UUID, lang string) (global, customer map[string]any, head string)
}

// SetLoyalty connects the rewards program.
func (r *Renderer) SetLoyalty(l Loyalty) { r.loyalty = l }

func (st *state) loyaltyGlobals(g map[string]any) {
	if st.r.loyalty == nil {
		return
	}
	global, cust, head := st.r.loyalty.Liquid(st.ctx, st.tx, st.customerID, st.lang)
	if global == nil {
		return
	}
	g["loyalty"] = global
	st.loyaltyHead = head
	if c, ok := g["customer"].(*Obj); ok && c != nil && cust != nil {
		c.fields["loyalty"] = cust
	}
}
