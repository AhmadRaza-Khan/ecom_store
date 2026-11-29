// Package marketplaces connects a store to the merchant's own seller
// accounts on marketplaces (specs-v2/62): Amazon (.ae, .sa) through the
// Selling Partner API now, noon once its partner API is open to us. One
// catalog and one stock pool: listed variants keep their stock and price
// in sync, and marketplace orders come in as store orders, are fulfilled
// here, and are confirmed back with tracking.
package marketplaces

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sooquna/sooquna/internal/platform/address"
)

// Creds are a connection's credentials (decrypted).
type Creds map[string]string

// Marketplace is one storefront of a channel (amazon.ae).
type Marketplace struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Country  string `json:"country"`
	Currency string `json:"currency"`
	Language string `json:"language"` // the listing language tag
	URL      string `json:"url"`      // the seller portal
}

// Field is a credential the merchant enters.
type Field struct {
	Key      string `json:"key"`
	Secret   bool   `json:"secret"`
	Required bool   `json:"required"`
}

// Info describes a channel for the admin.
type Info struct {
	Channel      string        `json:"channel"`
	Name         string        `json:"name"`
	Available    bool          `json:"available"`
	Unavailable  string        `json:"unavailable,omitempty"` // why not
	Marketplaces []Marketplace `json:"marketplaces"`
	Fields       []Field       `json:"fields"`
	DocsURL      string        `json:"docs_url"`
	SignupURL    string        `json:"signup_url"`
	OAuth        bool          `json:"oauth"` // Sooquna's app can authorize it
}

// ListingPush creates (or replaces) a listing.
type ListingPush struct {
	MarketplaceID string
	SKU           string
	// Offer-only on an existing catalog product (ASIN), or a full listing
	// of a new product (ProductType and Attributes).
	MatchedID   string
	ProductType string
	Title       string
	Brand       string
	Description string
	Barcode     string
	ImageURL    string
	Attributes  map[string]json.RawMessage // mapped and per-product attributes
	Offer       Offer
}

// Offer is the sales terms: price (marketplace currency, minor units) and
// quantity.
type Offer struct {
	MarketplaceID string
	SKU           string
	ProductType   string
	Currency      string
	Price         int64
	Quantity      int
	SkipQuantity  bool // fulfilled by the marketplace: its stock, not ours
}

// ListingResult is what the marketplace said.
type ListingResult struct {
	ExternalID  string  // ASIN
	ProductType string  // as listed
	Status      string  // pending | active | error | inactive
	Issues      []Issue // validation problems
}

type Issue struct {
	Code       string   `json:"code"`
	Message    string   `json:"message"`
	Severity   string   `json:"severity"` // ERROR | WARNING | INFO
	Attributes []string `json:"attributes,omitempty"`
}

// Match is a catalog product found by barcode.
type Match struct {
	ExternalID  string
	ProductType string
	Title       string
}

// MarketOrder is an order as the marketplace reports it. Amounts are the
// marketplace currency's minor units.
type MarketOrder struct {
	ID            string
	MarketplaceID string
	Status        string // pending | unshipped | partially_shipped | shipped | cancelled | unfulfillable
	FulfilledBy   string // merchant | marketplace
	CreatedAt     time.Time
	Currency      string
	GrandTotal    int64
	BuyerName     string
	BuyerEmail    string
	Address       *address.Address
	Items         []MarketItem
	Raw           json.RawMessage
}

type MarketItem struct {
	OrderItemID string
	SKU         string
	ExternalID  string
	Title       string
	Quantity    int64
	ItemTotal   int64 // the items' price (quantity included), tax included as sold
	Shipping    int64
	Discount    int64
}

// Shipment confirms a fulfilment to the marketplace.
type Shipment struct {
	OrderID       string
	MarketplaceID string
	PackageRef    string
	Carrier       string
	Tracking      string
	ShippedAt     time.Time
	Items         []ShipmentItem
}

type ShipmentItem struct {
	OrderItemID string
	Quantity    int64
}

// ProductType is a marketplace category.
type ProductType struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

// Attribute is one a product type asks for.
type Attribute struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Required bool   `json:"required"`
}

// Connector is one marketplace's API.
type Connector interface {
	Info() Info
	// Check validates the credentials and returns the marketplaces the
	// account sells on.
	Check(ctx context.Context, c Creds, test bool) ([]string, error)
	Match(ctx context.Context, c Creds, test bool, marketplaceID, barcode string) (Match, bool, error)
	PutListing(ctx context.Context, c Creds, test bool, l ListingPush) (ListingResult, error)
	PatchOffer(ctx context.Context, c Creds, test bool, o Offer) (ListingResult, error)
	DeleteListing(ctx context.Context, c Creds, test bool, marketplaceID, sku string) error
	ListingStatus(ctx context.Context, c Creds, test bool, marketplaceID, sku string) (ListingResult, error)
	PullOrders(ctx context.Context, c Creds, test bool, marketplaceIDs []string, since time.Time) ([]MarketOrder, error)
	ConfirmShipment(ctx context.Context, c Creds, test bool, s Shipment) error
	// OrderFees: the marketplace's fees on an order once settled (ok false:
	// not yet).
	OrderFees(ctx context.Context, c Creds, test bool, orderID string) (fees int64, currency string, ok bool, err error)
	ProductTypes(ctx context.Context, c Creds, test bool, marketplaceID, keywords string) ([]ProductType, error)
	Requirements(ctx context.Context, c Creds, test bool, marketplaceID, productType string) ([]Attribute, error)
}

// ChannelError is a marketplace's refusal, in its words.
type ChannelError struct {
	Channel string
	Status  int
	Code    string
	Message string
}

func (e *ChannelError) Error() string { return e.Channel + ": " + e.Code + ": " + e.Message }

// Retryable: throttled or the marketplace was down.
func (e *ChannelError) Retryable() bool { return e.Status == 429 || e.Status >= 500 }

// Auth: the credentials no longer work (revoked, expired).
func (e *ChannelError) Auth() bool {
	return e.Status == 401 || e.Status == 403 || e.Code == "invalid_grant"
}

// ErrNotAvailable: the channel can't be connected yet.
var ErrNotAvailable = errors.New("marketplaces: channel not available")

// noon (https://noon.partners): its API platform is open to sellers that
// noon onboards (FBPI and the commercial APIs), with documentation shared
// during onboarding. Until Sooquna is onboarded as an integration partner
// the channel shows, explains how to get access, and can't be connected.
type Noon struct{}

func (Noon) Info() Info {
	return Info{Channel: ChannelNoon, Name: "noon", Available: false, Unavailable: "partnership",
		Marketplaces: []Marketplace{{ID: "noon-ae", Name: "noon.com (UAE)", Country: "AE", Currency: "AED"},
			{ID: "noon-sa", Name: "noon.com (KSA)", Country: "SA", Currency: "SAR"}, {ID: "noon-eg", Name: "noon.com (Egypt)", Country: "EG", Currency: "EGP"}},
		DocsURL: "https://helpcenter.noon.partners/en/category/global-selling/noon-api-platform", SignupURL: "https://noon.partners"}
}
func (Noon) Check(context.Context, Creds, bool) ([]string, error) { return nil, ErrNotAvailable }
func (Noon) Match(context.Context, Creds, bool, string, string) (Match, bool, error) {
	return Match{}, false, ErrNotAvailable
}
func (Noon) PutListing(context.Context, Creds, bool, ListingPush) (ListingResult, error) {
	return ListingResult{}, ErrNotAvailable
}
func (Noon) PatchOffer(context.Context, Creds, bool, Offer) (ListingResult, error) {
	return ListingResult{}, ErrNotAvailable
}
func (Noon) DeleteListing(context.Context, Creds, bool, string, string) error { return ErrNotAvailable }
func (Noon) ListingStatus(context.Context, Creds, bool, string, string) (ListingResult, error) {
	return ListingResult{}, ErrNotAvailable
}
func (Noon) PullOrders(context.Context, Creds, bool, []string, time.Time) ([]MarketOrder, error) {
	return nil, ErrNotAvailable
}
func (Noon) ConfirmShipment(context.Context, Creds, bool, Shipment) error { return ErrNotAvailable }
func (Noon) OrderFees(context.Context, Creds, bool, string) (int64, string, bool, error) {
	return 0, "", false, ErrNotAvailable
}
func (Noon) ProductTypes(context.Context, Creds, bool, string, string) ([]ProductType, error) {
	return nil, ErrNotAvailable
}
func (Noon) Requirements(context.Context, Creds, bool, string, string) ([]Attribute, error) {
	return nil, ErrNotAvailable
}

const (
	ChannelAmazon = "amazon"
	ChannelNoon   = "noon"
)
