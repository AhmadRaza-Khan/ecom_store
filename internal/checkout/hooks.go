package checkout

import (
	"context"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// Payments (module 12) lists the methods a checkout can use and starts a
// payment. Start runs inside the checkout's transaction: it records the
// payment attempt (idempotent per checkout) and either returns a redirect to
// the gateway, or a result when nothing is collected online (cash on
// delivery, manual methods) or the payment completed at once.
type Payments interface {
	Methods(ctx context.Context, tx db.TenantTx, in MethodsInput) ([]PaymentMethod, error)
	Start(ctx context.Context, tx db.TenantTx, req PaymentRequest) (PaymentStart, error)
}

type MethodsInput struct {
	Currency         string
	Total            int64
	Country          string
	DeliveryMethod   string
	RequiresShipping bool
}

type PaymentMethod struct {
	Handle      string   `json:"handle"`
	Kind        string   `json:"kind"` // card | cod | manual | redirect | wallet
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Icons       []string `json:"icons,omitempty"`
	Fee         int64    `json:"fee,omitempty"` // e.g. a cash on delivery fee
	FeeTitle    string   `json:"fee_title,omitempty"`
}

type PaymentRequest struct {
	CheckoutID uuid.UUID
	// DraftOrderID: a draft paid from its payment link (no checkout); Token
	// is then the link's token.
	DraftOrderID *uuid.UUID
	// ChangeRequestID: the difference a customer's order edit costs
	// (specs-v2/60); Token is then "chg_" + the order's token.
	ChangeRequestID *uuid.UUID
	Token           string
	Method          string
	Amount          int64
	Currency        string
	Email           string
	Phone           string
	// The billing name and address (gateways send them for risk checks).
	FirstName, LastName string
	Street, City, State string
	Country, Zip        string
	// What's bought (pay-later providers check the basket), in minor units.
	Locale                          string
	Lines                           []PaymentLine
	Shipping, Tax, Discount, Tipped int64
	ShipTo                          *PaymentAddress
}

type PaymentLine struct {
	Title     string
	SKU       string
	Quantity  int64
	UnitPrice int64
	Total     int64 // after discounts
}

type PaymentAddress struct {
	FirstName, LastName, Phone string
	Street, City, Region       string
	Country, Zip               string
}

type PaymentStart struct {
	RedirectURL string         // go to the gateway; Paid/PaymentFailed follow
	Payment     *PaymentResult // set when settled now (or nothing to collect online)
}

type PaymentResult struct {
	Method    string    `json:"method"`
	Status    string    `json:"status"` // pending (COD/manual) | authorized | paid
	Reference string    `json:"reference,omitempty"`
	Amount    int64     `json:"amount"`
	AttemptID uuid.UUID `json:"attempt_id"`
}

// Orders (module 13) turns a completed checkout into an order, once.
type Orders interface {
	CreateFromCheckout(ctx context.Context, tx db.TenantTx, c Completed) (uuid.UUID, error)
}

// Completed is everything the order is made from.
type Completed struct {
	Checkout Checkout
	Pricing  Breakdown
	Payment  *PaymentResult
}

// OrderNamer is optional: the thank-you page shows the order's name (#1001).
type OrderNamer interface {
	OrderName(ctx context.Context, tx db.TenantTx, id uuid.UUID) string
}

// PaymentRecorder is optional: once the order exists, payments (12) writes
// the order's transaction (a pending COD sale, a captured card sale).
type PaymentRecorder interface {
	RecordOrderPayment(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, c Completed) error
}

// GiftCards (16 §4) lets buyers pay with gift cards: a payment that lowers
// what's due, not a discount. Cards are debited when the buyer pays (held
// for the checkout), credited back if the payment fails, and linked to the
// order once it's placed.
type GiftCards interface {
	// Find resolves a typed code: nil (no error) when it isn't a gift card,
	// a field error when it is one that can't be used.
	Find(ctx context.Context, tx db.TenantTx, code, currency string) (*AppliedGiftCard, error)
	// Balances is what each applied card can still pay (0: not usable).
	Balances(ctx context.Context, tx db.TenantTx, ids []uuid.UUID) (map[uuid.UUID]int64, error)
	Hold(ctx context.Context, tx db.TenantTx, checkoutID uuid.UUID, cards []GiftCardPayment) error
	Release(ctx context.Context, tx db.TenantTx, checkoutID uuid.UUID) error
	Attach(ctx context.Context, tx db.TenantTx, checkoutID, orderID uuid.UUID, currency string) error
}

type AppliedGiftCard struct {
	ID    uuid.UUID `json:"id"`
	Last4 string    `json:"last4"`
}

// GiftCardPayment is what a card pays on this checkout.
type GiftCardPayment struct {
	ID      uuid.UUID `json:"id"`
	Last4   string    `json:"last4"`
	Amount  int64     `json:"amount"`
	Balance int64     `json:"balance"` // left on the card after this checkout
}
