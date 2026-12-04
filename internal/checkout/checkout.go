package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/phone"
	"github.com/sooquna/sooquna/internal/pricing"
	"github.com/sooquna/sooquna/internal/shipping"
)

var (
	ErrNotFound    = errs.NotFound("checkout_not_found", "This checkout doesn't exist or has expired.")
	ErrEmptyCart   = errs.Invalid("cart_empty", "Your cart is empty.")
	ErrClosed      = errs.Conflict("checkout_closed", "This checkout is already complete.")
	errVersion     = errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
	reservationTTL = 15 * time.Minute
)

type Slot struct {
	Date string `json:"date"`
	Key  string `json:"key"`
}

// Checkout is one buyer's checkout (the row).
type Checkout struct {
	ID               uuid.UUID
	Token            string
	CartID           *uuid.UUID
	CustomerID       *uuid.UUID
	Status           string // open | processing | completed | expired
	Currency, Locale string
	Email, Phone     string
	MarketingEmail   bool
	MarketingSMS     bool
	DeliveryMethod   string // shipping | pickup
	ShippingAddress  *address.Address
	BillingSame      bool
	BillingAddress   *address.Address
	ShippingHandle   string
	ShippingLine     *shipping.Option
	DeliverySlot     *Slot
	PickupLocationID *uuid.UUID
	DiscountCodes    []string
	GiftCards        []AppliedGiftCard
	Lines            []LineInput
	Tip              int64
	Note             string
	Gift             bool
	GiftMessage      string
	// Attributes: values saved on the checkout by checkout extensions (or
	// the cart); they move to the order (specs-v2/43).
	Attributes       map[string]string
	PaymentMethod    string
	CompletedOrderID *uuid.UUID
	AbandonedAt      *time.Time
	CreatedAt        time.Time
	Version          int32
}

const checkoutCols = `id, token, cart_id, customer_id, status, currency, locale, coalesce(email, ''), coalesce(phone, ''), marketing_email,
	marketing_sms, delivery_method, shipping_address, billing_same, billing_address, coalesce(shipping_handle, ''), shipping_line,
	delivery_slot, pickup_location_id, discount_codes, line_items, tip, note, coalesce(payment_method, ''), completed_order_id,
	abandoned_at, created_at, version, gift, gift_message, applied_gift_cards, attributes`

func scanCheckout(row pgx.Row) (*Checkout, error) {
	var c Checkout
	var ship, bill, line, slot, items, cards, attrs []byte
	err := row.Scan(&c.ID, &c.Token, &c.CartID, &c.CustomerID, &c.Status, &c.Currency, &c.Locale, &c.Email, &c.Phone, &c.MarketingEmail,
		&c.MarketingSMS, &c.DeliveryMethod, &ship, &c.BillingSame, &bill, &c.ShippingHandle, &line, &slot, &c.PickupLocationID,
		&c.DiscountCodes, &items, &c.Tip, &c.Note, &c.PaymentMethod, &c.CompletedOrderID, &c.AbandonedAt, &c.CreatedAt, &c.Version, &c.Gift, &c.GiftMessage,
		&cards, &attrs)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	for raw, dst := range map[*[]byte]any{&ship: &c.ShippingAddress, &bill: &c.BillingAddress, &line: &c.ShippingLine, &slot: &c.DeliverySlot, &items: &c.Lines,
		&cards: &c.GiftCards, &attrs: &c.Attributes} {
		if len(*raw) > 0 && string(*raw) != "null" {
			if err := json.Unmarshal(*raw, dst); err != nil {
				return nil, err
			}
		}
	}
	return &c, nil
}

func loadCheckout(ctx context.Context, tx db.TenantTx, token string, forUpdate bool) (*Checkout, error) {
	lock := ""
	if forUpdate {
		lock = " FOR UPDATE"
	}
	return scanCheckout(tx.QueryRow(ctx, `SELECT `+checkoutCols+` FROM checkouts WHERE token = $1 AND (status <> 'open' OR expires_at > now())`+lock, token))
}

func jsonOrNil(v any) []byte {
	if v == nil {
		return nil
	}
	b, _ := json.Marshal(v)
	if string(b) == "null" {
		return nil
	}
	return b
}

func saveCheckout(ctx context.Context, tx db.TenantTx, c *Checkout, b *Breakdown) error {
	var pricingJSON []byte
	var sub, disc, ship, taxT, total int64
	if b != nil {
		pricingJSON = jsonOrNil(b)
		sub, disc, ship, taxT, total = b.Subtotal, b.DiscountTotal, b.ShippingTotal, b.Tax, b.Total
	}
	items := jsonOrNil(c.Lines)
	if items == nil {
		items = []byte("[]")
	}
	if c.DiscountCodes == nil {
		c.DiscountCodes = []string{}
	}
	cards := jsonOrNil(c.GiftCards)
	if cards == nil {
		cards = []byte("[]")
	}
	attrs := jsonOrNil(c.Attributes)
	if attrs == nil {
		attrs = []byte("{}")
	}
	var email, ph *string
	if c.Email != "" {
		email = &c.Email
	}
	if c.Phone != "" {
		ph = &c.Phone
	}
	_, err := tx.Exec(ctx, `UPDATE checkouts SET customer_id = $2, email = $3, phone = $4, marketing_email = $5, marketing_sms = $6,
		delivery_method = $7, shipping_address = $8, billing_same = $9, billing_address = $10, shipping_handle = nullif($11, ''),
		shipping_line = $12, delivery_slot = $13, pickup_location_id = $14, discount_codes = $15, line_items = $16, tip = $17, note = $18,
		payment_method = nullif($19, ''), pricing = coalesce($20, pricing), subtotal = $21, discount_total = $22, shipping_total = $23,
		tax_total = $24, total = $25, gift = $26, gift_message = $27, applied_gift_cards = $28, attributes = $29, last_activity_at = now(), version = version + 1
		WHERE id = $1`,
		c.ID, c.CustomerID, email, ph, c.MarketingEmail, c.MarketingSMS, c.DeliveryMethod, jsonOrNil(c.ShippingAddress), c.BillingSame,
		jsonOrNil(c.BillingAddress), c.ShippingHandle, jsonOrNil(c.ShippingLine), jsonOrNil(c.DeliverySlot), c.PickupLocationID,
		c.DiscountCodes, items, c.Tip, c.Note, c.PaymentMethod, pricingJSON, sub, disc, ship, taxT, total, c.Gift, c.GiftMessage, cards, attrs)
	if err == nil {
		c.Version++
	}
	return err
}

// ---------- start ----------

type StartInput struct {
	Cart       CartRequest
	IP         string
	UserAgent  string
	CustomerID *uuid.UUID
	// AnalyticsSession is the shopper's analytics session (order attribution, 26).
	AnalyticsSession *uuid.UUID
}

// Start opens a checkout for the cart (Sooquna: /checkout -> /checkouts/{token}).
// An open checkout of the same cart is reused and its lines refreshed.
func (s *Service) Start(ctx context.Context, in StartInput) (string, error) {
	cart, err := s.GetCart(ctx, in.Cart)
	if err != nil {
		return "", err
	}
	if cart == nil || len(cart.Lines) == 0 {
		return "", ErrEmptyCart
	}
	var token string
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		st, err := s.settingsIn(ctx, tx)
		if err != nil {
			return err
		}
		c, err := scanCheckout(tx.QueryRow(ctx, `SELECT `+checkoutCols+` FROM checkouts WHERE cart_id = $1 AND status = 'open' AND expires_at > now()
			ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, cart.ID))
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if c == nil {
			c = &Checkout{ID: ids.New(), Token: newToken(), CartID: &cart.ID, Status: "open", Currency: cart.Currency, Locale: cart.Locale,
				DeliveryMethod: "shipping", BillingSame: st.BillingSameDefault, MarketingEmail: st.EmailMarketing == "checked",
				MarketingSMS: st.SMSMarketing == "checked"}
			var ip *netip.Addr
			if a, err := netip.ParseAddr(in.IP); err == nil {
				ip = &a
			}
			if _, err := tx.Exec(ctx, `INSERT INTO checkouts (store_id, id, token, cart_id, currency, locale, billing_same, marketing_email,
				marketing_sms, ip, user_agent) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
				tx.StoreID(), c.ID, c.Token, cart.ID, c.Currency, c.Locale, c.BillingSame, c.MarketingEmail, c.MarketingSMS, ip,
				truncate(in.UserAgent, 500)); err != nil {
				return err
			}
			if err := s.emit(ctx, tx, "checkout.created", "checkout", c.ID, 0); err != nil {
				return err
			}
		}
		if in.AnalyticsSession != nil {
			if _, err := tx.Exec(ctx, `UPDATE checkouts SET analytics_session = $2 WHERE id = $1`, c.ID, *in.AnalyticsSession); err != nil {
				return err
			}
		}
		// The shopper's chosen language (the /ar URL or the language form) wins.
		if l := cmpLocale(in.Cart.Locale, current(ctx).PrimaryLocale); in.Cart.LocaleChosen && l != c.Locale {
			if _, err := tx.Exec(ctx, `UPDATE checkouts SET locale = $2 WHERE id = $1`, c.ID, l); err != nil {
				return err
			}
			c.Locale = l
		}
		c.Lines, c.DiscountCodes, c.Note = cartLines(cart), cart.DiscountCodes, cart.Note
		// The cart's attributes come along (extensions may add their own).
		for k, v := range cart.Attributes {
			if c.Attributes == nil {
				c.Attributes = map[string]string{}
			}
			c.Attributes[k] = v
		}
		if c.CustomerID == nil {
			c.CustomerID = cart.CustomerID
		}
		if c.CustomerID != nil {
			if err := s.prefill(ctx, tx, c); err != nil {
				return err
			}
		}
		token = c.Token
		return saveCheckout(ctx, tx, c, nil)
	})
	return token, err
}

// prefill fills contact and shipping address from the signed-in buyer.
func (s *Service) prefill(ctx context.Context, tx db.TenantTx, c *Checkout) error {
	cust, err := s.customers.CheckoutCustomerIn(ctx, tx, *c.CustomerID)
	if err != nil || cust == nil {
		return err
	}
	if c.Email == "" {
		c.Email = cust.Email
	}
	if c.Phone == "" {
		c.Phone = cust.Phone
	}
	if c.ShippingAddress == nil && cust.DefaultAddress != nil {
		a := *cust.DefaultAddress
		if a.FirstName == "" && a.LastName == "" {
			a.FirstName, a.LastName = cust.FirstName, cust.LastName
		}
		c.ShippingAddress = &a
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// ---------- view ----------

type OptionView struct {
	shipping.Option
	Selected bool `json:"selected"`
}

// View is everything the checkout page shows, recomputed on every change.
type View struct {
	Token           string                     `json:"token"`
	Status          string                     `json:"status"`
	Currency        string                     `json:"currency"`
	Locale          string                     `json:"locale"`
	Email           string                     `json:"email"`
	Phone           string                     `json:"phone"`
	MarketingEmail  bool                       `json:"marketing_email"`
	MarketingSMS    bool                       `json:"marketing_sms"`
	SignedIn        bool                       `json:"signed_in"`
	DeliveryMethod  string                     `json:"delivery_method"`
	ShippingAddress *address.Address           `json:"shipping_address"`
	BillingSame     bool                       `json:"billing_same"`
	BillingAddress  *address.Address           `json:"billing_address"`
	ShippingOptions []OptionView               `json:"shipping_options"`
	PickupOptions   []OptionView               `json:"pickup_options"`
	ShippingMessage string                     `json:"shipping_message,omitempty"` // no_address | no_rates | delivery_minimum
	DeliveryMinimum int64                      `json:"delivery_minimum,omitempty"`
	Slots           []shipping.DayAvailability `json:"slots"`
	DeliverySlot    *Slot                      `json:"delivery_slot"`
	DiscountCodes   []string                   `json:"discount_codes"`
	Pricing         Breakdown                  `json:"pricing"`
	Signature       string                     `json:"signature"`
	PaymentMethods  []PaymentMethod            `json:"payment_methods"`
	PaymentMethod   string                     `json:"payment_method"`
	TipPercent      []TipOption                `json:"tip_options"`
	Note            string                     `json:"note"`
	Gift            bool                       `json:"gift"`
	GiftMessage     string                     `json:"gift_message"`
	// Attributes: values checkout extensions saved (specs-v2/43).
	Attributes map[string]string `json:"attributes"`
	// GiftMessages: the store offers gift messages (store feature); the
	// longest message it takes.
	GiftMessages   bool `json:"gift_messages"`
	GiftMessageMax int  `json:"gift_message_max"`
	// WhatsAppMarketing: the phone marketing box offers WhatsApp too
	// (store feature whatsapp_broadcasts, specs-v2/58 g).
	WhatsAppMarketing bool       `json:"whatsapp_marketing"`
	Settings          Settings   `json:"settings"`
	OrderID           *uuid.UUID `json:"order_id,omitempty"`
	Blockers          []string   `json:"blockers"` // what still stops "Pay now"
	// Loyalty: the buyer's points and rewards (specs-v2/50), when the store
	// runs a rewards program.
	Loyalty *LoyaltyView `json:"loyalty,omitempty"`
	// Validation: apps' validation functions' reasons the buyer can't pay
	// yet (specs-v2/43).
	Validation []ValidationError `json:"validation"`
}

type TipOption struct {
	Percent int32 `json:"percent"`
	Amount  int64 `json:"amount"`
}

// compute prices the checkout with its current options, dropping a chosen
// shipping option that is no longer offered.
func (s *Service) compute(ctx context.Context, tx db.TenantTx, c *Checkout) (View, error) {
	st, err := s.settingsIn(ctx, tx)
	if err != nil {
		return View{}, err
	}
	v := View{Token: c.Token, Status: c.Status, Currency: c.Currency, Locale: c.Locale, Email: c.Email, Phone: c.Phone,
		MarketingEmail: c.MarketingEmail, MarketingSMS: c.MarketingSMS, SignedIn: c.CustomerID != nil, DeliveryMethod: c.DeliveryMethod,
		ShippingAddress: c.ShippingAddress, BillingSame: c.BillingSame, BillingAddress: c.BillingAddress, ShippingOptions: []OptionView{},
		PickupOptions: []OptionView{}, Slots: []shipping.DayAvailability{}, DeliverySlot: c.DeliverySlot, DiscountCodes: c.DiscountCodes,
		PaymentMethod: c.PaymentMethod, Note: c.Note, Gift: c.Gift, GiftMessage: c.GiftMessage, Attributes: c.Attributes, Settings: st, OrderID: c.CompletedOrderID, Blockers: []string{}, PaymentMethods: []PaymentMethod{}}
	if v.DiscountCodes == nil {
		v.DiscountCodes = []string{}
	}
	v.GiftMessages, v.GiftMessageMax = s.giftMessages(ctx, tx)
	v.WhatsAppMarketing = s.waMarketing != nil && s.waMarketing(ctx, tx)
	taxExempt := false
	if c.CustomerID != nil {
		if cust, err := s.customers.CheckoutCustomerIn(ctx, tx, *c.CustomerID); err == nil && cust != nil {
			taxExempt = cust.TaxExempt
		}
	}
	in := PriceInput{Lines: c.Lines, Codes: c.DiscountCodes, Customer: discounts.CustomerRef{ID: c.CustomerID, Email: c.Email, Phone: c.Phone},
		TaxExempt: taxExempt, Country: current(ctx).Country, Tip: c.Tip, Locale: c.Locale, Address: c.ShippingAddress}
	// What apps' functions see of this checkout (specs-v2/43).
	fnc := func(b Breakdown) fnCart {
		return fnCart{lines: b.Lines, currency: c.Currency, locale: c.Locale, codes: c.DiscountCodes, customer: in.Customer,
			address: c.ShippingAddress, note: c.Note, total: b.Total}
	}

	// First pass without shipping: line totals for price-based rates.
	base, err := s.price(ctx, tx, c.Currency, in)
	if err != nil {
		return v, err
	}
	if base.RequiresShipping {
		req := shipping.RateRequest{}
		for _, l := range base.Lines {
			sub := l.FinalLinePrice - l.OrderDiscount
			req.Lines = append(req.Lines, shipping.RateLine{VariantID: l.VariantID, Quantity: l.Quantity, Subtotal: &sub})
		}
		if c.ShippingAddress != nil && c.ShippingAddress.CountryCode != "" {
			req.Destination = *c.ShippingAddress
		} else {
			req.Destination = address.Address{CountryCode: current(ctx).Country}
		}
		rates, err := s.shipping.Calculate(ctx, tx, req)
		if err != nil {
			return v, err
		}
		if rates.Options, err = s.customizeDelivery(ctx, tx, fnc(base), rates.Options); err != nil {
			return v, err
		}
		haveAddress := c.ShippingAddress != nil && c.ShippingAddress.CountryCode != ""
		for _, o := range rates.Options {
			ov := OptionView{Option: o, Selected: o.Handle == c.ShippingHandle}
			if o.Kind == shipping.KindPickup {
				v.PickupOptions = append(v.PickupOptions, ov)
			} else if haveAddress {
				v.ShippingOptions = append(v.ShippingOptions, ov)
			}
		}
		if rates.DeliveryMinimum != nil {
			v.DeliveryMinimum = *rates.DeliveryMinimum
		}
		// The chosen option must still be offered (same handle = same price).
		var chosen *shipping.Option
		pool := v.ShippingOptions
		if c.DeliveryMethod == "pickup" {
			pool = v.PickupOptions
		}
		for i := range pool {
			if pool[i].Handle == c.ShippingHandle {
				chosen = &pool[i].Option
			}
		}
		if chosen == nil && c.DeliveryMethod == "shipping" && len(v.ShippingOptions) > 0 && c.ShippingHandle == "" {
			// Sooquna preselects the cheapest rate.
			chosen = &v.ShippingOptions[0].Option
			v.ShippingOptions[0].Selected = true
		}
		switch {
		case !haveAddress && c.DeliveryMethod == "shipping":
			v.ShippingMessage = "no_address"
		case c.DeliveryMethod == "shipping" && len(v.ShippingOptions) == 0:
			v.ShippingMessage = "no_rates"
		}
		if chosen != nil {
			c.ShippingHandle, c.ShippingLine = chosen.Handle, chosen
			if chosen.Kind == shipping.KindLocalDelivery && chosen.LocationID != nil {
				if v.Slots, err = s.shipping.SlotsIn(ctx, tx, *chosen.LocationID, time.Now()); err != nil {
					return v, err
				}
			}
			in.Shipping = chosen
		} else {
			c.ShippingHandle, c.ShippingLine = "", nil
		}
		// Taxes follow the destination: the address, or the pickup location.
		if c.DeliveryMethod == "shipping" && haveAddress {
			in.Country, in.Region = c.ShippingAddress.CountryCode, c.ShippingAddress.ProvinceCode
		}
	} else {
		c.ShippingHandle, c.ShippingLine = "", nil
		if c.BillingAddress != nil && c.BillingAddress.CountryCode != "" {
			in.Country, in.Region = c.BillingAddress.CountryCode, c.BillingAddress.ProvinceCode
		}
	}
	if v.Pricing, err = s.price(ctx, tx, c.Currency, in); err != nil {
		return v, err
	}
	v.Signature = v.Pricing.Signature()
	if st.TippingEnabled {
		for _, p := range st.TipPresets {
			v.TipPercent = append(v.TipPercent, TipOption{Percent: p, Amount: (v.Pricing.Subtotal*int64(p) + 50) / 100})
		}
	}
	balances, err := s.giftCardBalances(ctx, tx, c)
	if err != nil {
		return v, err
	}
	applyGiftCards(&v.Pricing, c.GiftCards, balances)
	if s.payments != nil && len(v.Pricing.Lines) > 0 && v.Pricing.TotalDue > 0 {
		tags, err := buyerTags(ctx, tx, c)
		if err != nil {
			return v, err
		}
		if v.PaymentMethods, err = s.payments.Methods(ctx, tx, MethodsInput{Currency: c.Currency, Total: v.Pricing.TotalDue, Country: in.Country,
			DeliveryMethod: c.DeliveryMethod, RequiresShipping: v.Pricing.RequiresShipping, CustomerTags: tags, Phone: buyerPhone(c)}); err != nil {
			return v, err
		}
		if v.PaymentMethods, err = s.customizePayment(ctx, tx, fnc(v.Pricing), v.PaymentMethods); err != nil {
			return v, err
		}
	}
	if v.PaymentMethods == nil {
		v.PaymentMethods = []PaymentMethod{}
	}
	if s.loyalty != nil {
		if v.Loyalty, err = s.loyalty.CheckoutView(ctx, tx, c.CustomerID, v.Pricing.Subtotal-v.Pricing.OrderDiscount, c.Currency, c.Locale); err != nil {
			return v, err
		}
	}
	// The chosen method (or the first, preselected) may carry a fee.
	if len(v.PaymentMethods) > 0 {
		chosen := v.PaymentMethods[0]
		for _, m := range v.PaymentMethods {
			if m.Handle == c.PaymentMethod {
				chosen = m
			}
		}
		v.PaymentMethod = chosen.Handle
		if chosen.Fee > 0 {
			v.Pricing.PaymentFee, v.Pricing.PaymentFeeTitle = chosen.Fee, chosen.FeeTitle
			v.Pricing.Total += chosen.Fee
			applyGiftCards(&v.Pricing, c.GiftCards, balances) // the cards may cover the fee too
			v.Signature = v.Pricing.Signature()
		}
	}
	if v.Pricing.TotalDue == 0 && v.Pricing.GiftCardTotal > 0 {
		v.PaymentMethod = "gift_card" // nothing left to pay
	}
	v.Signature = v.Pricing.Signature()
	v.Validation = []ValidationError{}
	if s.fns != nil && len(v.Pricing.Lines) > 0 {
		found, err := s.validate(ctx, tx, fnc(v.Pricing))
		if err != nil {
			return v, err
		}
		if found != nil {
			v.Validation = found
		}
	}
	v.Blockers = s.blockers(c, v, st)
	return v, nil
}

// giftCardBalances reads what the checkout's cards can pay; unusable
// cards (spent, disabled, expired) drop off.
func (s *Service) giftCardBalances(ctx context.Context, tx db.TenantTx, c *Checkout) (map[uuid.UUID]int64, error) {
	if len(c.GiftCards) == 0 {
		return nil, nil
	}
	if s.giftCards == nil {
		c.GiftCards = nil
		return nil, nil
	}
	ids := make([]uuid.UUID, len(c.GiftCards))
	for i, g := range c.GiftCards {
		ids[i] = g.ID
	}
	bal, err := s.giftCards.Balances(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	c.GiftCards = slices.DeleteFunc(c.GiftCards, func(g AppliedGiftCard) bool { return bal[g.ID] <= 0 })
	return bal, nil
}

// applyGiftCards pays the total with the cards in the order they were added.
func applyGiftCards(b *Breakdown, cards []AppliedGiftCard, balances map[uuid.UUID]int64) {
	b.GiftCards, b.GiftCardTotal = []GiftCardPayment{}, 0
	left := b.Total - b.BalanceLater // gift cards pay what's due now
	for _, g := range cards {
		if left <= 0 {
			break
		}
		amt := min(balances[g.ID], left)
		if amt <= 0 {
			continue
		}
		b.GiftCards = append(b.GiftCards, GiftCardPayment{ID: g.ID, Last4: g.Last4, Amount: amt, Balance: balances[g.ID] - amt})
		b.GiftCardTotal += amt
		left -= amt
	}
	b.TotalDue = max(b.Total-b.BalanceLater-b.GiftCardTotal, 0)
}

// blockers lists what must be fixed before paying (field errors are
// reported separately by Complete).
func (s *Service) blockers(c *Checkout, v View, st Settings) []string {
	var b []string
	if len(v.Pricing.Lines) == 0 {
		b = append(b, "empty")
	}
	if len(v.Pricing.Problems) > 0 {
		b = append(b, "items")
	}
	if v.Pricing.RequiresShipping && c.ShippingHandle == "" {
		b = append(b, "delivery")
	}
	if c.ShippingLine != nil && c.ShippingLine.Kind == shipping.KindLocalDelivery && len(v.Slots) > 0 && c.DeliverySlot == nil {
		b = append(b, "delivery_slot")
	}
	if len(v.PaymentMethods) == 0 && v.Pricing.TotalDue > 0 {
		b = append(b, "payments")
	}
	if s.orders == nil {
		b = append(b, "orders")
	}
	if len(v.Validation) > 0 {
		b = append(b, "validation")
	}
	if b == nil {
		b = []string{}
	}
	_ = st
	return b
}

// View returns the checkout as the page shows it.
func (s *Service) View(ctx context.Context, token string) (View, error) {
	var out View
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := loadCheckout(ctx, tx, token, false)
		if err != nil {
			return err
		}
		if out, err = s.compute(ctx, tx, c); err == nil {
			localizeView(ctx, tx, &out)
		}
		return err
	})
	return out, err
}

// ---------- update ----------

// UpdateInput is a change from the checkout page; nil fields are unchanged.
type UpdateCheckout struct {
	Email           *string          `json:"email"`
	Phone           *string          `json:"phone"`
	MarketingEmail  *bool            `json:"marketing_email"`
	MarketingSMS    *bool            `json:"marketing_sms"`
	DeliveryMethod  *string          `json:"delivery_method"`
	ShippingAddress *address.Address `json:"shipping_address"`
	BillingSame     *bool            `json:"billing_same"`
	BillingAddress  *address.Address `json:"billing_address"`
	ShippingHandle  *string          `json:"shipping_handle"`
	DeliverySlot    *Slot            `json:"delivery_slot"`
	AddCode         *string          `json:"add_code"` // a discount code or a gift card
	RemoveCode      *string          `json:"remove_code"`
	RemoveGiftCard  *string          `json:"remove_gift_card"` // gift card id
	TipPercent      *int32           `json:"tip_percent"`
	Tip             *string          `json:"tip"` // custom amount
	Note            *string          `json:"note"`
	Gift            *bool            `json:"gift"`
	GiftMessage     *string          `json:"gift_message"`
	PaymentMethod   *string          `json:"payment_method"`
	RedeemReward    *string          `json:"redeem_reward"` // spend points on a reward (specs-v2/50)
	// Attributes sets (or, with null, removes) checkout attributes;
	// AddLine adds an item (checkout extensions, specs-v2/43).
	Attributes map[string]*string `json:"attributes"`
	AddLine    *AddLine           `json:"add_line"`
}

// AddLine is an item a checkout extension offers and the buyer adds.
type AddLine struct {
	VariantID uuid.UUID `json:"variant_id"`
	Quantity  int64     `json:"quantity"`
}

const (
	maxAttributes     = 50 // as many as a cart takes
	maxAttributeKey   = 100
	maxAttributeValue = 1000
)

// setAttributes applies an attributes change.
func setAttributes(c *Checkout, in map[string]*string) error {
	if c.Attributes == nil {
		c.Attributes = map[string]string{}
	}
	for k, v := range in {
		k = strings.TrimSpace(k)
		if k == "" || utf8.RuneCountInString(k) > maxAttributeKey {
			return fieldErr("attributes", "invalid_key", fmt.Sprintf("Attribute names are 1 to %d characters.", maxAttributeKey))
		}
		if v == nil {
			delete(c.Attributes, k)
			continue
		}
		if utf8.RuneCountInString(*v) > maxAttributeValue {
			return fieldErr("attributes", "too_long", fmt.Sprintf("Keep attribute values under %d characters.", maxAttributeValue))
		}
		c.Attributes[k] = *v
	}
	if len(c.Attributes) > maxAttributes {
		return fieldErr("attributes", "too_many", fmt.Sprintf("A checkout has at most %d attributes.", maxAttributes))
	}
	return nil
}

var emailRe = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)

// Update applies a change and returns the recomputed view. Discount codes
// that don't apply are rejected with the reason (Sooquna shows it under the
// field and doesn't keep the code).
func (s *Service) Update(ctx context.Context, token string, in UpdateCheckout) (View, error) {
	var out View
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := loadCheckout(ctx, tx, token, true)
		if err != nil {
			return err
		}
		if c.Status != "open" {
			return ErrClosed
		}
		if in.Email != nil {
			c.Email = strings.ToLower(strings.TrimSpace(*in.Email))
		}
		if in.Phone != nil {
			c.Phone = strings.TrimSpace(*in.Phone)
		}
		if in.MarketingEmail != nil {
			c.MarketingEmail = *in.MarketingEmail
		}
		if in.MarketingSMS != nil {
			c.MarketingSMS = *in.MarketingSMS
		}
		if in.DeliveryMethod != nil && (*in.DeliveryMethod == "shipping" || *in.DeliveryMethod == "pickup") && *in.DeliveryMethod != c.DeliveryMethod {
			c.DeliveryMethod, c.ShippingHandle, c.ShippingLine, c.DeliverySlot = *in.DeliveryMethod, "", nil, nil
		}
		if in.ShippingAddress != nil {
			a := *in.ShippingAddress
			a.Normalize()
			c.ShippingAddress = &a
		}
		if in.BillingSame != nil {
			c.BillingSame = *in.BillingSame
		}
		if in.BillingAddress != nil {
			a := *in.BillingAddress
			a.Normalize()
			c.BillingAddress = &a
		}
		if in.ShippingHandle != nil && *in.ShippingHandle != c.ShippingHandle {
			c.ShippingHandle, c.DeliverySlot = *in.ShippingHandle, nil
		}
		if in.DeliverySlot != nil {
			if in.DeliverySlot.Date == "" {
				c.DeliverySlot = nil
			} else {
				d := *in.DeliverySlot
				c.DeliverySlot = &d
			}
		}
		if in.RemoveCode != nil {
			c.DiscountCodes = slices.DeleteFunc(c.DiscountCodes, func(x string) bool { return strings.EqualFold(x, *in.RemoveCode) })
		}
		if in.RemoveGiftCard != nil {
			c.GiftCards = slices.DeleteFunc(c.GiftCards, func(g AppliedGiftCard) bool { return g.ID.String() == *in.RemoveGiftCard })
		}
		var added string
		if in.AddCode != nil {
			added = strings.TrimSpace(*in.AddCode)
			if added == "" {
				return fieldErr("add_code", "required", "Enter a discount code.")
			}
			// Gift cards and discount codes share the field (as Sooquna).
			if s.giftCards != nil {
				card, err := s.giftCards.Find(ctx, tx, added, c.Currency)
				if err != nil {
					return err
				}
				if card != nil {
					if !slices.ContainsFunc(c.GiftCards, func(g AppliedGiftCard) bool { return g.ID == card.ID }) {
						if len(c.GiftCards) >= 10 {
							return fieldErr("add_code", "too_many", "You can use up to 10 gift cards.")
						}
						c.GiftCards = append(c.GiftCards, *card)
					}
					added = ""
				}
			}
		}
		if added != "" {
			if !slices.ContainsFunc(c.DiscountCodes, func(x string) bool { return strings.EqualFold(x, added) }) {
				if len(c.DiscountCodes) >= 5 {
					return fieldErr("add_code", "too_many", "You can use up to 5 codes.")
				}
				c.DiscountCodes = append(c.DiscountCodes, added)
			}
		}
		if in.RedeemReward != nil {
			if s.loyalty == nil || c.CustomerID == nil {
				return fieldErr("redeem_reward", "sign_in", "Sign in to use your points.")
			}
			if len(c.DiscountCodes) >= 5 {
				return fieldErr("redeem_reward", "too_many", "You can use up to 5 codes.")
			}
			code, err := s.loyalty.RedeemAtCheckout(ctx, tx, *c.CustomerID, *in.RedeemReward)
			if err != nil {
				return err
			}
			c.DiscountCodes = append(c.DiscountCodes, code)
		}
		if in.Note != nil {
			c.Note = truncate(*in.Note, 5000)
		}
		if in.Gift != nil || in.GiftMessage != nil {
			on, limit := s.giftMessages(ctx, tx)
			if !on {
				return fieldErr("gift_message", "unavailable", "This store doesn't take gift messages.")
			}
			if in.Gift != nil {
				c.Gift = *in.Gift
			}
			if in.GiftMessage != nil {
				if utf8.RuneCountInString(strings.TrimSpace(*in.GiftMessage)) > limit {
					return fieldErr("gift_message", "too_long", fmt.Sprintf("Keep the gift message under %d characters.", limit))
				}
				c.GiftMessage = strings.TrimSpace(*in.GiftMessage)
			}
			if !c.Gift {
				c.GiftMessage = ""
			}
		}
		if in.PaymentMethod != nil {
			c.PaymentMethod = *in.PaymentMethod
		}
		if in.Attributes != nil {
			if err := setAttributes(c, in.Attributes); err != nil {
				return err
			}
		}
		addedKey := ""
		if in.AddLine != nil {
			if in.AddLine.VariantID == uuid.Nil || in.AddLine.Quantity < 1 || in.AddLine.Quantity > 100 {
				return fieldErr("add_line", "invalid", "Choose an item and a quantity from 1 to 100.")
			}
			if len(c.Lines) >= 250 {
				return fieldErr("add_line", "too_many", "This checkout can't take more items.")
			}
			addedKey = lineKey(in.AddLine.VariantID, nil)
			i := slices.IndexFunc(c.Lines, func(l LineInput) bool { return l.Key == addedKey })
			if i >= 0 {
				c.Lines[i].Quantity += in.AddLine.Quantity
			} else {
				c.Lines = append(c.Lines, LineInput{Key: addedKey, VariantID: in.AddLine.VariantID, Quantity: in.AddLine.Quantity, Properties: map[string]string{}})
			}
		}
		if in.Tip != nil {
			tip, err := parseMoney("tip", cmpOr(*in.Tip, "0"), c.Currency)
			if err != nil {
				return err
			}
			c.Tip = tip
		}
		v, err := s.compute(ctx, tx, c)
		if err != nil {
			return err
		}
		if in.TipPercent != nil {
			c.Tip = 0
			for _, o := range v.TipPercent {
				if o.Percent == *in.TipPercent {
					c.Tip = o.Amount
				}
			}
			if v, err = s.compute(ctx, tx, c); err != nil {
				return err
			}
		}
		if addedKey != "" {
			// An item that can't be sold isn't added.
			for _, p := range v.Pricing.Problems {
				if p.Key == addedKey || p.VariantID == in.AddLine.VariantID {
					return fieldErr("add_line", "unavailable", "This item can't be added right now.")
				}
			}
			if !slices.ContainsFunc(v.Pricing.Lines, func(l PricedLine) bool { return l.Key == addedKey }) {
				return fieldErr("add_line", "unavailable", "This item can't be added right now.")
			}
		}
		if added != "" {
			for _, r := range v.Pricing.Rejected {
				if strings.EqualFold(r.Code, added) {
					c.DiscountCodes = slices.DeleteFunc(c.DiscountCodes, func(x string) bool { return strings.EqualFold(x, added) })
					return fieldErr("add_code", r.Reason, discountMessage(r.Reason, added))
				}
			}
		}
		if err := saveCheckout(ctx, tx, c, &v.Pricing); err != nil {
			return err
		}
		if err := s.emit(ctx, tx, "checkout.updated", "checkout", c.ID, 10*time.Second); err != nil {
			return err
		}
		v.Status = c.Status
		localizeView(ctx, tx, &v)
		out = v
		return nil
	})
	return out, err
}

func cmpOr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// discountMessage is what Sooquna shows under the discount field.
func discountMessage(reason, code string) string {
	switch reason {
	case pricing.ReasonNotFound:
		return "Enter a valid discount code."
	case pricing.ReasonExpired, pricing.ReasonNotStarted:
		return code + " isn't valid right now."
	case pricing.ReasonUsageLimitReached:
		return code + " has reached its usage limit."
	case pricing.ReasonMinimumNotMet:
		return code + " requires a larger order."
	case pricing.ReasonNotEligibleCustomer:
		return code + " isn't available to you."
	case pricing.ReasonNotCombinable:
		return code + " can't be combined with other discounts in your cart."
	default:
		return code + " doesn't apply to the items in your cart."
	}
}

// ---------- complete ----------

type CompleteInput struct {
	Signature     string `json:"signature"`
	PaymentMethod string `json:"payment_method"`
	TermsAccepted bool   `json:"terms_accepted"`
}

type CompleteResult struct {
	Status   string     `json:"status"`             // completed | processing
	Redirect string     `json:"redirect,omitempty"` // gateway page, or the thank-you page
	OrderID  *uuid.UUID `json:"order_id,omitempty"`
}

// ErrPriceChanged blocks payment when what the buyer would pay differs from
// what they were shown (specs 11 §3); the response carries the new view.
type ErrPriceChanged struct{ View View }

func (e *ErrPriceChanged) Error() string {
	return "Prices or availability changed. Review your order before paying."
}

// Complete validates everything again, reserves stock and the delivery
// slot, and starts the payment. Repeating it (double click, retry) never
// creates a second order: completed checkouts answer with their order.
func (s *Service) Complete(ctx context.Context, token string, in CompleteInput) (CompleteResult, error) {
	var out CompleteResult
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := loadCheckout(ctx, tx, token, true)
		if err != nil {
			return err
		}
		switch c.Status {
		case "completed":
			out = CompleteResult{Status: "completed", OrderID: c.CompletedOrderID, Redirect: "/checkouts/" + c.Token + "/thank-you"}
			return nil
		case "processing":
			out = CompleteResult{Status: "processing"}
			return nil
		case "expired":
			return ErrNotFound
		}
		if in.PaymentMethod != "" {
			c.PaymentMethod = in.PaymentMethod
		}
		v, err := s.compute(ctx, tx, c)
		if err != nil {
			return err
		}
		if err := s.validateForPayment(ctx, c, v, in); err != nil {
			return err
		}
		if in.Signature != v.Signature {
			// Keep the new prices: the page shows them and the buyer confirms again.
			if err := saveCheckout(ctx, tx, c, &v.Pricing); err != nil {
				return err
			}
			localizeView(ctx, tx, &v)
			return &ErrPriceChanged{View: v}
		}

		// Hold the stock and the delivery slot while the payment runs.
		// A bundle holds its components' stock, not its own (specs-v2/51);
		// a component also sold on its own adds up, so the two never oversell.
		held := map[uuid.UUID]int{}
		var order []uuid.UUID
		hold := func(item *uuid.UUID, qty int64) {
			if item == nil {
				return
			}
			if _, ok := held[*item]; !ok {
				order = append(order, *item)
			}
			held[*item] += int(qty)
		}
		for _, l := range v.Pricing.Lines {
			if l.PreOrder != nil {
				continue // nothing in stock to hold: the pre-order quantity is held below
			}
			if len(l.Components) > 0 {
				for _, c := range l.Components {
					hold(c.InventoryItemID, c.Quantity)
				}
				continue
			}
			hold(l.InventoryItemID, l.Quantity)
		}
		var lines []inventory.Line
		for _, it := range order {
			lines = append(lines, inventory.Line{ItemID: it, Qty: held[it]})
		}
		if len(lines) > 0 {
			// Online order: apps' fulfillment constraints apply (specs-v2/43).
			dest := inventory.Destination{CountryCode: current(ctx).Country}
			if a := c.ShippingAddress; a != nil && c.DeliveryMethod == "shipping" && a.CountryCode != "" {
				dest = inventory.Destination{CountryCode: a.CountryCode, ProvinceCode: a.ProvinceCode, City: a.City, Zip: a.Zip}
			}
			if _, err := s.inventory.Reserve(inventory.WithDestination(ctx, dest), tx, c.ID, lines, reservationTTL); err != nil {
				var ie *inventory.InsufficientError
				if errors.As(err, &ie) {
					return errs.Conflict("insufficient_inventory", "Some items just sold out. Review your order.")
				}
				return err
			}
		}
		if err := holdPreorders(ctx, tx, c.ID, v.Pricing.Lines, time.Now().Add(reservationTTL)); err != nil {
			return err
		}
		if c.DeliverySlot != nil && c.ShippingLine != nil && c.ShippingLine.LocationID != nil {
			if err := s.shipping.BookSlot(ctx, tx, *c.ShippingLine.LocationID, c.DeliverySlot.Date, c.DeliverySlot.Key, c.Token,
				time.Now().Add(reservationTTL)); err != nil {
				return err
			}
		}
		if v.Pricing.TotalDue == 0 && v.Pricing.GiftCardTotal > 0 {
			c.PaymentMethod = "gift_card"
		}
		if err := saveCheckout(ctx, tx, c, &v.Pricing); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE checkouts SET status = 'processing' WHERE id = $1`, c.ID); err != nil {
			return err
		}
		// Gift cards pay first: their amounts are held now, given back if
		// the rest of the payment fails.
		if len(v.Pricing.GiftCards) > 0 {
			if s.giftCards == nil {
				return errs.Unavailable("gift_cards_unavailable", "Gift cards can't be used right now.", nil)
			}
			if err := s.giftCards.Hold(ctx, tx, c.ID, v.Pricing.GiftCards); err != nil {
				return err
			}
			if v.Pricing.TotalDue == 0 {
				orderID, err := s.finish(ctx, tx, c, v.Pricing, nil)
				if err != nil {
					return err
				}
				out = CompleteResult{Status: "completed", OrderID: &orderID, Redirect: "/checkouts/" + c.Token + "/thank-you"}
				return nil
			}
		}
		req := PaymentRequest{CheckoutID: c.ID, Token: c.Token, Method: c.PaymentMethod, Amount: v.Pricing.TotalDue,
			Currency: c.Currency, Email: c.Email, Phone: c.Phone}
		if bill := billingOf(c); bill != nil {
			req.FirstName, req.LastName, req.City, req.State, req.Country, req.Zip = bill.FirstName, bill.LastName, bill.City,
				bill.ProvinceCode, bill.CountryCode, bill.Zip
			req.Street = strings.TrimSpace(bill.Address1 + " " + bill.Address2)
			if req.Phone == "" {
				req.Phone = bill.Phone
			}
		}
		req.Locale, req.Shipping, req.Tax, req.Discount, req.Tipped = c.Locale, v.Pricing.ShippingTotal, v.Pricing.Tax, v.Pricing.DiscountTotal, v.Pricing.Tip
		for _, l := range v.Pricing.Lines {
			title := l.ProductTitle
			if l.VariantTitle != "" && l.VariantTitle != "Default Title" {
				title += " - " + l.VariantTitle
			}
			req.Lines = append(req.Lines, PaymentLine{Title: title, SKU: l.SKU, Quantity: l.Quantity, UnitPrice: l.UnitPrice, Total: l.FinalLinePrice})
		}
		if a := c.ShippingAddress; a != nil && c.DeliveryMethod == "shipping" {
			req.ShipTo = &PaymentAddress{FirstName: a.FirstName, LastName: a.LastName, Phone: a.Phone, Street: strings.TrimSpace(a.Address1 + " " + a.Address2),
				City: a.City, Region: a.ProvinceCode, Country: a.CountryCode, Zip: a.Zip}
		}
		start, err := s.payments.Start(ctx, tx, req)
		if err != nil {
			return err
		}
		if start.RedirectURL != "" {
			out = CompleteResult{Status: "processing", Redirect: start.RedirectURL}
			return nil
		}
		// Paid now, or nothing to pay online (cash on delivery): place the order.
		orderID, err := s.finish(ctx, tx, c, v.Pricing, start.Payment)
		if err != nil {
			return err
		}
		out = CompleteResult{Status: "completed", OrderID: &orderID, Redirect: "/checkouts/" + c.Token + "/thank-you"}
		return nil
	})
	return out, err
}

// validateForPayment checks contact, addresses, delivery and payment method.
func (s *Service) validateForPayment(ctx context.Context, c *Checkout, v View, in CompleteInput) error {
	st := v.Settings
	var fe []errs.FieldError
	add := func(field, code, msg string) {
		fe = append(fe, errs.FieldError{Field: field, Code: code, Message: msg})
	}
	switch st.ContactMethod {
	case "email":
		if !emailRe.MatchString(c.Email) {
			add("email", "invalid", "Enter a valid email.")
		}
	case "phone":
		if _, err := phone.Normalize(c.Phone, current(ctx).Country); err != nil {
			add("phone", "invalid", "Enter a valid phone number.")
		}
	default:
		_, perr := phone.Normalize(c.Phone, current(ctx).Country)
		if !emailRe.MatchString(c.Email) && perr != nil {
			add("email", "invalid", "Enter an email or a mobile phone number.")
		}
	}
	checkAddr := func(prefix string, a *address.Address) {
		if a == nil || a.CountryCode == "" {
			add(prefix+".country_code", "required", "Enter an address.")
			return
		}
		if strings.TrimSpace(a.LastName) == "" {
			add(prefix+".last_name", "required", "Enter a last name.")
		}
		if st.FirstNameField == "required" && strings.TrimSpace(a.FirstName) == "" {
			add(prefix+".first_name", "required", "Enter a first name.")
		}
		if st.CompanyField == "required" && strings.TrimSpace(a.Company) == "" {
			add(prefix+".company", "required", "Enter a company name.")
		}
		if st.Address2Field == "required" && strings.TrimSpace(a.Address2) == "" {
			add(prefix+".address2", "required", "Enter an apartment, suite, etc.")
		}
		if st.ShippingPhoneField == "required" && prefix == "shipping_address" && strings.TrimSpace(a.Phone) == "" {
			add(prefix+".phone", "required", "Enter a phone number.")
		}
		for _, e := range a.ValidateWith(st.AddressSchema(a.CountryCode)) {
			add(prefix+"."+e.Field, e.Code, e.Message)
		}
	}
	if v.Pricing.RequiresShipping {
		if c.DeliveryMethod == "shipping" {
			checkAddr("shipping_address", c.ShippingAddress)
		}
		if c.ShippingHandle == "" {
			add("shipping_handle", "required", "Choose a delivery option.")
		}
		if slices.Contains(v.Blockers, "delivery_slot") {
			add("delivery_slot", "required", "Choose a delivery date and time.")
		}
	}
	// A billing address is asked for when there's no shipping address to
	// reuse (nothing to ship, or pickup) or the buyer unticked "same as shipping".
	if !v.Pricing.RequiresShipping || c.DeliveryMethod == "pickup" || !c.BillingSame {
		checkAddr("billing_address", c.BillingAddress)
	}
	if st.TermsCheckbox && !in.TermsAccepted {
		add("terms_accepted", "required", "Agree to the terms to continue.")
	}
	if len(fe) > 0 {
		return errs.Invalid("invalid_checkout", fe[0].Message, fe...)
	}
	switch {
	case slices.Contains(v.Blockers, "empty"):
		return ErrEmptyCart
	case slices.Contains(v.Blockers, "items"):
		return errs.Conflict("items_unavailable", "Some items aren't available in the quantity you chose. Review your order.")
	case slices.Contains(v.Blockers, "payments"), s.payments == nil && v.Pricing.TotalDue > 0:
		return errs.Unavailable("payments_unavailable", "This store can't take payments yet.", nil)
	case slices.Contains(v.Blockers, "orders"):
		return errs.Unavailable("orders_unavailable", "This store can't take orders yet.", nil)
	case slices.Contains(v.Blockers, "validation"):
		return errs.Invalid("checkout_invalid", v.Validation[0].Message)
	}
	if v.Pricing.TotalDue == 0 && v.Pricing.GiftCardTotal > 0 {
		return nil // paid in full with gift cards
	}
	if !slices.ContainsFunc(v.PaymentMethods, func(m PaymentMethod) bool { return m.Handle == c.PaymentMethod }) {
		return fieldErr("payment_method", "required", "Choose a payment method.")
	}
	return nil
}

// finish creates the order (once) and closes the checkout.
func (s *Service) finish(ctx context.Context, tx db.TenantTx, c *Checkout, b Breakdown, payment *PaymentResult) (uuid.UUID, error) {
	if s.orders == nil {
		return uuid.Nil, errs.Unavailable("orders_unavailable", "This store can't take orders yet.", nil)
	}
	done := Completed{Checkout: *c, Pricing: b, Payment: payment}
	// An offer before the thank-you page (specs-v2/61): the confirmation
	// waits for the buyer's answer. Choosing one never blocks the order.
	var pick *OfferPick
	if s.offers != nil {
		var err error
		if pick, err = s.offers.Pick(ctx, tx, c, b, payment); err != nil {
			s.log.WarnContext(ctx, "post-purchase offer", "checkout_id", c.ID, "error", err)
			pick = nil
		}
		if pick != nil {
			done.HoldReceiptUntil = &pick.Until
		}
	}
	order, err := s.orders.CreateFromCheckout(ctx, tx, done)
	if err != nil {
		return uuid.Nil, err
	}
	if err := s.inventory.Commit(ctx, tx, c.ID, order); err != nil {
		return uuid.Nil, err
	}
	if err := sellPreorders(ctx, tx, c.ID); err != nil {
		return uuid.Nil, err
	}
	if rec, ok := s.payments.(PaymentRecorder); ok {
		if err := rec.RecordOrderPayment(ctx, tx, order, done); err != nil {
			return uuid.Nil, err
		}
	}
	if len(b.GiftCards) > 0 && s.giftCards != nil {
		if err := s.giftCards.Attach(ctx, tx, c.ID, order, c.Currency); err != nil {
			return uuid.Nil, err
		}
	}
	if c.DeliverySlot != nil {
		if err := s.shipping.ConfirmSlot(ctx, tx, c.Token); err != nil {
			return uuid.Nil, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE checkouts SET status = 'completed', completed_at = now(), completed_order_id = $2,
		recovered_at = CASE WHEN abandoned_at IS NOT NULL THEN now() END WHERE id = $1`, c.ID, order); err != nil {
		return uuid.Nil, err
	}
	if pick != nil {
		if err := s.offers.Show(ctx, tx, *pick, order); err != nil {
			return uuid.Nil, err
		}
	}
	if c.CartID != nil { // the cart is done: the next visit starts empty
		if _, err := tx.Exec(ctx, `DELETE FROM carts WHERE id = $1`, *c.CartID); err != nil {
			return uuid.Nil, err
		}
	}
	return order, nil
}

// Paid completes a checkout after an asynchronous payment succeeded (the
// gateway's redirect or webhook, 12). Duplicate callbacks find the order
// already placed and return it.
func (s *Service) Paid(ctx context.Context, token string, payment PaymentResult) (uuid.UUID, error) {
	var order uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := loadCheckout(ctx, tx, token, true)
		if err != nil {
			return err
		}
		if c.Status == "completed" && c.CompletedOrderID != nil {
			order = *c.CompletedOrderID
			return nil
		}
		if c.Status != "processing" {
			return errs.Conflict("checkout_not_processing", "This checkout isn't waiting for a payment.")
		}
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT pricing FROM checkouts WHERE id = $1`, c.ID).Scan(&raw); err != nil {
			return err
		}
		var b Breakdown
		if err := json.Unmarshal(raw, &b); err != nil {
			return err
		}
		order, err = s.finish(ctx, tx, c, b, &payment)
		return err
	})
	return order, err
}

// PaymentFailed reopens a processing checkout (declined card, cancelled
// redirect): its holds are released so the buyer can try again.
func (s *Service) PaymentFailed(ctx context.Context, token string) error {
	return s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := loadCheckout(ctx, tx, token, true)
		if err != nil {
			return err
		}
		if c.Status != "processing" {
			return nil
		}
		if err := releasePreorders(ctx, tx, c.ID); err != nil {
			return err
		}
		if err := s.inventory.Release(ctx, tx, c.ID); err != nil {
			return err
		}
		if err := s.shipping.ReleaseSlot(ctx, tx, c.Token); err != nil {
			return err
		}
		if s.giftCards != nil && len(c.GiftCards) > 0 {
			if err := s.giftCards.Release(ctx, tx, c.ID); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE checkouts SET status = 'open' WHERE id = $1`, c.ID)
		return err
	})
}

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// billingOf is the billing address, or the shipping address when it's the same.
func billingOf(c *Checkout) *address.Address {
	if c.BillingSame && c.DeliveryMethod == "shipping" && c.ShippingAddress != nil {
		return c.ShippingAddress
	}
	if c.BillingAddress != nil {
		return c.BillingAddress
	}
	return c.ShippingAddress
}

// buyerPhone: the contact phone, else the shipping address's.
func buyerPhone(c *Checkout) string {
	if p := strings.TrimSpace(c.Phone); p != "" {
		return p
	}
	if c.ShippingAddress != nil {
		return strings.TrimSpace(c.ShippingAddress.Phone)
	}
	return ""
}

// buyerTags: the tags of the customer buying, known by account, email or
// phone (a guest who refused cash on delivery before is still known).
func buyerTags(ctx context.Context, tx db.TenantTx, c *Checkout) ([]string, error) {
	if c.CustomerID == nil && c.Email == "" && c.Phone == "" {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT lower(t.tag) FROM customer_tags t JOIN customers cu ON cu.store_id = t.store_id AND cu.id = t.customer_id
		WHERE cu.id = $1 OR ($2 <> '' AND cu.email = $2::citext) OR ($3 <> '' AND cu.phone = $3)`, c.CustomerID, c.Email, c.Phone)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
