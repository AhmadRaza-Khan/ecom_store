package billing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// ---------- webhooks ----------

// WebhookRoutes mounts POST /hooks/billing/{gateway} on the API host.
func (s *Service) WebhookRoutes(r chi.Router) {
	r.Post("/hooks/billing/{gateway}", s.httpWebhook)
}

// httpWebhook records the call, then confirms the payment with the gateway
// (a webhook's body is never trusted) and applies it. It answers 200 for
// anything it understood, so the gateway stops retrying; a 500 asks for a
// retry when we couldn't process it.
func (s *Service) httpWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	gw := s.gateway(ctx)
	if gw == nil || chi.URLParam(r, "gateway") != gw.Name() {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	ev, perr := gw.ParseWebhook(r.Header, body)
	logID := ids.New()
	raw := body
	if !json.Valid(raw) {
		raw, _ = json.Marshal(string(body))
	}
	_, _ = s.pool.Exec(r.Context(), `INSERT INTO billing_webhooks (id, gateway, payment_ref, status_id, signature_ok, body, received_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, logID, gw.Name(), ev.PaymentRef, ev.StatusID, ev.SignatureOK, raw, s.clock.Now())
	if perr != nil {
		w.WriteHeader(http.StatusOK) // not ours to retry
		return
	}
	result, err := s.HandlePayment(r.Context(), ev.PaymentRef)
	if err != nil {
		s.log.ErrorContext(r.Context(), "billing webhook failed", slog.String("payment", ev.PaymentRef), slog.Any("error", err))
		_, _ = s.pool.Exec(r.Context(), `UPDATE billing_webhooks SET result = $2 WHERE id = $1`, logID, "error: "+err.Error())
		http.Error(w, "retry", http.StatusInternalServerError)
		return
	}
	_, _ = s.pool.Exec(r.Context(), `UPDATE billing_webhooks SET result = $2 WHERE id = $1`, logID, result)
	w.WriteHeader(http.StatusOK)
}

// HandlePayment applies one gateway payment, asking the gateway for it: the
// first payment of a checkout, or a recurring charge.
func (s *Service) HandlePayment(ctx context.Context, ref string) (string, error) {
	gw := s.gateway(ctx)
	if gw == nil {
		return "", ErrBillingUnavailable
	}
	pay, err := gw.Payment(ctx, ref)
	if err != nil {
		return "", err
	}
	if id, err := uuid.Parse(pay.Reference); err == nil {
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM billing_checkouts WHERE id = $1 AND gateway_ref = $2`, id, pay.Ref).Scan(&n); err != nil {
			return "", err
		}
		if n == 1 {
			return "checkout " + pay.State, s.settleCheckout(ctx, id, pay)
		}
	}
	if pay.RecurringRef == "" {
		return "ignored: not a billing payment", nil
	}
	switch pay.State {
	case "paid":
		return s.renewalPaid(ctx, pay)
	case "failed":
		return s.renewalFailed(ctx, pay)
	}
	return "ignored: " + pay.State, nil
}

// renewalPaid: the gateway charged a period. The period's invoice (open
// after a missed or failed charge, or new) is paid, the period advances,
// dunning ends and a frozen store reopens.
func (s *Service) renewalPaid(ctx context.Context, pay GatewayPayment) (string, error) {
	now := s.clock.Now()
	var x sub
	var number, result string
	var storeChanged bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM platform_payments WHERE gateway = $1 AND ref = $2 AND kind = 'charge' AND status = 'paid')`,
			s.gatewayName(ctx), pay.Ref).Scan(&exists); err != nil {
			return err
		}
		if exists {
			result = "duplicate"
			return nil
		}
		storeID, err := s.storeByRef(ctx, tx, pay.RecurringRef)
		if err != nil {
			return err
		}
		if storeID == uuid.Nil {
			// A charge on a recurring subscription we replaced or ended:
			// ops refunds it (the console lists these).
			result = "orphan charge"
			return s.recordOrphan(ctx, tx, pay)
		}
		if x, err = s.loadSub(ctx, tx, storeID, true); err != nil {
			return err
		}
		start := x.PeriodEnd
		end := NextPeriod(start, x.Interval)
		var inv uuid.UUID
		var status string
		err = tx.QueryRow(ctx, `SELECT id, status::text FROM platform_invoices WHERE subscription_id = $1 AND kind = 'renewal' AND period_start = $2 FOR UPDATE`, x.ID, start).Scan(&inv, &status)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			lines, sub, t := RenewalLines(x.PlanName, x.PriceMinor, s.cfg.TaxRateBP)
			if inv, err = s.insertInvoice(ctx, tx, x, "renewal", x.PlanID, &start, &end, lines, sub, 0, 0, t, x.Currency, "billing"); err != nil {
				return err
			}
			if number, err = s.issue(ctx, tx, inv, "paid", nil); err != nil {
				return err
			}
		case err != nil:
			return err
		case status == "paid":
			result = "duplicate period"
			return s.recordOrphan(ctx, tx, pay)
		default:
			if err := tx.QueryRow(ctx, `UPDATE platform_invoices SET status = 'paid', paid_at = $2, next_attempt_at = NULL WHERE id = $1 RETURNING number`, inv, now).Scan(&number); err != nil {
				return err
			}
		}
		if err := s.partnerAccrual(ctx, tx, x.StoreID, inv); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO platform_payments (id, invoice_id, store_id, org_id, gateway, ref, amount_minor, currency, status,
			card_brand, card_last4, recurring_ref, raw) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'paid', nullif($9, ''), nullif($10, ''), $11, $12)
			ON CONFLICT (gateway, ref, kind) DO UPDATE SET status = 'paid', invoice_id = excluded.invoice_id, failure_reason = ''`,
			ids.New(), inv, x.StoreID, org(x.OrgID), s.gatewayName(ctx), pay.Ref, pay.AmountMinor, x.Currency, pay.CardBrand, pay.CardLast4, pay.RecurringRef, mustJSON(pay.Raw)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'active', current_period_start = $2, current_period_end = $3, last_paid_at = $4,
			past_due_since = NULL, dunning_step = 0, frozen_at = NULL, card_brand = coalesce(nullif($5, ''), card_brand),
			card_last4 = coalesce(nullif($6, ''), card_last4), version = version + 1 WHERE id = $1`, x.ID, start, end, now, pay.CardBrand, pay.CardLast4); err != nil {
			return err
		}
		if x.StoreStatus == tenancy.StatusFrozen || x.StoreStatus == tenancy.StatusTrial {
			if storeChanged, err = s.setStoreStatus(ctx, tx, x, tenancy.StatusActive); err != nil {
				return err
			}
		}
		result = "renewal paid"
		return s.event(ctx, tx, x.StoreID, "renewal_paid", "", map[string]any{"invoice": number, "amount_minor": pay.AmountMinor, "period_end": end})
	})
	if err != nil || result != "renewal paid" {
		return result, err
	}
	s.refresh(ctx, x.StoreID, storeChanged)
	s.notify(ctx, x.StoreID, "billing_payment_succeeded", map[string]string{"amount": money(pay.AmountMinor, x.Currency), "invoice": number,
		"plan": x.PlanName, "event": pay.Ref})
	return result, nil
}

// renewalFailed: the gateway couldn't charge the card. The period's
// invoice is issued open (what's owed) and dunning starts.
func (s *Service) renewalFailed(ctx context.Context, pay GatewayPayment) (string, error) {
	var x sub
	var number string
	var attempts int
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		storeID, err := s.storeByRef(ctx, tx, pay.RecurringRef)
		if err != nil || storeID == uuid.Nil {
			return err
		}
		if x, err = s.loadSub(ctx, tx, storeID, true); err != nil {
			return err
		}
		inv, n, err := s.openRenewal(ctx, tx, x)
		if err != nil {
			return err
		}
		number = n
		if err := tx.QueryRow(ctx, `UPDATE platform_invoices SET attempts = attempts + 1 WHERE id = $1 RETURNING attempts`, inv).Scan(&attempts); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO platform_payments (id, invoice_id, store_id, org_id, gateway, ref, amount_minor, currency, status,
			failure_reason, recurring_ref, raw) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'failed', 'The card was declined.', $9, $10)
			ON CONFLICT (gateway, ref, kind) DO NOTHING`, ids.New(), inv, x.StoreID, org(x.OrgID), s.gatewayName(ctx), pay.Ref, pay.AmountMinor, x.Currency,
			pay.RecurringRef, mustJSON(pay.Raw)); err != nil {
			return err
		}
		if x.Status == "active" {
			if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'past_due', past_due_since = coalesce(past_due_since, current_period_end),
				version = version + 1 WHERE id = $1`, x.ID); err != nil {
				return err
			}
		}
		return s.event(ctx, tx, x.StoreID, "charge_failed", "", map[string]any{"invoice": number, "attempt": attempts, "payment": pay.Ref})
	})
	if err != nil || x.ID == uuid.Nil {
		return "renewal failed", err
	}
	s.refresh(ctx, x.StoreID, false)
	s.notify(ctx, x.StoreID, "billing_payment_failed", map[string]string{"amount": money(x.PriceMinor+tax(x.PriceMinor, s.cfg.TaxRateBP), x.Currency),
		"days": itoa(s.cfg.FreezeAfterDays), "event": pay.Ref})
	return "renewal failed", nil
}

// openRenewal returns the current period's renewal invoice, issuing it open
// (due at the period's start) when there's none yet.
func (s *Service) openRenewal(ctx context.Context, tx pgx.Tx, x sub) (uuid.UUID, string, error) {
	start := x.PeriodEnd
	var id uuid.UUID
	var number *string
	err := tx.QueryRow(ctx, `SELECT id, number FROM platform_invoices WHERE subscription_id = $1 AND kind = 'renewal' AND period_start = $2`, x.ID, start).Scan(&id, &number)
	if err == nil {
		return id, str(number), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return id, "", err
	}
	end := NextPeriod(start, x.Interval)
	lines, subtotal, t := RenewalLines(x.PlanName, x.PriceMinor, s.cfg.TaxRateBP)
	if id, err = s.insertInvoice(ctx, tx, x, "renewal", x.PlanID, &start, &end, lines, subtotal, 0, 0, t, x.Currency, "billing"); err != nil {
		return id, "", err
	}
	n, err := s.issue(ctx, tx, id, "open", &start)
	return id, n, err
}

func (s *Service) storeByRef(ctx context.Context, tx pgx.Tx, ref string) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT store_id FROM subscriptions WHERE gateway_subscription_ref = $1 AND gateway_cancelled_at IS NULL`, ref).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil
	}
	return id, err
}

// recordOrphan keeps a charge that matches no open period, for ops to refund.
func (s *Service) recordOrphan(ctx context.Context, tx pgx.Tx, pay GatewayPayment) error {
	var storeID, orgID uuid.UUID
	err := tx.QueryRow(ctx, `SELECT su.store_id, st.org_id FROM subscriptions su JOIN stores st ON st.id = su.store_id
		WHERE su.gateway_subscription_ref = $1
		UNION ALL SELECT c.store_id, c.org_id FROM billing_checkouts c WHERE c.replaces_ref = $1 LIMIT 1`, pay.RecurringRef).Scan(&storeID, &orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		s.log.WarnContext(ctx, "billing: charge for an unknown recurring subscription", slog.String("ref", pay.RecurringRef), slog.String("payment", pay.Ref))
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_payments (id, store_id, org_id, gateway, ref, amount_minor, currency, status, failure_reason, recurring_ref, raw)
		VALUES ($1, $2, $3, $4, $5, $6, 'QAR', 'paid', 'Charged with no period to pay: refund it.', $7, $8) ON CONFLICT (gateway, ref, kind) DO NOTHING`,
		ids.New(), storeID, org(orgID), s.gatewayName(ctx), pay.Ref, pay.AmountMinor, pay.RecurringRef, mustJSON(pay.Raw)); err != nil {
		return err
	}
	return s.event(ctx, tx, storeID, "unexpected_charge", "", map[string]any{"payment": pay.Ref, "amount_minor": pay.AmountMinor, "recurring_ref": pay.RecurringRef})
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// due is when an unpaid subscription is frozen and closed.
func (s *Service) due(since time.Time) (freeze, closeAt time.Time) {
	return since.AddDate(0, 0, s.cfg.FreezeAfterDays), since.AddDate(0, 0, s.cfg.CloseAfterDays)
}

// gatewayName is the gateway's name for payment records ("skipcash").
func (s *Service) gatewayName(ctx context.Context) string {
	if gw := s.gateway(ctx); gw != nil {
		return gw.Name()
	}
	return "skipcash"
}
