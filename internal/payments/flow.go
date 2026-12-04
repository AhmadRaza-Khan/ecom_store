package payments

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/phone"
)

// ---------- checkout.Payments ----------

// Methods lists what this checkout can pay with: the active card provider,
// pay-later providers, then manual methods.
func (s *Service) Methods(ctx context.Context, tx db.TenantTx, in checkout.MethodsInput) ([]checkout.PaymentMethod, error) {
	ps, err := loadProviders(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []checkout.PaymentMethod
	for _, name := range gatewayOrder {
		p, ok := ps[name]
		if !ok || !p.Enabled || len(p.credsEnc) == 0 {
			continue
		}
		info := s.gateways[name].Info()
		if !s.platformAllows(ctx, name) || !slices.Contains(info.Currencies, in.Currency) || (info.MinAmount > 0 && in.Total < info.MinAmount) ||
			(info.MaxAmount > 0 && in.Total > info.MaxAmount) {
			continue
		}
		out = append(out, checkout.PaymentMethod{Handle: name, Kind: "redirect", Title: info.Title, Description: info.Description, Icons: info.Methods})
	}
	if p, ok := ps[ProviderCOD]; ok && p.Enabled {
		var c CODSettings
		_ = json.Unmarshal(p.Settings, &c)
		offer, err := s.codAllowed(ctx, tx, c, in)
		if err != nil {
			return nil, err
		}
		if m, ok := codMethod(c, in); ok && offer {
			out = append(out, m)
		}
	}
	for _, name := range []string{ProviderBank, ProviderManual} {
		if p, ok := ps[name]; ok && p.Enabled {
			var m ManualSettings
			_ = json.Unmarshal(p.Settings, &m)
			title := m.Name
			if name == ProviderBank {
				title = "Bank transfer"
			}
			out = append(out, checkout.PaymentMethod{Handle: name, Kind: "manual", Title: title, Description: m.Instructions})
		}
	}
	return out, nil
}

// codAllowed applies the cash-on-delivery rules that need more than the
// cart (specs 12 §3): the countries it's offered in, and the open COD
// orders a phone may have.
func (s *Service) codAllowed(ctx context.Context, tx db.TenantTx, c CODSettings, in checkout.MethodsInput) (bool, error) {
	if len(c.Countries) > 0 && in.DeliveryMethod != "pickup" && in.Country != "" &&
		!slices.ContainsFunc(c.Countries, func(cc string) bool { return strings.EqualFold(cc, in.Country) }) {
		return false, nil
	}
	if c.MaxOpenPerPhone <= 0 || strings.TrimSpace(in.Phone) == "" {
		return true, nil
	}
	n, err := openCODOrders(ctx, tx, in.Phone, current(ctx).Country, c.MaxOpenPerPhone)
	return n < c.MaxOpenPerPhone, err
}

// openCODOrders counts the cash-on-delivery orders not yet paid, cancelled
// or closed for a phone (up to limit). Orders keep the phone as the buyer
// typed it, so the last 8 digits narrow the search and the numbers are
// compared normalized.
func openCODOrders(ctx context.Context, tx db.TenantTx, raw, region string, limit int) (int, error) {
	want, err := phone.Normalize(raw, region)
	if err != nil || want == "" {
		return 0, nil //nolint:nilerr // an unreadable phone has no orders to count; checkout validates it separately
	}
	digits := onlyDigits(want)
	if len(digits) > 8 {
		digits = digits[len(digits)-8:]
	}
	rows, err := tx.Query(ctx, `SELECT coalesce(nullif(phone, ''), shipping_address->>'phone', '') FROM orders
		WHERE payment_method = 'cod' AND financial_status = 'pending' AND state = 'open' AND cancelled_at IS NULL
		  AND right(regexp_replace(coalesce(nullif(phone, ''), shipping_address->>'phone', ''), '[^0-9]', '', 'g'), 8) = $1
		ORDER BY created_at DESC LIMIT 500`, digits)
	if err != nil {
		return 0, err
	}
	phones, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range phones {
		if got, err := phone.Normalize(p, region); err == nil && got == want {
			if n++; n >= limit {
				break
			}
		}
	}
	return n, nil
}

func onlyDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// codMethod applies the order limits and works out the fee.
func codMethod(c CODSettings, in checkout.MethodsInput) (checkout.PaymentMethod, bool) {
	for _, tag := range c.BlockedTags {
		if slices.Contains(in.CustomerTags, strings.ToLower(tag)) {
			return checkout.PaymentMethod{}, false
		}
	}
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

// Start records the attempt and starts the payment. Manual methods (cash on
// delivery, bank transfer…) have nothing to collect online: the order is
// placed with payment pending. A provider returns its page to go to.
func (s *Service) Start(ctx context.Context, tx db.TenantTx, req checkout.PaymentRequest) (checkout.PaymentStart, error) {
	ps, err := loadProviders(ctx, tx)
	if err != nil {
		return checkout.PaymentStart{}, err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM payment_attempts WHERE checkout_id = $1 OR draft_order_id = $2 OR change_request_id = $3
		OR balance_request_id = $4 OR offer_view_id = $5`, req.CheckoutID, req.DraftOrderID, req.ChangeRequestID, req.BalanceRequestID,
		req.OfferViewID).Scan(&n); err != nil {
		return checkout.PaymentStart{}, err
	}
	var checkoutID *uuid.UUID
	switch {
	case req.ChangeRequestID != nil || req.BalanceRequestID != nil || req.OfferViewID != nil:
		if slices.Contains(manualProviders, req.Method) {
			return checkout.PaymentStart{}, errs.Invalid("invalid_payment_method", "Choose a payment method.")
		}
	case req.DraftOrderID == nil:
		checkoutID = &req.CheckoutID
	case slices.Contains(manualProviders, req.Method):
		return checkout.PaymentStart{}, errs.Invalid("invalid_payment_method", "Choose a payment method.")
	}
	attempt := ids.New()
	key := req.Token + ":" + strconv.Itoa(n+1)
	if slices.Contains(manualProviders, req.Method) {
		if p, ok := ps[req.Method]; !ok || !p.Enabled {
			return checkout.PaymentStart{}, errs.Invalid("invalid_payment_method", "Choose a payment method.")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO payment_attempts (store_id, id, checkout_id, checkout_token, provider, method, amount, currency, idempotency_key)
			VALUES ($1, $2, $3, $4, $5, $5, $6, $7, $8)`, tx.StoreID(), attempt, checkoutID, req.Token, req.Method, req.Amount, req.Currency, key); err != nil {
			return checkout.PaymentStart{}, err
		}
		return checkout.PaymentStart{Payment: &checkout.PaymentResult{Method: req.Method, Status: "pending", Amount: req.Amount, AttemptID: attempt}}, nil
	}

	g, ok := s.gateways[req.Method]
	p, enabled := ps[req.Method]
	if !ok || !enabled || !p.Enabled {
		return checkout.PaymentStart{}, errs.Invalid("invalid_payment_method", "Choose a payment method.")
	}
	creds, err := s.creds(ctx, tx.StoreID(), p)
	if err != nil {
		return checkout.PaymentStart{}, err
	}
	info := g.Info()
	test := inTestMode(ctx, p)
	method := "card"
	if info.Kind == "pay_later" {
		method = "pay_later"
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payment_attempts (store_id, id, checkout_id, draft_order_id, change_request_id, balance_request_id, offer_view_id,
		checkout_token, provider, method, amount, currency, test, idempotency_key) VALUES ($1, $2, $3, $4, $5, $13, $14, $6, $7, $8, $9, $10, $11, $12)`,
		tx.StoreID(), attempt, checkoutID, req.DraftOrderID, req.ChangeRequestID, req.Token, req.Method, method, req.Amount, req.Currency, test, key,
		req.BalanceRequestID, req.OfferViewID); err != nil {
		return checkout.PaymentStart{}, err
	}
	ret := s.returnURL(ctx, req.Method) + "?attempt=" + attempt.String()
	pay := Payment{AttemptID: attempt.String(), Amount: req.Amount, Currency: req.Currency, FirstName: req.FirstName, LastName: req.LastName,
		Email: req.Email, Phone: req.Phone, Street: req.Street, City: req.City, State: req.State, Country: req.Country, Zip: req.Zip,
		Lang: strings.ToLower(strings.SplitN(req.Locale, "-", 2)[0]), StoreName: current(ctx).Name, ReturnURL: ret, CancelURL: ret + "&cancel=1",
		WebhookURL: s.webhookURL(ctx, req.Method), Shipping: req.Shipping, Tax: req.Tax, Discount: req.Discount}
	if req.CardToken != "" && s.repaysCards(req.Method, p) {
		pay.CardToken = req.CardToken
	}
	for _, l := range req.Lines {
		pay.Lines = append(pay.Lines, PaymentLine{Title: l.Title, SKU: l.SKU, Quantity: l.Quantity, UnitPrice: l.UnitPrice, Total: l.Total})
	}
	if a := req.ShipTo; a != nil {
		pay.ShipTo = &Address{FirstName: a.FirstName, LastName: a.LastName, Phone: a.Phone, Street: a.Street, City: a.City, Region: a.Region,
			Country: a.Country, Zip: a.Zip}
	}
	sess, err := g.Create(ctx, creds, test, pay)
	if err != nil {
		s.log.WarnContext(ctx, "payment creation failed", "store_id", tx.StoreID(), "provider", req.Method, "error", err)
		msg := "Card payments aren't available right now. Try again or choose another payment method."
		var ge *GatewayError
		if errors.As(err, &ge) && ge.Code == "rejected" {
			msg = ge.Message // the buyer isn't eligible (pay later)
		} else if info.Kind == "pay_later" {
			msg = info.Name + " isn't available right now. Try again or choose another payment method."
		}
		return checkout.PaymentStart{}, errs.Unavailable("payment_unavailable", msg, err)
	}
	redirect := sess.RedirectURL
	session := map[string]any{"pay_url": sess.RedirectURL}
	if sess.Form != nil { // a form to post (Sadad): our page submits it
		session = map[string]any{"form": sess.Form}
		redirect = "/payments/" + req.Method + "/pay/" + attempt.String()
	}
	raw, _ := json.Marshal(session)
	if _, err := tx.Exec(ctx, `UPDATE payment_attempts SET gateway_ref = $2, gateway_session = $3 WHERE id = $1`, attempt, sess.Ref, raw); err != nil {
		return checkout.PaymentStart{}, err
	}
	return checkout.PaymentStart{RedirectURL: redirect}, nil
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
	if p.Status == "pending" { // manual methods: collected later (13 marks it paid)
		status = "pending"
	}
	if _, err := tx.Exec(ctx, `UPDATE payment_attempts SET order_id = $2 WHERE id = $1`, p.AttemptID, orderID); err != nil {
		return err
	}
	txnID := ids.New()
	tag, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, attempt_id, kind, status, provider, method, amount, currency,
		gateway_ref, test, actor, idempotency_key) VALUES ($1, $2, $3, $4, 'sale', $5, $6, $7, $8, $9, nullif($10, ''), $11, 'checkout', $12)
		ON CONFLICT (store_id, idempotency_key) DO NOTHING`,
		tx.StoreID(), txnID, orderID, p.AttemptID, status, provider, method, p.Amount, c.Checkout.Currency, ref, test, "sale:"+p.AttemptID.String())
	if err != nil || tag.RowsAffected() == 0 || s.events == nil {
		return err
	}
	return s.events.Emit(ctx, tx, "order_transaction.created", outbox.Resource{Type: "order", ID: orderID.String()},
		map[string]any{"transaction_id": txnID})
}

// ---------- confirmation ----------

type attemptRow struct {
	ID       uuid.UUID
	Draft    *uuid.UUID // a draft's payment link, not a checkout
	Change   *uuid.UUID // a customer's order edit (specs-v2/60), or a balance request
	Balance  bool       // Change is a pre-order's balance request (specs-v2/52)
	Offer    *uuid.UUID // a post-purchase offer paid on the provider's page (specs-v2/61)
	Method   string
	Token    string
	Amount   int64
	Currency string
	Status   string
	OrderID  *uuid.UUID
	Test     bool
	Ref      string
}

func findAttempt(ctx context.Context, tx db.TenantTx, where string, args ...any) (attemptRow, error) {
	var a attemptRow
	// nosemgrep: sql-string-concat -- callers pass fixed conditions with $n values
	err := tx.QueryRow(ctx, `SELECT id, draft_order_id, coalesce(change_request_id, balance_request_id), balance_request_id IS NOT NULL, offer_view_id,
		method, checkout_token, amount, currency, status, order_id, test, coalesce(gateway_ref, '') FROM payment_attempts WHERE `+where, args...).
		Scan(&a.ID, &a.Draft, &a.Change, &a.Balance, &a.Offer, &a.Method, &a.Token, &a.Amount, &a.Currency, &a.Status, &a.OrderID, &a.Test, &a.Ref)
	return a, err
}

// Confirm settles a provider payment by asking the provider (or from a
// signed result, for providers without a status lookup). Paid: the checkout
// completes into an order; failed or cancelled: the checkout reopens. Safe
// to call any number of times from the return URL, the webhook and the
// reconciliation job.
func (s *Service) Confirm(ctx context.Context, storeID uuid.UUID, name, ref string, verified *StatusResult) (token, state string, err error) {
	if ctx, err = s.forStore(ctx, storeID); err != nil {
		return "", "", err
	}
	g, ok := s.gateways[name]
	if !ok {
		return "", "", errs.NotFound("payment_not_found", "Payment not found.")
	}
	var a attemptRow
	var found bool
	var creds Creds
	var p provider
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		ps, err := loadProviders(ctx, tx)
		if err != nil {
			return err
		}
		p = ps[name]
		if creds, err = s.creds(ctx, storeID, p); err != nil {
			return err
		}
		a, err = findAttempt(ctx, tx, `provider = $1 AND gateway_ref = $2`, name, ref)
		if err == nil {
			found = true
			return nil
		}
		if noRows(err) {
			return nil
		}
		return err
	})
	if err != nil {
		return "", "", err
	}
	if found && a.OrderID != nil {
		return a.Token, "paid", nil // already done
	}
	if found && (a.Status == "failed" || a.Status == "cancelled" || a.Status == "expired") {
		return a.Token, "failed", nil
	}
	st := verified
	if st == nil {
		r, err := g.Status(ctx, creds, found && a.Test || !found && inTestMode(ctx, p), ref)
		if err != nil {
			return a.Token, "", err
		}
		st = &r
	}
	if !found { // looked up by another key (MyFatoorah's payment id): find it by the provider's reference or ours
		err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
			var err error
			if st.Ref != "" {
				if a, err = findAttempt(ctx, tx, `provider = $1 AND gateway_ref = $2`, name, st.Ref); err == nil || !noRows(err) {
					return err
				}
			}
			id, perr := uuid.Parse(st.AttemptID)
			if perr != nil {
				return errs.NotFound("payment_not_found", "Payment not found.")
			}
			if a, err = findAttempt(ctx, tx, `provider = $1 AND id = $2`, name, id); noRows(err) {
				return errs.NotFound("payment_not_found", "Payment not found.")
			}
			return err
		})
		if err != nil {
			return "", "", err
		}
		if a.Ref != "" && st.Ref != "" && a.Ref != st.Ref {
			return "", "", errs.NotFound("payment_not_found", "Payment not found.")
		}
		if a.OrderID != nil {
			return a.Token, "paid", nil
		}
		if a.Status == "failed" || a.Status == "cancelled" || a.Status == "expired" {
			return a.Token, "failed", nil
		}
	}
	if st.State == "authorized" {
		if set, ok := g.(settler); ok {
			r, err := set.Settle(ctx, creds, a.Test, a.Ref, *st)
			if err != nil {
				return a.Token, "", err
			}
			st = &r
		}
	}
	switch st.State {
	case "paid", "authorized":
		// The amount must be what we asked for (a provider that converts to its
		// account currency reports another currency, and PayLater reports none:
		// the payment was created server-side for this amount).
		if st.Amount != "" && (st.Currency == "" || st.Currency == a.Currency) {
			if !sameAmount(st.Amount, a.Currency, a.Amount) {
				s.log.ErrorContext(ctx, "payment amount mismatch", "store_id", storeID, "provider", name, "ref", ref, "amount", st.Amount)
				return a.Token, "", errs.Conflict("amount_mismatch", "The payment amount doesn't match the order.")
			}
		}
		status := "captured"
		if st.State == "authorized" {
			status = "authorized"
		}
		if err := s.setAttempt(ctx, storeID, a.ID, status, st.Raw, "", ""); err != nil {
			return a.Token, "", err
		}
		// The buyer saved their card: kept only when the merchant's account
		// takes saved cards (SkipCash recurring), for offers and balances.
		if st.CardToken != "" && a.Draft == nil && s.repaysCards(name, p) {
			if err := s.keepCard(ctx, storeID, a.ID, st.CardToken); err != nil {
				s.log.WarnContext(ctx, "saved card not kept", "store_id", storeID, "provider", name, "error", err)
			}
		}
		result := checkout.PaymentResult{Method: name, Status: map[string]string{"captured": "paid", "authorized": "authorized"}[status],
			Reference: cmpOr(a.Ref, st.Ref), Amount: a.Amount, AttemptID: a.ID}
		if a.Draft != nil {
			if err := s.payDraft(ctx, storeID, a, result); err != nil {
				return a.Token, "", err
			}
			return a.Token, "paid", nil
		}
		if a.Change != nil {
			if err := s.payChange(ctx, storeID, a, result); err != nil {
				return a.Token, "", err
			}
			return a.Token, "paid", nil
		}
		if a.Offer != nil {
			if err := s.payOffer(ctx, storeID, a, DraftPaid{Provider: name, Method: a.Method, Status: result.Status, Reference: result.Reference,
				Amount: a.Amount, AttemptID: a.ID, Test: a.Test}); err != nil {
				return a.Token, "", err
			}
			return a.Token, "paid", nil
		}
		if _, err := s.checkout.Paid(ctx, a.Token, result); err != nil {
			return a.Token, "", err
		}
		return a.Token, "paid", nil
	case "failed", "cancelled":
		if err := s.setAttempt(ctx, storeID, a.ID, st.State, st.Raw, st.State, "The payment was "+st.State+" at "+g.Info().Name+"."); err != nil {
			return a.Token, "", err
		}
		if a.Draft != nil { // a payment link: nothing to reopen
			return a.Token, "failed", nil
		}
		if a.Change != nil && a.Balance { // the balance stays due: the buyer can try again
			return a.Token, "failed", nil
		}
		if a.Offer != nil { // the order stays as it was
			return a.Token, "failed", s.offerFailed(ctx, storeID, *a.Offer)
		}
		if a.Change != nil { // the order stays as it was
			return a.Token, "failed", s.changeFailed(ctx, storeID, *a.Change)
		}
		return a.Token, "failed", s.checkout.PaymentFailed(ctx, a.Token)
	}
	return a.Token, "pending", nil
}

// Cancelled: the buyer came back from the provider's cancel link. Unless the
// provider already took the money, the attempt is cancelled and the
// checkout reopens.
func (s *Service) Cancelled(ctx context.Context, storeID uuid.UUID, name string, attempt uuid.UUID) (token string, err error) {
	var a attemptRow
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		a, err = findAttempt(ctx, tx, `provider = $1 AND id = $2`, name, attempt)
		return err
	}); err != nil {
		return "", err
	}
	if a.Ref != "" {
		if _, state, err := s.Confirm(ctx, storeID, name, a.Ref, nil); err == nil && state != "pending" {
			return a.Token, nil
		}
	}
	if a.OrderID != nil || a.Status != "pending" {
		return a.Token, nil
	}
	if err := s.setAttempt(ctx, storeID, a.ID, "cancelled", map[string]any{}, "cancelled", "The buyer cancelled at the provider."); err != nil {
		return a.Token, err
	}
	if a.Draft != nil {
		return a.Token, nil
	}
	if a.Change != nil && a.Balance {
		return a.Token, nil
	}
	if a.Offer != nil {
		return a.Token, s.offerFailed(ctx, storeID, *a.Offer)
	}
	if a.Change != nil {
		return a.Token, s.changeFailed(ctx, storeID, *a.Change)
	}
	return a.Token, s.checkout.PaymentFailed(ctx, a.Token)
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

// Reconcile settles a store's provider payments that are still pending:
// polled until final; after an hour without a result they expire and the
// checkout reopens (its stock and slot holds are released).
func (s *Service) Reconcile(ctx context.Context, storeID uuid.UUID, name, ref string, createdAt time.Time) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	token, state, err := s.Confirm(ctx, storeID, name, ref, nil)
	if err != nil {
		var ge *GatewayError
		var ne *netError
		if !errors.As(err, &ge) && !errors.As(err, &ne) {
			return err
		}
	}
	if state == "pending" && time.Since(createdAt) > time.Hour {
		var id uuid.UUID
		var draft, change, balance, offer *uuid.UUID
		if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
			return tx.QueryRow(ctx, `SELECT id, draft_order_id, change_request_id, balance_request_id, offer_view_id FROM payment_attempts
				WHERE provider = $1 AND gateway_ref = $2`, name, ref).Scan(&id, &draft, &change, &balance, &offer)
		}); err != nil {
			return err
		}
		if err := s.setAttempt(ctx, storeID, id, "expired", map[string]any{}, "expired", "No result from the provider within an hour."); err != nil {
			return err
		}
		if draft != nil || balance != nil {
			return nil
		}
		if offer != nil {
			return s.offerFailed(ctx, storeID, *offer)
		}
		if change != nil {
			return s.changeFailed(ctx, storeID, *change)
		}
		return s.checkout.PaymentFailed(ctx, token)
	}
	return nil
}

// DraftPaid is a payment taken from a draft order's payment link.
type DraftPaid struct {
	Provider, Method, Status, Reference string
	Amount                              int64
	AttemptID                           uuid.UUID
	Test                                bool
}

// DraftPayer turns a paid draft into an order (orders, 13), in tx.
type DraftPayer interface {
	PayDraft(ctx context.Context, tx db.TenantTx, draftID uuid.UUID, p DraftPaid) (uuid.UUID, error)
}

// SetDrafts wires draft orders' payment links.
func (s *Service) SetDrafts(d DraftPayer) { s.drafts = d }

// payDraft: the draft becomes an order with this payment, once.
func (s *Service) payDraft(ctx context.Context, storeID uuid.UUID, a attemptRow, r checkout.PaymentResult) error {
	if s.drafts == nil {
		return errs.Internal(errors.New("payments: draft payments not wired"))
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var done *uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT order_id FROM payment_attempts WHERE id = $1 FOR UPDATE`, a.ID).Scan(&done); err != nil || done != nil {
			return err
		}
		orderID, err := s.drafts.PayDraft(ctx, tx, *a.Draft, DraftPaid{Provider: r.Method, Method: a.Method, Status: r.Status, Reference: r.Reference,
			Amount: a.Amount, AttemptID: a.ID, Test: a.Test})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE payment_attempts SET order_id = $2 WHERE id = $1`, a.ID, orderID)
		return err
	})
}

// ---------- customer order edits (specs-v2/60) ----------

// ChangePayer applies a customer's paid order edit (orders, 13), in tx.
type ChangePayer interface {
	PayChange(ctx context.Context, tx db.TenantTx, requestID uuid.UUID, p DraftPaid) (uuid.UUID, error)
	ChangePaymentFailed(ctx context.Context, tx db.TenantTx, requestID uuid.UUID) error
}

// SetChanges wires customers' order edits.
func (s *Service) SetChanges(c ChangePayer) { s.changes = c }

// BalancePayer records the payment of a pre-order's balance (specs-v2/52).
type BalancePayer interface {
	PayBalance(ctx context.Context, tx db.TenantTx, requestID uuid.UUID, p DraftPaid) (uuid.UUID, error)
}

// SetBalances wires pre-order balances.
func (s *Service) SetBalances(b BalancePayer) { s.balances = b }

// payChange: the edit applies with this payment, once.
func (s *Service) payChange(ctx context.Context, storeID uuid.UUID, a attemptRow, r checkout.PaymentResult) error {
	if s.changes == nil && !a.Balance {
		return errs.Internal(errors.New("payments: order edit payments not wired"))
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var done *uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT order_id FROM payment_attempts WHERE id = $1 FOR UPDATE`, a.ID).Scan(&done); err != nil || done != nil {
			return err
		}
		paid := DraftPaid{Provider: r.Method, Method: a.Method, Status: r.Status, Reference: r.Reference, Amount: a.Amount, AttemptID: a.ID, Test: a.Test}
		var orderID uuid.UUID
		var err error
		if a.Balance {
			if s.balances == nil {
				return errs.Internal(errors.New("payments: balance payments not wired"))
			}
			orderID, err = s.balances.PayBalance(ctx, tx, *a.Change, paid)
		} else {
			orderID, err = s.changes.PayChange(ctx, tx, *a.Change, paid)
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE payment_attempts SET order_id = $2 WHERE id = $1`, a.ID, orderID)
		return err
	})
}

func (s *Service) changeFailed(ctx context.Context, storeID, requestID uuid.UUID) error {
	if s.changes == nil {
		return nil
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error { return s.changes.ChangePaymentFailed(ctx, tx, requestID) })
}
