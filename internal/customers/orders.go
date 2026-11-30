package customers

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/customers/customersdb"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// OrderBuyer is who placed an order (module 13). Sooquna attaches every
// order to a customer, creating one from the checkout's contact details.
type OrderBuyer struct {
	CustomerID       *uuid.UUID // signed in
	Email, Phone     string
	FirstName        string
	LastName         string
	Address          *address.Address
	AcceptsMarketing bool
	// AcceptsSMS: the checkout's phone marketing box was ticked; WhatsApp
	// too when its label offered WhatsApp (store feature whatsapp_broadcasts).
	AcceptsSMS, AcceptsWhatsApp bool
}

// phoneConsents subscribes a buyer who ticked the phone marketing box at
// checkout (fresh consent, so it also renews an earlier unsubscribe).
func (b OrderBuyer) phoneConsents(in *CustomerInput) {
	sub := func() *ConsentInput { return &ConsentInput{State: "subscribed", OptInLevel: "single_opt_in"} }
	if b.AcceptsSMS {
		in.SMSMarketing = sub()
	}
	if b.AcceptsWhatsApp {
		in.WhatsAppMarketing = sub()
	}
}

// CustomerForOrder finds (by id, email, then phone) or creates the buyer
// inside the order transaction. Returns nil when there's no contact at all.
func (s *Service) CustomerForOrder(ctx context.Context, tx db.TenantTx, b OrderBuyer) (*uuid.UUID, error) {
	q := customersdb.New(tx)
	if b.CustomerID != nil {
		if c, err := q.GetCustomer(ctx, *b.CustomerID); err == nil && c.DeletedAt == nil && c.ErasedAt == nil {
			return &c.ID, s.existingPhoneConsents(ctx, tx, q, c, b)
		}
	}
	email, ph, err := contact(ctx, strPtr(b.Email), strPtr(b.Phone))
	if err != nil {
		email, ph = nil, nil // a malformed contact never blocks an order
	}
	if email != nil {
		if c, err := q.CustomerByEmail(ctx, email); err == nil {
			return &c.ID, s.existingPhoneConsents(ctx, tx, q, c, b)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	if ph != nil {
		if c, err := q.CustomerByPhone(ctx, ph); err == nil {
			return &c.ID, s.existingPhoneConsents(ctx, tx, q, c, b)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	if email == nil && ph == nil {
		return nil, nil
	}
	in := CustomerInput{Email: email, Phone: ph, FirstName: strPtr(b.FirstName), LastName: strPtr(b.LastName), Source: "checkout"}
	if b.AcceptsMarketing && email != nil {
		in.EmailMarketing = &ConsentInput{State: "subscribed", OptInLevel: "single_opt_in"}
	}
	if ph != nil {
		b.phoneConsents(&in)
	}
	// An address the customer form rejects never blocks an order: it's
	// checked first (a failed create can't be retried in this transaction).
	if b.Address != nil && b.Address.CountryCode != "" {
		ai := AddressInput{Address: *b.Address, Default: true}
		if s.checkAddress(ctx, &ai) == nil {
			in.Addresses = []AddressInput{ai}
		}
	}
	c, err := s.create(ctx, tx, q, in)
	if err != nil {
		return nil, err
	}
	return &c.ID, nil
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// RecordOrder updates the customer's order stats (segments use them).
func (s *Service) RecordOrder(ctx context.Context, tx db.TenantTx, id uuid.UUID, total int64, at time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE customers SET orders_count = orders_count + 1, total_spent = total_spent + $2,
		first_order_at = coalesce(first_order_at, $3), last_order_at = greatest(coalesce(last_order_at, $3), $3) WHERE id = $1`, id, total, at)
	if err != nil {
		return err
	}
	return s.emit(ctx, tx, "customer.updated", id, nil)
}

// AdjustSpent subtracts refunds (and cancellations) from the total spent.
func (s *Service) AdjustSpent(ctx context.Context, tx db.TenantTx, id uuid.UUID, delta int64) error {
	_, err := tx.Exec(ctx, `UPDATE customers SET total_spent = greatest(total_spent + $2, 0) WHERE id = $1`, id, delta)
	return err
}

// NewsletterSignup subscribes an email from a storefront form (Sooquna's
// "customer" form): an existing customer is opted in, a new one is created.
func (s *Service) NewsletterSignup(ctx context.Context, tx db.TenantTx, email string, tags []string) error {
	e, _, err := contact(ctx, strPtr(email), nil)
	if err != nil || e == nil {
		return fieldErr("email", "invalid", "Enter a valid email address.")
	}
	q := customersdb.New(tx)
	consent := &ConsentInput{State: "subscribed", OptInLevel: "single_opt_in"}
	c, err := q.CustomerByEmail(ctx, e)
	if err == nil {
		if c.EmailMarketingState == "subscribed" {
			return nil
		}
		return s.applyConsents(ctx, tx, q, c.ID, CustomerInput{EmailMarketing: consent, Source: "form"})
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	in := CustomerInput{Email: e, EmailMarketing: consent, Source: "form"}
	if len(tags) > 0 {
		in.Tags = &tags
	}
	_, err = s.create(ctx, tx, q, in)
	return err
}

// EnsureByEmail returns the customer with this email, adding one (no
// marketing consent) if there's none: a referred friend (specs-v2/50).
func (s *Service) EnsureByEmail(ctx context.Context, tx db.TenantTx, email, source string) (uuid.UUID, bool, error) {
	e, _, err := contact(ctx, strPtr(email), nil)
	if err != nil || e == nil {
		return uuid.Nil, false, fieldErr("email", "invalid", "Enter a valid email address.")
	}
	q := customersdb.New(tx)
	c, err := q.CustomerByEmail(ctx, e)
	if err == nil {
		return c.ID, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, err
	}
	out, err := s.create(ctx, tx, q, CustomerInput{Email: e, Source: source})
	return out.ID, err == nil, err
}

// UnsubscribeEmail records an email marketing unsubscribe (campaign links,
// one-click List-Unsubscribe).
func (s *Service) UnsubscribeEmail(ctx context.Context, tx db.TenantTx, customerID uuid.UUID) error {
	q := customersdb.New(tx)
	return s.applyConsents(ctx, tx, q, customerID, CustomerInput{EmailMarketing: &ConsentInput{State: "unsubscribed", OptInLevel: "single_opt_in"},
		Source: "form"})
}

// existingPhoneConsents records phone marketing consent given at checkout
// by a known customer (with a phone on file), unless already subscribed.
func (s *Service) existingPhoneConsents(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, c customersdb.Customer, b OrderBuyer) error {
	if c.Phone == nil || (!b.AcceptsSMS && !b.AcceptsWhatsApp) {
		return nil
	}
	in := CustomerInput{Source: "checkout"}
	b.AcceptsSMS = b.AcceptsSMS && c.SmsMarketingState != "subscribed"
	b.AcceptsWhatsApp = b.AcceptsWhatsApp && c.WhatsappMarketingState != "subscribed"
	b.phoneConsents(&in)
	if in.SMSMarketing == nil && in.WhatsAppMarketing == nil {
		return nil
	}
	return s.applyConsents(ctx, tx, q, c.ID, in)
}

// UnsubscribeWhatsApp records a customer's "STOP" reply on WhatsApp (in
// the webhook's transaction). It reports whether anyone was subscribed.
func (s *Service) UnsubscribeWhatsApp(ctx context.Context, tx db.TenantTx, phone string) (bool, error) {
	q := customersdb.New(tx)
	c, err := q.CustomerByPhone(ctx, &phone)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || c.WhatsappMarketingState != "subscribed" {
		return false, err
	}
	return true, s.applyConsents(audit.WithActor(ctx, audit.Actor{Type: "customer", ID: c.ID.String(), Name: "WhatsApp reply"}), tx, q, c.ID,
		CustomerInput{Source: "whatsapp", WhatsAppMarketing: &ConsentInput{State: "unsubscribed", OptInLevel: "single_opt_in"}})
}
