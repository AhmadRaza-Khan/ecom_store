package payments

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Saved cards. SkipCash has two kinds of merchant account:
//
//   - one-time payments (the default): every payment is a new card entry on
//     SkipCash's page, and SkipCash returns no card token;
//   - recurring payments: SkipCash also offers "Save card" on its page and
//     returns a token for it (tokenId). A later payment created with that
//     token shows the saved card, and the buyer only confirms with their
//     bank's code (https://dev.skipcash.app/doc/tokenization/).
//
// The merchant says which one their account is (Settings > Payments >
// SkipCash > Account type). Only "recurring" keeps tokens and uses them, for
// post-purchase offers (61) and pre-order balances (52). This is the
// merchant's own account; Sooquna's subscription billing (29) uses
// Sooquna's SkipCash recurring account, separately (skipcash_recurring.go).

const (
	AccountOneTime   = "one_time"
	AccountRecurring = "recurring"
)

type gatewaySettings struct {
	AccountType string `json:"account_type,omitempty"`
}

func accountType(p provider) string {
	var gs gatewaySettings
	_ = json.Unmarshal(p.Settings, &gs)
	if gs.AccountType == AccountRecurring {
		return AccountRecurring
	}
	return AccountOneTime
}

// repaysCards: the provider takes saved cards, and the merchant's account
// is set up for them.
func (s *Service) repaysCards(name string, p provider) bool {
	r, ok := s.gateways[name].(CardRepayer)
	return ok && r.RepaysSavedCards() && p.Enabled && accountType(p) == AccountRecurring
}

func cardAAD(storeID, attemptID uuid.UUID) []byte {
	return []byte("payment_card_token:" + storeID.String() + ":" + attemptID.String())
}

// keepCard stores the card token a paid attempt came back with, encrypted
// (never in the attempt's session or the ledger).
func (s *Service) keepCard(ctx context.Context, storeID, attemptID uuid.UUID, token string) error {
	enc, err := s.keyring.Encrypt([]byte(token), cardAAD(storeID, attemptID))
	if err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE payment_attempts SET card_token_enc = $2 WHERE id = $1`, attemptID, enc)
		return err
	})
}

// HasSavedCard: the attempt that paid a checkout left a card that can pay
// again (the merchant's account still takes saved cards).
func (s *Service) HasSavedCard(ctx context.Context, tx db.TenantTx, attemptID uuid.UUID) bool {
	var provider string
	if err := tx.QueryRow(ctx, `SELECT provider FROM payment_attempts WHERE id = $1 AND card_token_enc IS NOT NULL`, attemptID).Scan(&provider); err != nil {
		return false
	}
	ps, err := loadProviders(ctx, tx)
	return err == nil && s.repaysCards(provider, ps[provider])
}

// SavedCard is the card that paid an order, to pay with again.
type SavedCard struct {
	Provider string
	Token    string
}

// SavedCardFor is the order's saved card (ok false: none, or the merchant's
// account no longer takes saved cards).
func (s *Service) SavedCardFor(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) (SavedCard, bool, error) {
	var c SavedCard
	var id uuid.UUID
	var enc []byte
	err := tx.QueryRow(ctx, `SELECT a.id, a.provider, a.card_token_enc FROM payment_transactions t
		JOIN payment_attempts a ON a.store_id = t.store_id AND a.id = t.attempt_id
		WHERE t.order_id = $1 AND t.kind = 'sale' AND t.status = 'success' AND a.card_token_enc IS NOT NULL ORDER BY t.created_at LIMIT 1`, orderID).
		Scan(&id, &c.Provider, &enc)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	ps, err := loadProviders(ctx, tx)
	if err != nil || !s.repaysCards(c.Provider, ps[c.Provider]) {
		return c, false, err
	}
	raw, err := s.keyring.Decrypt(enc, cardAAD(tx.StoreID(), id))
	if err != nil {
		s.log.WarnContext(ctx, "saved card unreadable", "store_id", tx.StoreID(), "attempt_id", id, "error", err)
		return c, false, nil
	}
	c.Token = string(raw)
	return c, true, nil
}

// ---------- post-purchase offers paid on the provider's page ----------

// OfferPayer adds an accepted offer once its payment confirms (upsell, 61).
type OfferPayer interface {
	PayOffer(ctx context.Context, tx db.TenantTx, viewID uuid.UUID, p DraftPaid) (uuid.UUID, error)
	OfferPaymentFailed(ctx context.Context, tx db.TenantTx, viewID uuid.UUID) error
}

// SetOffers wires post-purchase offers.
func (s *Service) SetOffers(o OfferPayer) { s.offers = o }

func (s *Service) payOffer(ctx context.Context, storeID uuid.UUID, a attemptRow, r DraftPaid) error {
	if s.offers == nil {
		return errs.Internal(errors.New("payments: offer payments not wired"))
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var done *uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT order_id FROM payment_attempts WHERE id = $1 FOR UPDATE`, a.ID).Scan(&done); err != nil || done != nil {
			return err
		}
		orderID, err := s.offers.PayOffer(ctx, tx, *a.Offer, r)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE payment_attempts SET order_id = $2 WHERE id = $1`, a.ID, orderID)
		return err
	})
}

func (s *Service) offerFailed(ctx context.Context, storeID, viewID uuid.UUID) error {
	if s.offers == nil {
		return nil
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error { return s.offers.OfferPaymentFailed(ctx, tx, viewID) })
}
