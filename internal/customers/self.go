package customers

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/customers/customersdb"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// Self-service for a signed-in buyer (storefront /account). Every query is
// keyed by the session's customer id, so changing an id in the URL can never
// reach another customer's data (specs 10 §9).

// Profile is what a buyer sees about themselves.
type Profile struct {
	ID                    uuid.UUID `json:"id"`
	Email                 *string   `json:"email"`
	Phone                 *string   `json:"phone"`
	FirstName             string    `json:"first_name"`
	LastName              string    `json:"last_name"`
	Locale                string    `json:"locale"`
	AcceptsEmailMarketing bool      `json:"accepts_email_marketing"`
	AcceptsSMSMarketing   bool      `json:"accepts_sms_marketing"`
	OrdersCount           int       `json:"orders_count"`
	Addresses             []Address `json:"addresses"`
}

func (s *Service) self(ctx context.Context, q *customersdb.Queries, sess Session) (customersdb.Customer, error) {
	c, err := q.GetCustomer(ctx, sess.CustomerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrSignedOut
	}
	if err != nil {
		return c, err
	}
	if c.State == customersdb.CustomerStateDisabled {
		return c, ErrSignedOut
	}
	return c, nil
}

func (s *Service) Me(ctx context.Context, sess Session) (Profile, error) {
	var out Profile
	err := s.inStore(ctx, func(_ db.TenantTx, q *customersdb.Queries) error {
		c, err := s.self(ctx, q, sess)
		if err != nil {
			return err
		}
		addrs, err := q.ListAddresses(ctx, c.ID)
		if err != nil {
			return err
		}
		out = Profile{ID: c.ID, Email: c.Email, Phone: c.Phone, FirstName: c.FirstName, LastName: c.LastName, Locale: c.Locale,
			AcceptsEmailMarketing: c.EmailMarketingState == "subscribed", AcceptsSMSMarketing: c.SmsMarketingState == "subscribed",
			OrdersCount: int(c.OrdersCount), Addresses: make([]Address, len(addrs))}
		for i, a := range addrs {
			out.Addresses[i] = addressView(a, true)
		}
		return nil
	})
	return out, err
}

type ProfileInput struct {
	FirstName             *string `json:"first_name"`
	LastName              *string `json:"last_name"`
	Phone                 *string `json:"phone"`
	Locale                *string `json:"locale"`
	AcceptsEmailMarketing *bool   `json:"accepts_email_marketing"`
	AcceptsSMSMarketing   *bool   `json:"accepts_sms_marketing"`
}

func consentFrom(b *bool) *ConsentInput {
	if b == nil {
		return nil
	}
	if *b {
		return &ConsentInput{State: "subscribed", OptInLevel: "single_opt_in"}
	}
	return &ConsentInput{State: "unsubscribed", OptInLevel: "single_opt_in"}
}

// UpdateMe edits the buyer's profile. Email changes go through the store
// (they are the sign-in identity).
func (s *Service) UpdateMe(ctx context.Context, sess Session, in ProfileInput, c Client) (Profile, error) {
	ci := CustomerInput{FirstName: in.FirstName, LastName: in.LastName, Phone: in.Phone, Locale: in.Locale,
		EmailMarketing: consentFrom(in.AcceptsEmailMarketing), SMSMarketing: consentFrom(in.AcceptsSMSMarketing), Source: "account", IP: ipPtr(c.IP)}
	if err := validate(&ci); err != nil {
		return Profile{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		cur, err := s.self(ctx, q, sess)
		if err != nil {
			return err
		}
		actx := customerActor(ctx, cur.ID, cur.FirstName)
		p := customersdb.UpdateCustomerParams{ID: cur.ID, Email: cur.Email, Phone: cur.Phone, FirstName: cur.FirstName, LastName: cur.LastName,
			Locale: cur.Locale, State: cur.State, Note: cur.Note, TaxExempt: cur.TaxExempt, TaxExemptions: cur.TaxExemptions}
		if in.Phone != nil {
			_, ph, err := contact(ctx, nil, in.Phone)
			if err != nil {
				return err
			}
			if ph == nil && p.Email == nil {
				return errNeedsContact
			}
			p.Phone = ph
		}
		if in.FirstName != nil {
			p.FirstName = clean(*in.FirstName, 255)
		}
		if in.LastName != nil {
			p.LastName = clean(*in.LastName, 255)
		}
		if in.Locale != nil {
			p.Locale = *in.Locale
		}
		if _, err := q.UpdateCustomer(ctx, p); err != nil {
			return duplicateErr(err)
		}
		if err := s.applyConsents(actx, tx, q, cur.ID, ci); err != nil {
			return err
		}
		if err := s.record(actx, tx, cur.ID, "account.profile_updated", nil); err != nil {
			return err
		}
		return s.emit(actx, tx, "customer.updated", cur.ID, nil)
	})
	if err != nil {
		return Profile{}, err
	}
	return s.Me(ctx, sess)
}

func (s *Service) withSelf(ctx context.Context, sess Session, fn func(tx db.TenantTx, q *customersdb.Queries, c customersdb.Customer) error) error {
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		c, err := s.self(ctx, q, sess)
		if err != nil {
			return err
		}
		return fn(tx, q, c)
	})
}

func (s *Service) AddMyAddress(ctx context.Context, sess Session, in AddressInput) (Address, error) {
	var out Address
	err := s.withSelf(ctx, sess, func(tx db.TenantTx, q *customersdb.Queries, c customersdb.Customer) error {
		a, err := s.addAddress(ctx, tx, q, c.ID, in)
		if err != nil {
			return err
		}
		out = addressView(a, true)
		return s.record(customerActor(ctx, c.ID, c.FirstName), tx, c.ID, "address.added", nil)
	})
	return out, err
}

func (s *Service) UpdateMyAddress(ctx context.Context, sess Session, addressID uuid.UUID, in AddressInput) (Address, error) {
	var out Address
	err := s.withSelf(ctx, sess, func(tx db.TenantTx, q *customersdb.Queries, c customersdb.Customer) error {
		a, err := s.updateAddress(ctx, q, c.ID, addressID, in)
		if err != nil {
			return err
		}
		out = addressView(a, true)
		return s.record(customerActor(ctx, c.ID, c.FirstName), tx, c.ID, "address.updated", nil)
	})
	return out, err
}

func (s *Service) DeleteMyAddress(ctx context.Context, sess Session, addressID uuid.UUID) error {
	return s.withSelf(ctx, sess, func(tx db.TenantTx, q *customersdb.Queries, c customersdb.Customer) error {
		if err := deleteAddress(ctx, q, c.ID, addressID); err != nil {
			return err
		}
		return s.record(customerActor(ctx, c.ID, c.FirstName), tx, c.ID, "address.deleted", nil)
	})
}

func (s *Service) SetMyDefaultAddress(ctx context.Context, sess Session, addressID uuid.UUID) error {
	return s.withSelf(ctx, sess, func(_ db.TenantTx, q *customersdb.Queries, c customersdb.Customer) error {
		if _, err := q.GetAddress(ctx, customersdb.GetAddressParams{CustomerID: c.ID, ID: addressID}); errors.Is(err, pgx.ErrNoRows) {
			return ErrAddressNotFound
		}
		return setDefault(ctx, q, c.ID, addressID)
	})
}

// MyOrder is one of the buyer's orders (the account page renders more).
type MyOrder struct {
	ID                uuid.UUID `json:"id"`
	Name              string    `json:"name"`
	ProcessedAt       time.Time `json:"processed_at"`
	Currency          string    `json:"currency"`
	Total             string    `json:"total"`
	FinancialStatus   string    `json:"financial_status"`
	FulfillmentStatus string    `json:"fulfillment_status"`
	Cancelled         bool      `json:"cancelled"`
	StatusURL         string    `json:"status_url"`
}

// MyOrders lists the buyer's latest orders.
func (s *Service) MyOrders(ctx context.Context, sess Session) ([]MyOrder, error) {
	out := []MyOrder{}
	err := s.withSelf(ctx, sess, func(tx db.TenantTx, _ *customersdb.Queries, c customersdb.Customer) error {
		rows, err := tx.Query(ctx, `SELECT id, name, processed_at, currency, total, financial_status::text, fulfillment_status::text,
			cancelled_at IS NOT NULL, token FROM orders WHERE customer_id = $1 ORDER BY processed_at DESC LIMIT 100`, c.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o MyOrder
			var total int64
			var token string
			if err := rows.Scan(&o.ID, &o.Name, &o.ProcessedAt, &o.Currency, &total, &o.FinancialStatus, &o.FulfillmentStatus, &o.Cancelled, &token); err != nil {
				return err
			}
			if m, err := money.New(total, o.Currency); err == nil {
				o.Total = m.Decimal()
			}
			o.StatusURL = "/orders/" + token
			out = append(out, o)
		}
		return rows.Err()
	})
	return out, err
}

// RequestMyData records a data export or erasure request for the store to
// handle (specs 10 §3, 34).
func (s *Service) RequestMyData(ctx context.Context, sess Session, kind string) (PrivacyRequest, error) {
	if kind != "export" && kind != "erase" {
		return PrivacyRequest{}, fieldErr("kind", "invalid", "Choose export or erase.")
	}
	var out PrivacyRequest
	err := s.withSelf(ctx, sess, func(tx db.TenantTx, q *customersdb.Queries, c customersdb.Customer) error {
		if _, err := q.PendingPrivacyRequest(ctx, customersdb.PendingPrivacyRequestParams{CustomerID: c.ID, Kind: kind}); err == nil {
			return errs.Conflict("request_pending", "You already have a request in progress.")
		}
		actx := customerActor(ctx, c.ID, c.FirstName)
		r, err := s.newPrivacyRequest(actx, tx, q, c.ID, kind, "customer", "pending")
		if err != nil {
			return err
		}
		out = r
		name := displayName(c.FirstName, c.LastName, c.Email, c.Phone)
		// The worker tells the owner (the storefront has no staff services).
		return s.emit(actx, tx, "customer.data_requested", c.ID, map[string]any{"kind": kind, "request_id": r.ID.String(), "customer_name": name})
	})
	return out, err
}

// CheckoutCustomer is what checkout (11) prefills and needs for pricing.
type CheckoutCustomer struct {
	ID             uuid.UUID
	Email          string
	Phone          string
	FirstName      string
	LastName       string
	TaxExempt      bool
	DefaultAddress *address.Address
	Addresses      []address.Address
}

// CheckoutCustomerIn loads a signed-in buyer inside tx (nil when gone).
func (s *Service) CheckoutCustomerIn(ctx context.Context, tx db.TenantTx, id uuid.UUID) (*CheckoutCustomer, error) {
	q := customersdb.New(tx)
	c, err := q.GetCustomer(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if c.DeletedAt != nil || c.ErasedAt != nil || c.State == customersdb.CustomerStateDisabled {
		return nil, nil
	}
	out := &CheckoutCustomer{ID: c.ID, FirstName: c.FirstName, LastName: c.LastName, TaxExempt: c.TaxExempt}
	if c.Email != nil {
		out.Email = *c.Email
	}
	if c.Phone != nil {
		out.Phone = *c.Phone
	}
	addrs, err := q.ListAddresses(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		v := addressView(a, true)
		out.Addresses = append(out.Addresses, v.Address)
		if v.IsDefault {
			d := v.Address
			out.DefaultAddress = &d
		}
	}
	return out, nil
}
