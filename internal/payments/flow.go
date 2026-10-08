package payments

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/checkout"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/money"
)

// ---------- checkout.Payments ----------

// Methods lists what this checkout can pay with.
func (s *Service) Methods(ctx context.Context, tx db.TenantTx, in checkout.MethodsInput) ([]checkout.PaymentMethod, error) {
	ps, err := loadProviders(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []checkout.PaymentMethod
	if p, ok := ps[ProviderSkipCash]; ok && p.Enabled && len(p.credsEnc) > 0 && in.Currency == "QAR" {
		out = append(out, checkout.PaymentMethod{Handle: ProviderSkipCash, Kind: "redirect", Title: "Credit / debit card",
			Description: "You'll be redirected to SkipCash to pay securely.", Icons: []string{"visa", "mastercard"}})
	}
	if p, ok := ps[ProviderCOD]; ok && p.Enabled {
		var c CODSettings
		_ = json.Unmarshal(p.Settings, &c)
		if m, ok := codMethod(c, in); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

// codMethod applies the order limits and works out the fee.
func codMethod(c CODSettings, in checkout.MethodsInput) (checkout.PaymentMethod, bool) {
	if c.MinTotal != "" {
		if minT, err := amount(c.MinTotal, in.Currency); err == nil && in.Total < minT {
			return checkout.PaymentMethod{}, false
		}
	}
	if c.MaxTotal != "" {
		if maxT, err := amount(c.MaxTotal, in.Currency); err == nil && maxT > 0 && in.Total > maxT {
			return checkout.PaymentMethod{}, false
		}
	}
	m := checkout.PaymentMethod{Handle: ProviderCOD, Kind: "cod", Title: "Cash on Delivery (COD)", Description: c.Instructions,
		FeeTitle: "Cash on delivery fee"}
	switch c.FeeType {
	case "fixed":
		if f, err := amount(c.Fee, in.Currency); err == nil {
			m.Fee = f
		}
	case "percent":
		if bps, err := parsePercent(c.Fee); err == nil {
			m.Fee = (in.Total*bps + 5000) / 10000
		}
	}
	return m, true
}

// Start records the attempt and starts the payment. Cash on delivery has
// nothing to collect online: the order is placed with payment pending.
// SkipCash returns its hosted payment page to redirect to.
func (s *Service) Start(ctx context.Context, tx db.TenantTx, req checkout.PaymentRequest) (checkout.PaymentStart, error) {
	ps, err := loadProviders(ctx, tx)
	if err != nil {
		return checkout.PaymentStart{}, err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM payment_attempts WHERE checkout_id = $1`, req.CheckoutID).Scan(&n); err != nil {
		return checkout.PaymentStart{}, err
	}
	attempt := ids.New()
	key := req.Token + ":" + strconv.Itoa(n+1)
	switch req.Method {
	case ProviderCOD:
		if _, err := tx.Exec(ctx, `INSERT INTO payment_attempts (store_id, id, checkout_id, checkout_token, provider, method, amount, currency, idempotency_key)
			VALUES ($1, $2, $3, $4, 'cod', 'cod', $5, $6, $7)`, tx.StoreID(), attempt, req.CheckoutID, req.Token, req.Amount, req.Currency, key); err != nil {
			return checkout.PaymentStart{}, err
		}
		return checkout.PaymentStart{Payment: &checkout.PaymentResult{Method: ProviderCOD, Status: "pending", Amount: req.Amount, AttemptID: attempt}}, nil

	case ProviderSkipCash:
		p := ps[ProviderSkipCash]
		creds, err := s.skipCashCreds(tx.StoreID(), p)
		if err != nil {
			return checkout.PaymentStart{}, err
		}
		test := p.TestMode || current(ctx).Development
		m, err := money.New(req.Amount, req.Currency)
		if err != nil {
			return checkout.PaymentStart{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO payment_attempts (store_id, id, checkout_id, checkout_token, provider, method, amount, currency, test, idempotency_key)
			VALUES ($1, $2, $3, $4, 'skipcash', 'card', $5, $6, $7, $8)`, tx.StoreID(), attempt, req.CheckoutID, req.Token, req.Amount, req.Currency, test, key); err != nil {
			return checkout.PaymentStart{}, err
		}
		ref, payURL, err := s.skipcash.Create(ctx, creds, test, SkipCashPayment{Amount: m.Decimal(), FirstName: cmpOr(req.FirstName, "Customer"),
			LastName: cmpOr(req.LastName, "-"), Phone: req.Phone, Email: req.Email, Street: cmpOr(req.Street, "-"), City: cmpOr(req.City, "-"),
			State: cmpOr(req.State, cmpOr(req.City, "-")), Country: cmpOr(req.Country, "QA"), PostalCode: req.Zip, TransactionID: attempt.String()})
		if err != nil {
			s.log.WarnContext(ctx, "skipcash payment creation failed", "store_id", tx.StoreID(), "error", err)
			return checkout.PaymentStart{}, errs.Unavailable("payment_unavailable", "Card payments aren't available right now. Try again or choose another payment method.", err)
		}
		session, _ := json.Marshal(map[string]string{"pay_url": payURL})
		if _, err := tx.Exec(ctx, `UPDATE payment_attempts SET gateway_ref = $2, gateway_session = $3 WHERE id = $1`, attempt, ref, session); err != nil {
			return checkout.PaymentStart{}, err
		}
		return checkout.PaymentStart{RedirectURL: payURL}, nil
	}
	return checkout.PaymentStart{}, errs.Invalid("invalid_payment_method", "Choose a payment method.")
}

func cmpOr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// RecordOrderPayment writes the order's first transaction once the order
// exists (checkout calls it in the same transaction).
func (s *Service) RecordOrderPayment(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, c checkout.Completed) error {
	p := c.Payment
	if p == nil {
		return nil
	}
	var provider, method, ref string
	var test bool
	if err := tx.QueryRow(ctx, `SELECT provider, method, coalesce(gateway_ref, ''), test FROM payment_attempts WHERE id = $1`, p.AttemptID).
		Scan(&provider, &method, &ref, &test); err != nil {
		return err
	}
	status := "success"
	if p.Status == "pending" { // cash on delivery: collected on delivery (13 marks it paid)
		status = "pending"
	}
	if _, err := tx.Exec(ctx, `UPDATE payment_attempts SET order_id = $2 WHERE id = $1`, p.AttemptID, orderID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, attempt_id, kind, status, provider, method, amount, currency,
		gateway_ref, test, actor, idempotency_key) VALUES ($1, $2, $3, $4, 'sale', $5, $6, $7, $8, $9, nullif($10, ''), $11, 'checkout', $12)
		ON CONFLICT (store_id, idempotency_key) DO NOTHING`,
		tx.StoreID(), ids.New(), orderID, p.AttemptID, status, provider, method, p.Amount, c.Checkout.Currency, ref, test, "sale:"+p.AttemptID.String())
	return err
}

// ---------- confirmation ----------

// Confirm settles a SkipCash payment by asking SkipCash (never trusting what
// the browser or a webhook says). Paid: the checkout completes into an
// order; failed or cancelled: the checkout reopens. Safe to call any number
// of times from the return URL, the webhook and the reconciliation job.
func (s *Service) Confirm(ctx context.Context, storeID uuid.UUID, ref string) (token, state string, err error) {
	if ctx, err = s.forStore(ctx, storeID); err != nil {
		return "", "", err
	}
	var attemptID uuid.UUID
	var amountMinor int64
	var currency, status string
	var orderID *uuid.UUID
	var creds SkipCashCredentials
	var test bool
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		err := tx.QueryRow(ctx, `SELECT id, checkout_token, amount, currency, status, order_id, test FROM payment_attempts
			WHERE provider = 'skipcash' AND gateway_ref = $1`, ref).Scan(&attemptID, &token, &amountMinor, &currency, &status, &orderID, &test)
		if noRows(err) {
			return errs.NotFound("payment_not_found", "Payment not found.")
		}
		if err != nil {
			return err
		}
		ps, err := loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		creds, err = s.skipCashCreds(storeID, ps[ProviderSkipCash])
		return err
	})
	if err != nil {
		return "", "", err
	}
	if orderID != nil {
		return token, "paid", nil // already done
	}
	if status == "failed" || status == "cancelled" || status == "expired" {
		return token, "failed", nil
	}
	st, err := s.skipcash.Status(ctx, creds, test, ref)
	if err != nil {
		return token, "", err
	}
	switch st.State {
	case "paid":
		// The amount must be what we asked for.
		paid, perr := money.Parse(st.Amount, currency)
		if perr != nil || paid.Amount != amountMinor {
			s.log.ErrorContext(ctx, "skipcash amount mismatch", "store_id", storeID, "ref", ref, "amount", st.Amount)
			return token, "", errs.Conflict("amount_mismatch", "The payment amount doesn't match the order.")
		}
		if err := s.setAttempt(ctx, storeID, attemptID, "captured", st.Raw, "", ""); err != nil {
			return token, "", err
		}
		if _, err := s.checkout.Paid(ctx, token, checkout.PaymentResult{Method: ProviderSkipCash, Status: "paid", Reference: ref,
			Amount: amountMinor, AttemptID: attemptID}); err != nil {
			return token, "", err
		}
		return token, "paid", nil
	case "failed", "cancelled":
		if err := s.setAttempt(ctx, storeID, attemptID, st.State, st.Raw, st.State, "The payment was "+st.State+" at SkipCash."); err != nil {
			return token, "", err
		}
		return token, "failed", s.checkout.PaymentFailed(ctx, token)
	}
	return token, "pending", nil
}

func (s *Service) setAttempt(ctx context.Context, storeID, id uuid.UUID, status string, raw map[string]any, code, msg string) error {
	session, _ := json.Marshal(raw)
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE payment_attempts SET status = $2, gateway_session = gateway_session || $3::jsonb,
			failure_code = nullif($4, ''), failure_message = nullif($5, '') WHERE id = $1 AND order_id IS NULL`, id, status, session, code, msg)
		if err != nil {
			return err
		}
		return audit.Write(audit.WithActor(ctx, audit.Actor{Type: "system", Name: "payments"}), tx,
			audit.Entry{Action: "payment.attempt_" + status, ResourceType: "payment_attempt", ResourceID: id.String()})
	})
}

// Reconcile settles a store's SkipCash payments that are still pending:
// polled until final; after an hour without a result they expire and the
// checkout reopens (its stock and slot holds are released).
func (s *Service) Reconcile(ctx context.Context, storeID uuid.UUID, ref string, createdAt time.Time) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	token, state, err := s.Confirm(ctx, storeID, ref)
	if err != nil {
		var ge *GatewayError
		if !errors.As(err, &ge) {
			return err
		}
	}
	if state == "pending" && time.Since(createdAt) > time.Hour {
		var id uuid.UUID
		if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
			return tx.QueryRow(ctx, `SELECT id FROM payment_attempts WHERE gateway_ref = $1`, ref).Scan(&id)
		}); err != nil {
			return err
		}
		if err := s.setAttempt(ctx, storeID, id, "expired", map[string]any{}, "expired", "No result from SkipCash within an hour."); err != nil {
			return err
		}
		return s.checkout.PaymentFailed(ctx, token)
	}
	return nil
}
