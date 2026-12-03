// Package features is the store-features framework (specs 39): built-in
// capabilities a merchant switches on in admin instead of installing apps,
// customises in the theme editor, and the storefront renders only when on.
//
// Layer 1 (enable): the Registry below + store_features rows.
// Layer 2 (customise): theme sections, blocks and settings groups name their
// capability ("capability": "wishlist"); the editor hides them while it's off.
// Layer 3 (render): the renderer skips anything whose capability is off, so
// a disabled feature leaves no markup and loads no script.
package features

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// Category groups capabilities on the admin screen.
type Category string

const (
	Shopping   Category = "shopping"   // finding and choosing products
	Conversion Category = "conversion" // turning visits into orders
	Orders     Category = "orders"     // after the purchase
	Engagement Category = "engagement" // bringing customers back
)

// FieldType is a config field's kind; the admin renders a control per type.
type FieldType string

const (
	Bool   FieldType = "bool"
	Int    FieldType = "int"
	Money  FieldType = "money" // minor units of the store currency
	Select FieldType = "select"
	Text   FieldType = "text"
	List   FieldType = "list" // of short strings
)

// Field is one of a capability's own options (not theme styling, which
// lives in the theme editor).
type Field struct {
	Key     string    `json:"key"`
	Type    FieldType `json:"type"`
	Default any       `json:"default"`
	Min     int64     `json:"min,omitempty"`
	Max     int64     `json:"max,omitempty"`
	Options []string  `json:"options,omitempty"` // select
}

// Capability is one built-in feature. Names and descriptions are translated
// in the admin (features.<key>.name / .description).
type Capability struct {
	Key      string   `json:"key"`
	Category Category `json:"category"`
	Tier     int      `json:"tier"` // 1: core, 2: fast-follow
	// DefaultEnabled applies until the merchant changes it. An optional
	// feature on by default also comes pre-installed (specs-v2/43).
	DefaultEnabled bool `json:"default_enabled"`
	// BuiltIn: part of every store (Online store › Features), never an app
	// to install or uninstall. The others are Sooquna apps: they show under
	// Apps once installed from the App Store.
	BuiltIn  bool     `json:"built_in"`
	Requires []string `json:"requires"`
	// PlanFeature, when set, must be on in the store's plan.
	PlanFeature string `json:"plan_feature,omitempty"`
	// Theme: the theme editor has settings or blocks for it ("Customise").
	Theme bool `json:"theme"`
	// Admin: the admin page that manages its data (reviews, gift cards…).
	Admin  string  `json:"admin,omitempty"`
	Fields []Field `json:"fields"`
}

func (c Capability) field(key string) (Field, bool) {
	for _, f := range c.Fields {
		if f.Key == key {
			return f, true
		}
	}
	return Field{}, false
}

// Keys of the capabilities other modules check.
const (
	Wishlist            = "wishlist"
	ProductSearch       = "product_search"
	VariantsDisplay     = "variants_display"
	Reviews             = "reviews"
	RelatedProducts     = "related_products"
	BackInStock         = "back_in_stock"
	AbandonedCart       = "abandoned_cart"
	DiscountsStorefront = "discounts_storefront"
	CODConfirmation     = "cod_confirmation"
	WhatsAppShare       = "whatsapp_share"
	OrderNotifications  = "order_notifications"
	ProductBadges       = "product_badges"
	AnnouncementBar     = "announcement_bar"
	NewsletterCapture   = "newsletter_capture"
	StockStatus         = "stock_status"
	SizeGuide           = "size_guide"
	OrderTracking       = "order_tracking"
	ReturnsRequests     = "returns_requests"
	Reorder             = "reorder"
	GiftCards           = "gift_cards"
	GiftMessage         = "gift_message"
	QuickView           = "quick_view"
	ImageZoom           = "image_zoom"
	WhatsAppInbox       = "whatsapp_inbox"
	WhatsAppCatalog     = "whatsapp_catalog"
	WhatsAppBroadcasts  = "whatsapp_broadcasts"
	PostPurchaseOffers  = "post_purchase_offers"
	Preorders           = "preorders"
)

// Registry is every capability, in the admin's order. Defaults follow what
// a Gulf store needs on day one (COD confirmation on, opt-in data features off).
var Registry = []Capability{
	// ---- tier 1 ----
	{Key: Wishlist, Category: Shopping, Tier: 1, Theme: true, Admin: "/storefront/features/wishlist", Fields: []Field{
		{Key: "guest_wishlist", Type: Bool, Default: true}, // saved in the browser, merged on sign-in
		{Key: "max_items", Type: Int, Default: int64(100), Min: 10, Max: 500},
	}},
	{Key: ProductSearch, Category: Shopping, Tier: 1, DefaultEnabled: true, BuiltIn: true, Theme: true, Admin: "/storefront/search"},
	{Key: VariantsDisplay, Category: Shopping, Tier: 1, DefaultEnabled: true, BuiltIn: true, Theme: true},
	{Key: Reviews, Category: Conversion, Tier: 1, Theme: true, Admin: "/reviews", Fields: []Field{
		{Key: "auto_publish", Type: Select, Default: "four_plus", Options: []string{"off", "four_plus", "four_plus_verified", "all"}},
		{Key: "verified_only", Type: Bool, Default: false},
		{Key: "request_email", Type: Bool, Default: true},
		{Key: "request_delay_days", Type: Int, Default: int64(7), Min: 1, Max: 60},
		// specs-v2/48: photos and videos (shown once approved), a review of
		// the store itself, how names show, a thank-you code for photo reviews.
		{Key: "photos", Type: Bool, Default: true},
		{Key: "store_reviews", Type: Bool, Default: false},
		{Key: "author_display", Type: Select, Default: "first_initial", Options: []string{"full", "first_initial"}},
		{Key: "photo_reward_percent", Type: Int, Default: int64(0), Min: 0, Max: 50},
	}},
	{Key: RelatedProducts, Category: Shopping, Tier: 1, DefaultEnabled: true, Theme: true, Fields: []Field{
		{Key: "recently_viewed", Type: Bool, Default: true},
	}},
	{Key: BackInStock, Category: Conversion, Tier: 1, Theme: true, Admin: "/storefront/features/back_in_stock", Fields: []Field{
		{Key: "whatsapp", Type: Bool, Default: true}, // when the store has WhatsApp connected
		{Key: "min_quantity", Type: Int, Default: int64(1), Min: 1, Max: 1000},
		// Alerts per unit back in stock (2 units × 3 = 6 people), oldest first.
		{Key: "batch_multiplier", Type: Int, Default: int64(3), Min: 1, Max: 100},
		// The next batch, while stock remains, after this long.
		{Key: "rebatch_hours", Type: Int, Default: int64(24), Min: 1, Max: 168},
	}},
	{Key: AbandonedCart, Category: Conversion, Tier: 1, DefaultEnabled: true, Admin: "/orders/recovered", Fields: []Field{
		{Key: "audience", Type: Select, Default: "all", Options: []string{"all", "subscribed"}},
		{Key: "step1_hours", Type: Int, Default: int64(1), Min: 1, Max: 168},
		{Key: "step2_hours", Type: Int, Default: int64(24), Min: 0, Max: 336}, // 0: off
		{Key: "step3_hours", Type: Int, Default: int64(72), Min: 0, Max: 720},
		{Key: "discount_percent", Type: Int, Default: int64(0), Min: 0, Max: 90}, // 0: no code
		{Key: "discount_step", Type: Int, Default: int64(2), Min: 1, Max: 3},
		{Key: "whatsapp", Type: Bool, Default: false},
	}},
	{Key: DiscountsStorefront, Category: Conversion, Tier: 1, DefaultEnabled: true, BuiltIn: true, Theme: true, Admin: "/discounts", Fields: []Field{
		{Key: "free_shipping_threshold", Type: Money, Default: int64(0), Min: 0, Max: 100_000_000}, // 0: from shipping rates
	}},
	{Key: CODConfirmation, Category: Orders, Tier: 1, DefaultEnabled: true, Fields: []Field{
		{Key: "hold_fulfillment", Type: Bool, Default: true},
		{Key: "whatsapp", Type: Bool, Default: true},
		{Key: "reminder_hours", Type: Int, Default: int64(12), Min: 0, Max: 72},
		{Key: "auto_cancel_hours", Type: Int, Default: int64(0), Min: 0, Max: 336}, // 0: never
	}},
	{Key: WhatsAppShare, Category: Engagement, Tier: 1, DefaultEnabled: true, Theme: true},
	{Key: OrderNotifications, Category: Orders, Tier: 1, DefaultEnabled: true, BuiltIn: true, Admin: "/settings/notifications"},
	// ---- tier 2 ----
	{Key: ProductBadges, Category: Conversion, Tier: 2, DefaultEnabled: true, Theme: true, Fields: []Field{
		{Key: "bestseller_count", Type: Int, Default: int64(10), Min: 1, Max: 100},
		{Key: "bestseller_days", Type: Int, Default: int64(30), Min: 7, Max: 365},
	}},
	{Key: AnnouncementBar, Category: Engagement, Tier: 2, DefaultEnabled: true, Theme: true},
	{Key: NewsletterCapture, Category: Engagement, Tier: 2, DefaultEnabled: true, Theme: true, Admin: "/customers/segments"},
	{Key: StockStatus, Category: Conversion, Tier: 2, DefaultEnabled: true, BuiltIn: true, Theme: true},
	{Key: SizeGuide, Category: Shopping, Tier: 2, Theme: true},
	{Key: OrderTracking, Category: Orders, Tier: 2, DefaultEnabled: true, BuiltIn: true},
	{Key: ReturnsRequests, Category: Orders, Tier: 2, Admin: "/orders/returns", Fields: []Field{
		{Key: "window_days", Type: Int, Default: int64(14), Min: 1, Max: 365},
		{Key: "reasons", Type: List, Default: []string{"size_too_small", "size_too_large", "not_as_described", "damaged", "wrong_item", "changed_mind", "other"}},
		{Key: "exchanges", Type: Bool, Default: true},
	}},
	{Key: Reorder, Category: Orders, Tier: 2, DefaultEnabled: true},
	{Key: GiftCards, Category: Conversion, Tier: 2, PlanFeature: "gift_cards", Admin: "/gift_cards", Fields: []Field{
		{Key: "expiry_months", Type: Int, Default: int64(0), Min: 0, Max: 120}, // 0: never
	}},
	{Key: GiftMessage, Category: Orders, Tier: 2, Fields: []Field{
		{Key: "max_length", Type: Int, Default: int64(250), Min: 20, Max: 1000},
	}},
	{Key: QuickView, Category: Shopping, Tier: 2, DefaultEnabled: true, Theme: true},
	{Key: ImageZoom, Category: Shopping, Tier: 2, DefaultEnabled: true, Theme: true},
	// ---- V2 ----
	// The shared WhatsApp inbox (specs-v2/58): customers' messages to the
	// store's WhatsApp number, answered by staff. Off until the merchant
	// turns it on; needs the number connected (Settings › Notifications).
	{Key: WhatsAppInbox, Category: Engagement, Tier: 2, Admin: "/inbox"},
	// WhatsApp catalog (specs-v2/58 e): products synced to the store's Meta
	// catalog to share in chats; carts sent back become draft orders.
	{Key: WhatsAppCatalog, Category: Engagement, Tier: 2, Admin: "/settings/notifications"},
	// WhatsApp broadcasts (specs-v2/58 g): marketing messages to customers
	// who agreed, as the store's own approved templates.
	{Key: WhatsAppBroadcasts, Category: Engagement, Tier: 2, Admin: "/marketing/whatsapp"},
	// Post-purchase offers (specs-v2/61): one offer after the order is
	// placed, added to the same order in one click. offer_minutes is how
	// long it shows, and so how long the order confirmation waits at most.
	// Pre-orders (specs-v2/52): sold-out variants set up for pre-order sell on
	// their plan. separate_checkout keeps them out of carts with items in
	// stock; reminder_days spaces the balance reminders (3 at most).
	{Key: Preorders, Category: Orders, Tier: 2, Fields: []Field{
		{Key: "separate_checkout", Type: Bool, Default: false},
		{Key: "reminder_days", Type: Int, Default: int64(3), Min: 1, Max: 14},
	}},
	{Key: PostPurchaseOffers, Category: Conversion, Tier: 2, Admin: "/marketing/offers", Fields: []Field{
		{Key: "offer_minutes", Type: Int, Default: int64(15), Min: 5, Max: 15},
	}},
}

// Lookup finds a capability by key.
func Lookup(key string) (Capability, bool) {
	i := slices.IndexFunc(Registry, func(c Capability) bool { return c.Key == key })
	if i < 0 {
		return Capability{}, false
	}
	return Registry[i], true
}

// Defaults are a capability's options before the merchant changes any.
func (c Capability) Defaults() map[string]any {
	out := make(map[string]any, len(c.Fields))
	for _, f := range c.Fields {
		out[f.Key] = f.Default
	}
	return out
}

// Normalize checks submitted options against the fields and fills the
// rest from what's stored, then the defaults. Unknown keys are refused.
func (c Capability) Normalize(stored, in map[string]any) (map[string]any, error) {
	out := c.Defaults()
	for k, v := range stored {
		if _, ok := c.field(k); ok {
			out[k] = v
		}
	}
	for k, v := range in {
		f, ok := c.field(k)
		if !ok {
			return nil, fmt.Errorf("%s: unknown option", k)
		}
		nv, err := f.coerce(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = nv
	}
	// Stored values may predate a field change; coerce everything.
	for _, f := range c.Fields {
		nv, err := f.coerce(out[f.Key])
		if err != nil {
			nv = f.Default
		}
		out[f.Key] = nv
	}
	return out, nil
}

func (f Field) coerce(v any) (any, error) {
	switch f.Type {
	case Bool:
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("must be true or false")
		}
		return b, nil
	case Int, Money:
		var n int64
		switch x := v.(type) {
		case float64:
			if x != math.Trunc(x) {
				return nil, fmt.Errorf("must be a whole number")
			}
			n = int64(x)
		case int64:
			n = x
		case int:
			n = int64(x)
		default:
			return nil, fmt.Errorf("must be a number")
		}
		if n < f.Min || (f.Max > 0 && n > f.Max) {
			return nil, fmt.Errorf("must be between %d and %d", f.Min, f.Max)
		}
		return n, nil
	case Select:
		s, ok := v.(string)
		if !ok || !slices.Contains(f.Options, s) {
			return nil, fmt.Errorf("must be one of %s", strings.Join(f.Options, ", "))
		}
		return s, nil
	case Text:
		s, ok := v.(string)
		if !ok || len(s) > 500 {
			return nil, fmt.Errorf("must be text up to 500 characters")
		}
		return strings.TrimSpace(s), nil
	case List:
		var raw []any
		switch x := v.(type) {
		case []any:
			raw = x
		case []string:
			for _, s := range x {
				raw = append(raw, s)
			}
		default:
			return nil, fmt.Errorf("must be a list")
		}
		if len(raw) > 30 {
			return nil, fmt.Errorf("at most 30 entries")
		}
		out := make([]string, 0, len(raw))
		for _, e := range raw {
			s, ok := e.(string)
			s = strings.TrimSpace(s)
			if !ok || s == "" || len(s) > 80 {
				return nil, fmt.Errorf("entries must be short text")
			}
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("unsupported option")
}
