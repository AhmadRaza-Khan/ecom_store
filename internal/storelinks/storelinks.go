// Package storelinks builds every customer-facing link to a store: in
// emails, WhatsApp messages, feeds, the Storefront API, checkout and
// payment returns (specs-v2/00 §4). No other package writes "/products/"
// or "/orders/" by hand.
//
// A link is one of two kinds:
//
//   - shop pages (home, products, collections, pages, blogs, cart, search)
//     are the store's frontend: today the Liquid theme, later possibly a
//     merchant's own headless site (specs-v2/69);
//   - hosted pages (checkout, order status, invoices, payment returns, the
//     buyer account, review and gift card pages, Sooquna's tracked links
//     and feeds) are always served by Sooquna.
//
// Both kinds start at the store's primary domain: the merchant's own domain
// once it's connected and primary, else the platform address
// ({handle}.sooquna.store). A headless frontend changes only For: shop links
// then use its address, hosted links stay on Sooquna.
package storelinks

import (
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/tenancy"
)

// Links builds one store's absolute links.
type Links struct {
	shop, hosted string
}

// For is a store's links, at its primary domain (sc.PrimaryHost). base is
// its platform address (store.StorefrontURL, e.g. https://noor.sooquna.store),
// used until the store has a primary domain; its port, if any (local
// development), carries over.
func For(sc tenancy.StoreContext, base string) Links {
	base = strings.TrimRight(base, "/")
	if sc.PrimaryHost != "" {
		u := "https://" + strings.ToLower(sc.PrimaryHost)
		if p, err := url.Parse(base); err == nil && p.Port() != "" {
			u += ":" + p.Port()
		}
		base = u
	}
	return Links{shop: base, hosted: base}
}

// Platform is a store's links at its platform address, which never changes
// and redirects to the primary domain: for links fixed when they're
// approved (WhatsApp template buttons), so changing domains can't break them.
func Platform(base string) Links {
	base = strings.TrimRight(base, "/")
	return Links{shop: base, hosted: base}
}

// Shop is the frontend's address (no trailing slash).
func (l Links) Shop() string { return l.shop }

// Hosted is Sooquna's address for the store (no trailing slash).
func (l Links) Hosted() string { return l.hosted }

// ShopURL and HostedURL join a path ("/…") to a base.
func (l Links) ShopURL(path string) string   { return join(l.shop, path) }
func (l Links) HostedURL(path string) string { return join(l.hosted, path) }

// Shop pages.

func (l Links) Home() string                 { return l.shop + "/" }
func (l Links) Product(handle string) string { return join(l.shop, ProductPath(handle)) }
func (l Links) Variant(handle string, id uuid.UUID) string {
	return join(l.shop, VariantPath(handle, id))
}
func (l Links) Collection(handle string) string     { return join(l.shop, CollectionPath(handle)) }
func (l Links) Page(handle string) string           { return join(l.shop, PagePath(handle)) }
func (l Links) Article(blog, article string) string { return join(l.shop, ArticlePath(blog, article)) }
func (l Links) Cart() string                        { return join(l.shop, CartPath) }

// Hosted pages.

func (l Links) OrderStatus(token string) string { return join(l.hosted, OrderStatusPath(token)) }
func (l Links) Invoice(checkoutToken string, invoiceID uuid.UUID) string {
	return join(l.hosted, "/checkouts/"+url.PathEscape(checkoutToken)+"/invoices/"+invoiceID.String())
}

// CartCheckout takes the cart token as is (it's URL-safe), so the Storefront
// API's "{cart_token}" placeholder survives.
func (l Links) CartCheckout(cartToken string) string {
	return join(l.hosted, "/cart/c/"+cartToken)
}
func (l Links) Checkout() string { return join(l.hosted, "/checkout") }
func (l Links) PaymentReturn(provider string) string {
	return join(l.hosted, "/payments/"+url.PathEscape(provider)+"/return")
}
func (l Links) CheckoutRecovery(token string) string {
	return join(l.hosted, "/checkouts/"+token)
}
func (l Links) AccountActivate(token string) string {
	return join(l.hosted, "/account/activate?token="+url.QueryEscape(token))
}
func (l Links) AccountReset(token string) string {
	return join(l.hosted, "/account/reset?token="+url.QueryEscape(token))
}
func (l Links) Review(token string) string {
	return join(l.hosted, "/account/review?token="+url.QueryEscape(token))
}

// DraftInvoice is a draft order's payment link (the buyer pays online).
func (l Links) DraftInvoice(token string) string {
	return join(l.hosted, "/invoices/"+url.PathEscape(token))
}
func (l Links) Account() string       { return join(l.hosted, "/account") }
func (l Links) GiftCardCheck() string { return join(l.hosted, "/gift_cards/check") }
func (l Links) Feed(token, ext string) string {
	return join(l.hosted, "/.sooquna/feeds/"+token+"."+ext)
}
func (l Links) Tracked(path string) string {
	return join(l.hosted, "/.sooquna/m/"+strings.TrimPrefix(path, "/"))
}

// Paths: the store's URL shapes, for links relative to the current site
// (the theme's own pages, cart JSON, sitemaps).

const CartPath = "/cart"

func ProductPath(handle string) string { return "/products/" + handle }
func VariantPath(handle string, id uuid.UUID) string {
	return ProductPath(handle) + "?variant=" + id.String()
}
func CollectionPath(handle string) string     { return "/collections/" + handle }
func PagePath(handle string) string           { return "/pages/" + handle }
func BlogPath(handle string) string           { return "/blogs/" + handle }
func ArticlePath(blog, article string) string { return BlogPath(blog) + "/" + article }
func OrderStatusPath(token string) string     { return "/orders/" + token }

// DownloadPath is a digital file an order bought, under its status page.
func DownloadPath(token string, id uuid.UUID) string {
	return OrderStatusPath(token) + "/downloads/" + id.String()
}

func join(base, path string) string {
	if path == "" {
		return base
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return base + path
}
