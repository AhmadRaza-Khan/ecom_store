package checkout

// Checkout UI extensions (specs-v2/43 §5): apps' JavaScript that runs in a
// Web Worker on checkout, thank-you and order status pages and draws only
// Sooquna's components at a target. The page carries the extensions and a
// snapshot of the checkout for them (no card details, no contact details,
// no DOM); static/apps.js runs them. The same script feeds checkout events
// to the store's pixels in the customer events sandbox (module 26).

import (
	"context"
	"html/template"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// Checkout UI extension targets.
const (
	TargetContactBefore        = "checkout.contact.before"
	TargetShippingOptionsAfter = "checkout.shipping_options.after"
	TargetSummary              = "checkout.summary"
	TargetThankYou             = "thank_you"
	TargetOrderStatus          = "order_status"
)

// UITargets are where checkout UI extensions render.
var UITargets = []string{TargetContactBefore, TargetShippingOptionsAfter, TargetSummary, TargetThankYou, TargetOrderStatus}

// checkoutTargets are the targets on the checkout page itself.
var checkoutTargets = []string{TargetContactBefore, TargetShippingOptionsAfter, TargetSummary}

// UIExtension is an extension the page runs.
type UIExtension struct {
	App      string         `json:"app"` // the app's handle
	AppName  string         `json:"app_name"`
	Handle   string         `json:"handle"`
	Name     string         `json:"name"`
	Target   string         `json:"target"`
	Src      string         `json:"src"` // /cdn/apps/{version}/checkout/{handle}.js
	Settings map[string]any `json:"settings"`
	Network  bool           `json:"network"` // may call the app's backend
}

// UIExtensions lists the store's checkout UI extensions that are on, at
// the targets given (apps).
type UIExtensions interface {
	UIExtensions(ctx context.Context, tx db.TenantTx, targets []string) ([]UIExtension, error)
}

// SetUIExtensions turns apps' checkout UI extensions on (nil: none).
func (s *Service) SetUIExtensions(u UIExtensions) { s.ui = u }

// PixelConfig is what checkout pages need to feed the store's pixels: the
// sandbox's key and the store's consent mode (never | regions | always).
type PixelConfig struct {
	Key     string `json:"key"`
	Consent string `json:"consent"`
}

// Pixels gives the pixel sandbox's key of a store with custom or app
// pixels ("" when it has none) and its consent mode (analytics).
type Pixels interface {
	CheckoutPixels(ctx context.Context, tx db.TenantTx) (key, consent string, err error)
}

// SetPixels connects the customer events sandbox.
func (s *Service) SetPixels(p Pixels) { s.pixels = p }

// PixelEvent is a standard customer event a checkout page publishes.
type PixelEvent struct {
	Name string         `json:"name"`
	Data map[string]any `json:"data"`
}

// AppsPage is a page's extensions and pixels (rendered as JSON for apps.js).
type AppsPage struct {
	Extensions []UIExtension  `json:"extensions"`
	Data       map[string]any `json:"data"`
	// Checkout or Order: the page's token, for actions and app fetches.
	Checkout string       `json:"checkout,omitempty"`
	Order    string       `json:"order,omitempty"`
	Editable bool         `json:"editable"` // the checkout is open: attributes and items can change
	Pixels   *PixelConfig `json:"pixels,omitempty"`
	Events   []PixelEvent `json:"events,omitempty"`
}

// Slot is the element an extension target renders into (none when no
// extension uses it).
func (a *AppsPage) Slot(target string) template.HTML {
	if a == nil || !slices.ContainsFunc(a.Extensions, func(e UIExtension) bool { return e.Target == target }) {
		return ""
	}
	return template.HTML(`<div class="ext-slot" data-ext-target="` + template.HTMLEscapeString(target) + `"></div>`) //nolint:gosec // target is escaped
}

// Empty: nothing to run.
func (a *AppsPage) Empty() bool { return a == nil || (len(a.Extensions) == 0 && a.Pixels == nil) }

// appsPage loads the extensions at targets and the pixel sandbox.
func (s *Service) appsPage(ctx context.Context, tx db.TenantTx, targets []string) (*AppsPage, error) {
	a := &AppsPage{Extensions: []UIExtension{}}
	if s.ui != nil {
		list, err := s.ui.UIExtensions(ctx, tx, targets)
		if err != nil {
			return nil, err
		}
		a.Extensions = append(a.Extensions, list...)
	}
	if s.pixels != nil {
		key, consent, err := s.pixels.CheckoutPixels(ctx, tx)
		if err != nil {
			return nil, err
		}
		if key != "" {
			a.Pixels = &PixelConfig{Key: key, Consent: consent}
		}
	}
	if a.Empty() {
		return nil, nil
	}
	return a, nil
}

// OrderStatusApps is the order status page's extensions and pixels (the
// account pages render it): data is the order's snapshot.
func (s *Service) OrderStatusApps(ctx context.Context, tx db.TenantTx, orderToken string, data map[string]any) *AppsPage {
	a, err := s.appsPage(ctx, tx, []string{TargetOrderStatus})
	if err != nil {
		s.log.WarnContext(ctx, "checkout: apps", "error", err)
		return nil
	}
	if a == nil || len(a.Extensions) == 0 {
		return nil
	}
	a.Pixels = nil // the order status page publishes no checkout events
	a.Order, a.Data = orderToken, data
	return a
}

// extensionData is the checkout snapshot extensions get. Amounts are
// integers in minor units. No contact details or addresses beyond the
// region (an app that needs more asks its own backend with the order).
func extensionData(p *page) map[string]any {
	v := p.View
	lines := make([]map[string]any, 0, len(v.Pricing.Lines))
	for _, l := range v.Pricing.Lines {
		lines = append(lines, map[string]any{"id": l.Key, "quantity": l.Quantity, "title": l.ProductTitle, "variant_title": l.VariantTitle,
			"product_id": l.ProductID, "variant_id": l.VariantID, "sku": l.SKU, "image": l.Image, "unit_price": l.UnitPrice,
			"total": l.FinalLinePrice, "properties": l.Properties, "requires_shipping": l.RequiresShipping})
	}
	var addr map[string]any
	if a := v.ShippingAddress; a != nil && v.DeliveryMethod == "shipping" {
		addr = map[string]any{"country_code": a.CountryCode, "province_code": a.ProvinceCode, "city": a.City, "zip": a.Zip}
	}
	var ship map[string]any
	if sc := v.Pricing.Shipping; sc != nil {
		ship = map[string]any{"handle": sc.Handle, "title": sc.Title, "price": sc.Final}
	}
	attrs := v.Attributes
	if attrs == nil {
		attrs = map[string]string{}
	}
	codes := v.DiscountCodes
	if codes == nil {
		codes = []string{}
	}
	out := map[string]any{
		"shop":   map[string]any{"handle": p.Store.Handle, "name": p.Store.Name},
		"locale": p.Lang,
		"checkout": map[string]any{"status": v.Status, "currency": v.Currency, "lines": lines, "item_count": v.Pricing.ItemCount,
			"subtotal": v.Pricing.Subtotal, "discount_total": v.Pricing.DiscountTotal, "shipping_total": v.Pricing.ShippingTotal,
			"tax": v.Pricing.Tax, "total": v.Pricing.Total, "discount_codes": codes, "delivery_method": v.DeliveryMethod,
			"shipping": ship, "delivery_address": addr, "attributes": attrs, "buyer": map[string]any{"signed_in": v.SignedIn},
			"requires_shipping": v.Pricing.RequiresShipping},
	}
	if v.OrderID != nil {
		out["order"] = map[string]any{"id": *v.OrderID, "name": p.OrderName}
	}
	return out
}

// checkoutEvents: the checkout page publishes checkout_started; the
// thank-you page, the first time, checkout_completed.
func checkoutEvent(name string, v View, orderID *uuid.UUID) PixelEvent {
	d := map[string]any{"value": v.Pricing.Total, "currency": v.Currency, "item_count": v.Pricing.ItemCount,
		"timestamp": time.Now().UTC().Format(time.RFC3339)}
	if orderID != nil {
		d["order_id"] = orderID.String()
	}
	return PixelEvent{Name: name, Data: d}
}
