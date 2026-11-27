package payments

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Post-purchase charges (specs-v2/61 §2, capability flag PostPurchaseCharge):
// the buyer accepts an offer after paying, and the same card is charged the
// difference without a second trip to the provider's page. Only gateways that
// can charge a card again from the first payment (a saved card token,
// merchant-initiated or incremental charges) implement PostPurchaseCharger;
// redirect-only and pay-later providers don't, and the store's offers are
// then not shown to their buyers.

// PostPurchaseCharger charges the card of an earlier payment again.
// IdempotencyKey is ours and stable for one offer: providers must not
// charge twice for the same key (a reload, a retry, a double click).
type PostPurchaseCharger interface {
	ChargeAgain(ctx context.Context, c Creds, test bool, original string, p Payment, idempotencyKey string) (StatusResult, error)
}

// ChargeResult is a post-purchase charge as the order records it.
type ChargeResult struct {
	Provider  string
	Method    string
	Reference string
	Test      bool
}

// ErrChargeUnsupported: the order was paid in a way that can't be charged
// again (cash on delivery, a redirect-only gateway, pay later, gift cards).
var ErrChargeUnsupported = errs.Conflict("charge_unsupported", "This payment method can't be charged again.")

// ErrChargeDeclined: the provider refused the charge.
var ErrChargeDeclined = errs.Conflict("charge_declined", "The payment didn't go through.")

// CanChargeAgain says whether the provider can charge a card again
// (the store's offers show to its buyers).
func (s *Service) CanChargeAgain(provider string) bool {
	g, ok := s.gateways[provider]
	if !ok {
		return false
	}
	_, ok = g.(PostPurchaseCharger)
	return ok
}

// ChargeAgain charges amount (minor units) to the card that paid the order,
// inside the caller's transaction. Repeating it with the same key never
// charges twice: the provider dedupes on it.
func (s *Service) ChargeAgain(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, amount int64, currency, key string) (ChargeResult, error) {
	var provider, method, ref string
	var test bool
	err := tx.QueryRow(ctx, `SELECT provider, method, coalesce(gateway_ref, ''), test FROM payment_transactions
		WHERE order_id = $1 AND kind = 'sale' AND status = 'success' AND gateway_ref IS NOT NULL ORDER BY created_at LIMIT 1`, orderID).
		Scan(&provider, &method, &ref, &test)
	if errors.Is(err, pgx.ErrNoRows) || slices.Contains(manualProviders, provider) {
		return ChargeResult{}, ErrChargeUnsupported
	}
	if err != nil {
		return ChargeResult{}, err
	}
	g, ok := s.gateways[provider]
	charger, can := g.(PostPurchaseCharger)
	if !ok || !can {
		return ChargeResult{}, ErrChargeUnsupported
	}
	ps, err := loadProviders(ctx, tx)
	if err != nil {
		return ChargeResult{}, err
	}
	p, found := ps[provider]
	if !found || !p.Enabled {
		return ChargeResult{}, ErrChargeUnsupported
	}
	creds, err := s.creds(ctx, tx.StoreID(), p)
	if err != nil {
		return ChargeResult{}, err
	}
	r, err := charger.ChargeAgain(ctx, creds, test, ref, Payment{AttemptID: key, Amount: amount, Currency: currency, StoreName: current(ctx).Name}, key)
	if err != nil {
		s.log.WarnContext(ctx, "post-purchase charge failed", "store_id", tx.StoreID(), "provider", provider, "error", err)
		return ChargeResult{}, ErrChargeDeclined
	}
	if r.State != "paid" {
		return ChargeResult{}, ErrChargeDeclined
	}
	return ChargeResult{Provider: provider, Method: method, Reference: r.Ref, Test: test}, nil
}
