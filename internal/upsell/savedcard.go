package upsell

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/payments"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Offers paid with the saved card (card_otp). A provider that can't charge
// a card on its own but takes a saved card on its page (SkipCash, on a
// recurring-payments account) gets the buyer there: the card is filled in,
// they confirm with their bank's code, and the item is added only once the
// payment confirms (payments.OfferPayer). The view stays open meanwhile,
// for up to payingWindow more, and so does the order's confirmation.

var _ payments.OfferPayer = (*Service)(nil)

// payingWindow: how long a buyer has to confirm on the provider's page.
const payingWindow = "30 minutes"

func (s *Service) kindFor(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, method string) string {
	if method == "" {
		if err := tx.QueryRow(ctx, `SELECT payment_method FROM orders WHERE id = $1`, orderID).Scan(&method); err != nil {
			return ""
		}
	}
	if k := s.payKind(method); k != "" || s.payments == nil {
		return k
	}
	if _, ok, err := s.payments.SavedCardFor(ctx, tx, orderID); err == nil && ok {
		return "card_otp"
	}
	return ""
}

// startPayment starts the saved-card payment for the offer. Result "" means
// there's nothing to pay (a free item): the caller adds it as usual.
func (s *Service) startPayment(ctx context.Context, tx db.TenantTx, v openView, orderID uuid.UUID, variant *uuid.UUID) (result, redirect string, err error) {
	o, err := loadRow(ctx, tx, v.OfferID, false)
	if errors.Is(err, ErrNotFound) {
		return "unavailable", "", s.resolve(ctx, tx, v.ID, "unavailable")
	}
	if err != nil {
		return "", "", err
	}
	cs, err := s.choices(ctx, tx, o)
	if err != nil {
		return "", "", err
	}
	i := slices.IndexFunc(cs, func(c choice) bool { return c.Available && (variant == nil || c.ID == *variant) })
	if i < 0 {
		return "unavailable", "", s.resolve(ctx, tx, v.ID, "unavailable")
	}
	pick := cs[i]
	add := orders.PostPurchaseAdd{OfferID: o.ID, OfferName: o.Name, VariantID: pick.ID, Quantity: o.Item.Quantity, UnitDiscount: o.Discount.unitDiscount(pick.Price)}
	preview, err := s.orders.PreviewPostPurchase(ctx, tx, orderID, add)
	if err != nil {
		s.log.WarnContext(ctx, "post-purchase offer preview", "order_id", orderID, "error", err)
		return "unavailable", "", s.resolve(ctx, tx, v.ID, "unavailable")
	}
	if preview.Added <= 0 {
		return "", "", nil
	}
	card, ok, err := s.payments.SavedCardFor(ctx, tx, orderID)
	if err != nil || !ok {
		if err == nil {
			err = s.resolve(ctx, tx, v.ID, "unavailable")
		}
		return "unavailable", "", err
	}
	ord, err := s.orders.LoadSystem(ctx, tx, orderID)
	if err != nil {
		return "", "", err
	}
	var token string
	if err := tx.QueryRow(ctx, `SELECT token FROM checkouts WHERE completed_order_id = $1`, orderID).Scan(&token); err != nil {
		return "", "", err
	}
	var a address.Address
	_ = json.Unmarshal(ord.ShippingAddress, &a)
	title := o.Name
	if vs, err := s.catalog.CartVariants(ctx, tx, []uuid.UUID{pick.ID}); err == nil {
		title = vs[pick.ID].ProductTitle
	}
	// A failed start leaves no attempt behind.
	sp, err := tx.PgxTx().Begin(ctx)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	start, err := s.payments.Start(ctx, tx, checkout.PaymentRequest{OfferViewID: &v.ID, Token: "ppo_" + token, Method: card.Provider, CardToken: card.Token,
		Amount: preview.Added, Currency: ord.Currency, Email: ord.Email, Phone: ord.Phone, Locale: ord.Locale, FirstName: a.FirstName, LastName: a.LastName,
		City: a.City, Country: a.CountryCode, Street: strings.TrimSpace(a.Address1 + " " + a.Address2),
		Lines: []checkout.PaymentLine{{Title: title, Quantity: o.Item.Quantity, UnitPrice: preview.Added / max(o.Item.Quantity, 1), Total: preview.Added}}})
	if err == nil && start.RedirectURL == "" {
		err = errors.New("upsell: no payment page")
	}
	if err != nil {
		s.log.WarnContext(ctx, "post-purchase saved-card payment", "order_id", orderID, "error", err)
		if rbErr := sp.Rollback(ctx); rbErr != nil {
			return "", "", rbErr
		}
		return "payment_failed", "", s.resolve(ctx, tx, v.ID, "payment_failed")
	}
	if err := sp.Commit(ctx); err != nil {
		return "", "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE post_purchase_offer_views SET paying_variant_id = $2, paying_at = now(),
		expires_at = greatest(expires_at, now() + $3::interval) WHERE id = $1`, v.ID, pick.ID, payingWindow); err != nil {
		return "", "", err
	}
	return "paying", start.RedirectURL, nil
}

// resumePayment sends the buyer back to the payment they started (a
// reload, a second click), never a second one.
func (s *Service) resumePayment(ctx context.Context, tx db.TenantTx, v openView) (result, redirect string, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(gateway_session->>'pay_url', '') FROM payment_attempts WHERE offer_view_id = $1 AND status = 'pending'
		ORDER BY created_at DESC LIMIT 1`, v.ID).Scan(&redirect)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && redirect == "") {
		return "paying", "", nil // being confirmed: the offer page waits
	}
	return "paying", redirect, err
}

// PayOffer adds the offer the buyer paid for, once. The money is in, so
// it's recorded even if the offer has since closed; when the item can't be
// added any more (sold out meanwhile, the order cancelled, the price
// changed), the order shows the payment and a note for staff to refund it.
func (s *Service) PayOffer(ctx context.Context, tx db.TenantTx, viewID uuid.UUID, p payments.DraftPaid) (uuid.UUID, error) {
	v, err := loadView(ctx, tx, `id = $1`, viewID)
	if err != nil {
		return uuid.Nil, err
	}
	if v.Result != nil && *v.Result == "accepted" {
		return v.OrderID, nil
	}
	pay := orders.ChangePayment{Provider: p.Provider, Method: p.Method, Reference: p.Reference, Amount: p.Amount, Test: p.Test}
	res, addErr := s.addPaid(ctx, tx, v, p.Amount)
	if addErr != nil {
		s.log.WarnContext(ctx, "post-purchase offer paid but not added", "order_id", v.OrderID, "error", addErr)
		if err := s.orders.RecordPostPurchasePayment(ctx, tx, v.OrderID, v.ID, pay); err != nil {
			return uuid.Nil, err
		}
		var currency string
		_ = tx.QueryRow(ctx, `SELECT currency FROM orders WHERE id = $1`, v.OrderID).Scan(&currency)
		if err := s.orders.TimelineIn(ctx, tx, v.OrderID, "post_purchase_refund_needed",
			"The customer paid "+minor(p.Amount, currency)+" "+currency+" for a post-purchase offer that could no longer be added. Refund this payment.",
			map[string]any{"amount": minor(p.Amount, currency), "reference": p.Reference}); err != nil {
			return uuid.Nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE post_purchase_offer_views SET result = 'unavailable', resolved_at = now(), charge_ref = $2 WHERE id = $1`,
			v.ID, p.Reference); err != nil {
			return uuid.Nil, err
		}
		return v.OrderID, s.finish(ctx, tx, v.OrderID)
	}
	if err := s.orders.RecordPostPurchasePayment(ctx, tx, v.OrderID, v.ID, pay); err != nil {
		return uuid.Nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE post_purchase_offer_views SET result = 'accepted', resolved_at = now(), variant_id = paying_variant_id,
		line_id = $2, amount_added = $3, charge_ref = $4 WHERE id = $1`, v.ID, res.Line, res.Added, p.Reference); err != nil {
		return uuid.Nil, err
	}
	return v.OrderID, s.finish(ctx, tx, v.OrderID)
}

// addPaid adds the chosen item in a savepoint, if it still costs what was
// paid.
func (s *Service) addPaid(ctx context.Context, tx db.TenantTx, v openView, paid int64) (orders.PostPurchaseResult, error) {
	if v.PayingVariant == nil {
		return orders.PostPurchaseResult{}, errors.New("upsell: no variant being paid for")
	}
	o, err := loadRow(ctx, tx, v.OfferID, false)
	if err != nil {
		return orders.PostPurchaseResult{}, err
	}
	cs, err := s.choices(ctx, tx, o)
	if err != nil {
		return orders.PostPurchaseResult{}, err
	}
	i := slices.IndexFunc(cs, func(c choice) bool { return c.ID == *v.PayingVariant })
	if i < 0 {
		return orders.PostPurchaseResult{}, errors.New("upsell: the variant is no longer in the offer")
	}
	price := cs[i].Price
	sp, err := tx.PgxTx().Begin(ctx)
	if err != nil {
		return orders.PostPurchaseResult{}, err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	res, err := s.orders.AddPostPurchase(ctx, tx, v.OrderID, orders.PostPurchaseAdd{OfferID: o.ID, OfferName: o.Name, VariantID: *v.PayingVariant,
		Quantity: o.Item.Quantity, UnitDiscount: o.Discount.unitDiscount(price)})
	if err == nil && res.Added != paid {
		err = errors.New("upsell: the offer's amount changed while paying")
	}
	if err != nil {
		return res, err
	}
	return res, sp.Commit(ctx)
}

// OfferPaymentFailed: the buyer didn't confirm (declined, cancelled, no
// answer within the hour). The order stays as it was and the
// confirmation goes out.
func (s *Service) OfferPaymentFailed(ctx context.Context, tx db.TenantTx, viewID uuid.UUID) error {
	v, err := loadView(ctx, tx, `id = $1`, viewID)
	if err != nil {
		return err
	}
	if v.Result == nil {
		if err := s.resolve(ctx, tx, v.ID, "payment_failed"); err != nil {
			return err
		}
	}
	return s.finish(ctx, tx, v.OrderID)
}
