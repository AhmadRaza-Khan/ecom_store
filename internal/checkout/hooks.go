package checkout

import (
	"context"
	"time"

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
	CustomerTags     []string // the buyer's tags, lower case (known by id, email or phone)
	// Phone: the buyer's phone (contact, else the shipping address's), as
	// entered; cash on delivery limits open orders per phone (specs 12 §3).
	Phone string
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
	// BalanceRequestID: a pre-order's balance (specs-v2/52); Token is then
	// "bal_" + the order's token.
	BalanceRequestID *uuid.UUID
	// OfferViewID: an accepted post-purchase offer, paid with the saved card
	// (specs-v2/61); Token is then "ppo_" + the checkout's token.
	OfferViewID *uuid.UUID
	// CardToken: the buyer's saved card at the provider.
	CardToken string
	Token     string
	Method    string
	Amount    int64
	Currency  string
	Email     string
	Phone     string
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
	// HoldReceiptUntil: a post-purchase offer shows first (specs-v2/61);
	// the confirmation waits for it until then at most.
	HoldReceiptUntil *time.Time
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

// PostPurchase shows one offer between payment and the thank-you page
// (specs-v2/61). Pick runs before the order is made (its confirmation then
// waits), Show once it exists. The offer page is ours (branded, RTL); the
// offer's rules and what accepting does live behind this interface.
type PostPurchase interface {
	// Pick chooses the offer for a checkout becoming an order (nil: none).
	Pick(ctx context.Context, tx db.TenantTx, c *Checkout, b Breakdown, payment *PaymentResult) (*OfferPick, error)
	// Show records the picked offer as shown to the new order.
	Show(ctx context.Context, tx db.TenantTx, pick OfferPick, orderID uuid.UUID) error
	// Offer is the order's open offer (nil: none, or it expired).
	Offer(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) (*OfferPage, error)
	// Respond accepts or declines the open offer, in its own transaction.
	Respond(ctx context.Context, orderID uuid.UUID, in OfferResponse) (OfferOutcome, error)
	// Added is what accepted offers added to the order (nil: nothing).
	Added(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) (*OfferAdded, error)
}

type OfferPick struct {
	OfferID uuid.UUID
	Until   time.Time // the offer shows until then; so long the confirmation waits
}

// OfferPage is what the offer page shows. Amounts are minor units.
type OfferPage struct {
	ViewID       uuid.UUID
	Downsell     bool // a second offer, after the buyer said no to the first
	ExpiresAt    time.Time
	ProductTitle string
	Message      string
	Image        string
	ImageAlt     string
	Quantity     int64
	UnitPrice    int64 // before the offer's discount
	UnitFinal    int64 // after it
	Percent      int64 // the discount as a percentage (0: a fixed amount or none)
	Added        int64 // what accepting adds to the order total (taxes included)
	Variants     []OfferVariant
	Payment      string // cod | manual | card | card_otp: how the buyer pays for it
	// Paying: the buyer went to confirm with their saved card (card_otp);
	// the page waits for the payment.
	Paying bool
}

type OfferVariant struct {
	ID        uuid.UUID
	Title     string
	Available bool
}

type OfferResponse struct {
	ViewID    uuid.UUID
	Accept    bool
	VariantID *uuid.UUID
}

// OfferOutcome: accepted | declined | payment_failed | expired | unavailable,
// and Next when a second offer follows.
type OfferOutcome struct {
	Result string
	Next   bool
	// Redirect: confirm with the saved card on the provider's page first
	// (Result is then "paying").
	Redirect string
}

// OfferAdded is what the buyer added after checkout, for the thank-you page.
type OfferAdded struct {
	Lines []OfferAddedLine
	Total int64 // the order's new total
	Paid  bool  // charged to the card (otherwise paid with the rest: on delivery, by transfer)
}

type OfferAddedLine struct {
	Title    string
	Variant  string
	Quantity int64
	Amount   int64
}

// Loyalty is the rewards program at checkout (specs-v2/50): a signed-in
// buyer sees their points and spends them on a reward, which becomes a
// discount code on this checkout.
type Loyalty interface {
	CheckoutView(ctx context.Context, tx db.TenantTx, customer *uuid.UUID, earnBase int64, currency, lang string) (*LoyaltyView, error)
	RedeemAtCheckout(ctx context.Context, tx db.TenantTx, customer uuid.UUID, rewardID string) (string, error)
}

type LoyaltyView struct {
	Name       string          `json:"name"`
	PointsName string          `json:"points_name"`
	SignedIn   bool            `json:"signed_in"`
	Member     bool            `json:"member"`
	Points     int64           `json:"points"`
	Earn       int64           `json:"earn"` // what this order earns
	Rewards    []LoyaltyReward `json:"rewards"`
}

type LoyaltyReward struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Points     int64  `json:"points"`
	Affordable bool   `json:"affordable"`
}
