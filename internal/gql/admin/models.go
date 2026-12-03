package admin

import (
	"time"

	"github.com/google/uuid"
)

//go:generate go run github.com/99designs/gqlgen generate --config gqlgen.yml

// The types with relations, loaded in batches (loaders.go); their ids and
// related objects are resolved (the other types are generated).

type Product struct {
	UUID            uuid.UUID
	Title           string
	Handle          string
	DescriptionHTML string
	Vendor          string
	ProductType     string
	Tags            []string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	PublishedAt     *time.Time
	status          string
	seoTitle        string
	seoDescription  string
}

type ProductVariant struct {
	UUID           uuid.UUID
	Title          string
	Sku            *string
	Barcode        *string
	Price          string
	CompareAtPrice *string
	Position       int
	Taxable        bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
	productID      uuid.UUID
	options        []string
	policy         string
	itemID         *uuid.UUID
	imageMediaID   *uuid.UUID
	currency       string
}

type InventoryItem struct {
	UUID     uuid.UUID
	Sku      *string
	Tracked  bool
	cost     *int64
	currency string
}

type InventoryLevel struct {
	itemID     uuid.UUID
	locationID uuid.UUID
	Available  int
	OnHand     int
	Committed  int
	Incoming   int
	UpdatedAt  time.Time
}

type Collection struct {
	UUID            uuid.UUID
	Title           string
	Handle          string
	DescriptionHTML string
	Kind            string
	SortOrder       string
	UpdatedAt       time.Time
	ProductsCount   int
	rules           []byte
	disjunctive     bool
	imageAssetID    *uuid.UUID
	seoTitle        string
	seoDescription  string
}

type Customer struct {
	UUID           uuid.UUID
	FirstName      *string
	LastName       *string
	Email          *string
	Phone          *string
	Locale         *string
	Note           *string
	Tags           []string
	State          string
	NumberOfOrders int
	CreatedAt      time.Time
	UpdatedAt      time.Time
	spent          int64
	currency       string
	pii            bool
}

type Order struct {
	UUID                                                          uuid.UUID
	Name                                                          string
	Number                                                        int
	Email                                                         *string
	Phone                                                         *string
	CreatedAt                                                     time.Time
	ProcessedAt                                                   time.Time
	UpdatedAt                                                     time.Time
	CancelledAt                                                   *time.Time
	ClosedAt                                                      *time.Time
	CancelReason                                                  *string
	State                                                         string
	FinancialStatus                                               string
	FulfillmentStatus                                             string
	CurrencyCode                                                  string
	SourceName                                                    string
	Note                                                          *string
	Tags                                                          []string
	Test                                                          bool
	StatusPageURL                                                 *string
	customerID                                                    *uuid.UUID
	total, subtotal, tax, shipping, discounts, refunded, received int64
	shippingAddress, billingAddress                               []byte
}

type LineItem struct {
	UUID                      uuid.UUID
	Title                     string
	VariantTitle              *string
	Sku                       *string
	Vendor                    *string
	Quantity                  int
	FulfilledQuantity         int
	RefundedQuantity          int
	Taxable                   bool
	RequiresShipping          bool
	orderID                   uuid.UUID
	productID                 *uuid.UUID
	variantID                 *uuid.UUID
	image                     *string
	price, original, discount int64
	currency                  string
}
