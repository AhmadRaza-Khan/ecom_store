package render

import (
	"context"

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
		if _, ok := features.Lookup(k); !ok {
			return nil, false
		}
		return st.featureOn(k), true
	}
	return o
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
