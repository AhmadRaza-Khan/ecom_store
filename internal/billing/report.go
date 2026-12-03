package billing

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Reports for the ops console (specs 31): what Sooquna has collected and
// expects to collect, and each store's billing statement. Months are
// Qatar calendar months.

type row = map[string]any

func (s *Service) rows(ctx context.Context, sql string, args ...any) ([]row, error) {
	r, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(r, pgx.RowToMap)
	if out == nil {
		out = []row{}
	}
	return out, err
}

func monthStart(t time.Time) time.Time {
	t = t.In(doha)
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, doha)
}

// Revenue is the ops console's billing overview.
type Revenue struct {
	Currency string `json:"currency"`
	// Money in (net of refunds), by period.
	CollectedAllTime   int64 `json:"collected_all_time_minor"`
	CollectedThisYear  int64 `json:"collected_this_year_minor"`
	CollectedThisMonth int64 `json:"collected_this_month_minor"`
	CollectedLastMonth int64 `json:"collected_last_month_minor"`
	CollectedToday     int64 `json:"collected_today_minor"`
	RefundedThisMonth  int64 `json:"refunded_this_month_minor"`
	// What the schedules will charge.
	DueRestOfMonth int64 `json:"due_rest_of_month_minor"` // from now to the end of this month
	DueNextMonth   int64 `json:"due_next_month_minor"`    // the whole of next month
	MRR            int64 `json:"mrr_minor"`
	ARR            int64 `json:"arr_minor"`
	// What's owed.
	Outstanding      int64 `json:"outstanding_minor"`
	OutstandingCount int64 `json:"outstanding_invoices"`
	// Subscriptions.
	Paying           int64             `json:"paying"`
	Trialing         int64             `json:"trialing"`
	PastDue          int64             `json:"past_due"`
	Frozen           int64             `json:"frozen"`
	Cancelling       int64             `json:"cancelling"`
	NewThisMonth     int64             `json:"new_this_month"`
	ChurnedThisMonth int64             `json:"churned_this_month"`
	FailedThisMonth  int64             `json:"failed_this_month"`
	ByStatus         []row             `json:"by_status"`
	ByPlan           []row             `json:"by_plan"`
	Monthly          []row             `json:"monthly"` // last 12 months: collected, refunded, invoices
	TopStores        []row             `json:"top_stores"`
	PastDueStores    []row             `json:"past_due_stores"`
	TrialsEnding     []row             `json:"trials_ending"`
	NeedsAttention   []row             `json:"needs_attention"` // charges with no period to pay: refund them
	Recent           []row             `json:"recent_payments"`
	Gateway          map[string]string `json:"gateway"`
}

// Revenue reads the overview. Amounts are in QAR (every plan's currency).
func (s *Service) Revenue(ctx context.Context) (Revenue, error) {
	now := s.clock.Now()
	month := monthStart(now)
	next := month.AddDate(0, 1, 0)
	after := next.AddDate(0, 1, 0)
	year := time.Date(now.In(doha).Year(), 1, 1, 0, 0, 0, 0, doha)
	day := time.Date(now.In(doha).Year(), now.In(doha).Month(), now.In(doha).Day(), 0, 0, 0, 0, doha)
	out := Revenue{Currency: "QAR", Gateway: map[string]string{"active": "none", "source": "none"}}
	if gw := s.gateway(ctx); gw != nil && s.src != nil {
		out.Gateway = map[string]string{"active": s.src.mode, "source": s.src.from}
	} else if gw != nil {
		out.Gateway = map[string]string{"active": "fixed", "source": "fixed"}
	}
	net := `coalesce(sum(CASE WHEN kind = 'charge' THEN amount_minor ELSE -amount_minor END) FILTER (WHERE created_at >= $1 AND created_at < $2), 0)`
	err := s.pool.QueryRow(ctx, `SELECT `+net+`, coalesce(sum(CASE WHEN kind = 'charge' THEN amount_minor ELSE -amount_minor END), 0),
		coalesce(sum(CASE WHEN kind = 'charge' THEN amount_minor ELSE -amount_minor END) FILTER (WHERE created_at >= $3), 0),
		coalesce(sum(CASE WHEN kind = 'charge' THEN amount_minor ELSE -amount_minor END) FILTER (WHERE created_at >= $4 AND created_at < $1), 0),
		coalesce(sum(CASE WHEN kind = 'charge' THEN amount_minor ELSE -amount_minor END) FILTER (WHERE created_at >= $5), 0),
		coalesce(sum(amount_minor) FILTER (WHERE kind = 'refund' AND created_at >= $1), 0)
		FROM platform_payments WHERE status IN ('paid', 'refunded') AND invoice_id IS NOT NULL`, month, next, year, month.AddDate(0, -1, 0), day).
		Scan(&out.CollectedThisMonth, &out.CollectedAllTime, &out.CollectedThisYear, &out.CollectedLastMonth, &out.CollectedToday, &out.RefundedThisMonth)
	if err != nil {
		return out, err
	}
	// The schedules: every live subscription's charges between two dates.
	// A cancellation stops them at period end; a past-due one owes its
	// open invoice instead (counted in Outstanding).
	charges := `SELECT coalesce(sum(p.price_minor), 0) FROM subscriptions su JOIN plans p ON p.id = su.plan_id JOIN stores st ON st.id = su.store_id,
		LATERAL generate_series(su.current_period_end, $2::timestamptz, CASE WHEN p.interval = 'year' THEN interval '1 year' ELSE interval '1 month' END) AS d
		WHERE su.status = 'active' AND su.gateway IS NOT NULL AND su.cancel_requested_at IS NULL AND NOT st.is_development
		  AND d >= $1 AND d < $2`
	if err := s.pool.QueryRow(ctx, charges, now, next).Scan(&out.DueRestOfMonth); err != nil {
		return out, err
	}
	if err := s.pool.QueryRow(ctx, charges, next, after).Scan(&out.DueNextMonth); err != nil {
		return out, err
	}
	out.DueRestOfMonth += tax(out.DueRestOfMonth, s.cfg.TaxRateBP)
	out.DueNextMonth += tax(out.DueNextMonth, s.cfg.TaxRateBP)
	if err := s.pool.QueryRow(ctx, `SELECT coalesce(sum(CASE WHEN p.interval = 'year' THEN p.price_minor / 12 ELSE p.price_minor END), 0)
		FROM subscriptions su JOIN plans p ON p.id = su.plan_id JOIN stores st ON st.id = su.store_id
		WHERE su.status IN ('active', 'past_due') AND su.gateway IS NOT NULL AND NOT st.is_development`).Scan(&out.MRR); err != nil {
		return out, err
	}
	out.ARR = out.MRR * 12
	if err := s.pool.QueryRow(ctx, `SELECT coalesce(sum(total_minor), 0), count(*) FROM platform_invoices WHERE status = 'open'`).
		Scan(&out.Outstanding, &out.OutstandingCount); err != nil {
		return out, err
	}
	if err := s.pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE su.status = 'active' AND su.gateway IS NOT NULL),
		count(*) FILTER (WHERE su.status = 'trialing'),
		count(*) FILTER (WHERE su.status = 'past_due'),
		count(*) FILTER (WHERE su.status = 'frozen'),
		count(*) FILTER (WHERE su.cancel_requested_at IS NOT NULL AND su.status <> 'cancelled'),
		count(*) FILTER (WHERE su.cancelled_at >= $1)
		FROM subscriptions su JOIN stores st ON st.id = su.store_id WHERE NOT st.is_development`, month).
		Scan(&out.Paying, &out.Trialing, &out.PastDue, &out.Frozen, &out.Cancelling, &out.ChurnedThisMonth); err != nil {
		return out, err
	}
	if err := s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM billing_checkouts WHERE status = 'paid' AND kind = 'subscribe' AND completed_at >= $1),
		(SELECT count(*) FROM platform_payments WHERE status = 'failed' AND created_at >= $1)`, month).Scan(&out.NewThisMonth, &out.FailedThisMonth); err != nil {
		return out, err
	}
	var err2 error
	q := func(dst *[]row, sql string, args ...any) {
		if err2 == nil {
			*dst, err2 = s.rows(ctx, sql, args...)
		}
	}
	q(&out.ByStatus, `SELECT su.status::text AS status, count(*) AS stores FROM subscriptions su JOIN stores st ON st.id = su.store_id
		WHERE NOT st.is_development GROUP BY 1 ORDER BY 1`)
	q(&out.ByPlan, `SELECT p.family, max(p.name) AS plan, max(p.price_minor) AS price_minor,
		count(*) FILTER (WHERE su.status = 'active' AND su.gateway IS NOT NULL) AS paying, count(*) FILTER (WHERE su.status = 'trialing') AS trialing,
		count(*) FILTER (WHERE su.status IN ('past_due', 'frozen')) AS unpaid,
		coalesce(sum(CASE WHEN p.interval = 'year' THEN p.price_minor / 12 ELSE p.price_minor END) FILTER (WHERE su.status IN ('active', 'past_due') AND su.gateway IS NOT NULL), 0) AS mrr_minor,
		coalesce((SELECT sum(i.total_minor - i.refunded_minor) FROM platform_invoices i JOIN plans ip ON ip.id = i.plan_id WHERE ip.family = p.family AND i.status = 'paid'), 0) AS collected_minor
		FROM subscriptions su JOIN plans p ON p.id = su.plan_id JOIN stores st ON st.id = su.store_id
		WHERE NOT st.is_development GROUP BY p.family ORDER BY mrr_minor DESC`)
	q(&out.Monthly, `SELECT to_char(m, 'YYYY-MM') AS month,
		coalesce((SELECT sum(amount_minor) FROM platform_payments WHERE kind = 'charge' AND status = 'paid' AND invoice_id IS NOT NULL AND created_at >= m AND created_at < m + interval '1 month'), 0) AS collected_minor,
		coalesce((SELECT sum(amount_minor) FROM platform_payments WHERE kind = 'refund' AND created_at >= m AND created_at < m + interval '1 month'), 0) AS refunded_minor,
		(SELECT count(*) FROM platform_invoices WHERE issued_at >= m AND issued_at < m + interval '1 month') AS invoices,
		(SELECT count(*) FROM platform_payments WHERE status = 'failed' AND created_at >= m AND created_at < m + interval '1 month') AS failed
		FROM generate_series($1::timestamptz, $2::timestamptz, interval '1 month') AS m ORDER BY m`, month.AddDate(0, -11, 0), month)
	q(&out.TopStores, `SELECT st.id AS store_id, st.handle::text AS handle, st.name, p.name AS plan, su.status::text AS status,
		sum(CASE WHEN pp.kind = 'charge' THEN pp.amount_minor ELSE -pp.amount_minor END) AS collected_minor, max(pp.created_at) AS last_payment_at
		FROM platform_payments pp JOIN stores st ON st.id = pp.store_id JOIN subscriptions su ON su.store_id = st.id JOIN plans p ON p.id = su.plan_id
		WHERE pp.status IN ('paid', 'refunded') AND pp.invoice_id IS NOT NULL GROUP BY st.id, st.handle, st.name, p.name, su.status ORDER BY collected_minor DESC LIMIT 20`)
	q(&out.PastDueStores, `SELECT su.store_id, st.handle::text AS handle, st.name, p.name AS plan, su.status::text AS status, su.past_due_since,
		su.past_due_since + make_interval(days => $1) AS freezes_at, su.past_due_since + make_interval(days => $2) AS closes_at, su.dunning_step,
		coalesce((SELECT sum(total_minor) FROM platform_invoices WHERE store_id = su.store_id AND status = 'open'), 0) AS owed_minor
		FROM subscriptions su JOIN stores st ON st.id = su.store_id JOIN plans p ON p.id = su.plan_id
		WHERE su.status IN ('past_due', 'frozen') ORDER BY su.past_due_since LIMIT 200`, s.cfg.FreezeAfterDays, s.cfg.CloseAfterDays)
	q(&out.TrialsEnding, `SELECT su.store_id, st.handle::text AS handle, st.name, p.name AS plan, su.trial_ends_at
		FROM subscriptions su JOIN stores st ON st.id = su.store_id JOIN plans p ON p.id = su.plan_id
		WHERE su.status = 'trialing' AND su.trial_ends_at < $1 ORDER BY su.trial_ends_at LIMIT 50`, now.AddDate(0, 0, 7))
	q(&out.NeedsAttention, `SELECT pp.id, pp.store_id, st.handle::text AS handle, st.name, pp.ref, pp.amount_minor, pp.currency, pp.failure_reason, pp.created_at
		FROM platform_payments pp JOIN stores st ON st.id = pp.store_id
		WHERE pp.invoice_id IS NULL AND pp.status = 'paid' AND pp.kind = 'charge' ORDER BY pp.created_at DESC LIMIT 50`)
	q(&out.Recent, `SELECT pp.id, pp.store_id, st.handle::text AS handle, st.name, pp.kind, pp.status, pp.amount_minor, pp.currency, pp.gateway,
		pp.card_brand, pp.card_last4, i.number AS invoice, pp.failure_reason, pp.created_at
		FROM platform_payments pp JOIN stores st ON st.id = pp.store_id LEFT JOIN platform_invoices i ON i.id = pp.invoice_id
		ORDER BY pp.created_at DESC LIMIT 25`)
	return out, err2
}

// Statement is one store's billing, for the ops console.
type Statement struct {
	Subscription row        `json:"subscription"`
	Totals       row        `json:"totals"`
	NextCharge   *Charge    `json:"next_charge,omitempty"`
	FreezesAt    *time.Time `json:"freezes_at,omitempty"`
	ClosesAt     *time.Time `json:"closes_at,omitempty"`
	Ledger       []row      `json:"ledger"` // invoices issued and money moved, oldest first, with a running balance
	Invoices     []Invoice  `json:"invoices"`
	Payments     []row      `json:"payments"`
	Checkouts    []row      `json:"checkouts"`
	Credits      []row      `json:"credits"`
	Events       []row      `json:"events"`
	Usage        []row      `json:"usage"`
	Partner      row        `json:"partner,omitempty"`
	Profile      Profile    `json:"profile"`
}

// StoreStatement reads everything about a store's billing.
func (s *Service) StoreStatement(ctx context.Context, storeID uuid.UUID) (Statement, error) {
	var out Statement
	subs, err := s.rows(ctx, `SELECT su.id, su.status::text AS status, p.key AS plan_key, p.name AS plan, p.price_minor, p.currency, p.interval,
		su.current_period_start, su.current_period_end, su.trial_ends_at, su.gateway, su.gateway_subscription_ref, su.card_brand, su.card_last4,
		su.last_paid_at, su.past_due_since, su.dunning_step, su.frozen_at, su.cancel_requested_at, su.gateway_cancelled_at, su.cancelled_at,
		su.promo_code::text AS promo_code, su.created_at, st.status::text AS store_status, st.handle::text AS handle, st.name AS store, o.name AS organization
		FROM subscriptions su JOIN plans p ON p.id = su.plan_id JOIN stores st ON st.id = su.store_id JOIN organizations o ON o.id = st.org_id
		WHERE su.store_id = $1`, storeID)
	if err != nil {
		return out, err
	}
	if len(subs) == 1 {
		out.Subscription = subs[0]
	}
	st, err := s.State(ctx, storeID)
	if err == nil {
		out.NextCharge, out.FreezesAt, out.ClosesAt = st.NextCharge, st.FreezesAt, st.ClosesAt
	}
	totals, err := s.rows(ctx, `SELECT
		coalesce(sum(amount_minor) FILTER (WHERE kind = 'charge' AND status = 'paid' AND invoice_id IS NOT NULL), 0) AS paid_minor,
		coalesce(sum(amount_minor) FILTER (WHERE kind = 'refund'), 0) AS refunded_minor,
		coalesce(sum(amount_minor) FILTER (WHERE kind = 'charge' AND status = 'paid' AND invoice_id IS NOT NULL AND created_at >= $2), 0) AS paid_this_month_minor,
		count(*) FILTER (WHERE status = 'failed') AS failed_charges,
		(SELECT coalesce(sum(total_minor), 0) FROM platform_invoices WHERE store_id = $1 AND status = 'open') AS outstanding_minor,
		(SELECT coalesce(sum(amount_minor - used_minor), 0) FROM billing_credits c JOIN stores st ON st.org_id = c.org_id WHERE st.id = $1 AND (c.store_id IS NULL OR c.store_id = $1)) AS credits_minor,
		(SELECT min(created_at) FROM platform_payments WHERE store_id = $1 AND status = 'paid') AS customer_since
		FROM platform_payments WHERE store_id = $1`, storeID, monthStart(s.clock.Now()))
	if err != nil {
		return out, err
	}
	out.Totals = totals[0]
	// The ledger: what the store owed (invoices issued) and paid (payments, refunds).
	if out.Ledger, err = s.rows(ctx, `SELECT at, kind, reference, description, debit_minor, credit_minor,
		sum(debit_minor - credit_minor) OVER (ORDER BY at, ord ROWS UNBOUNDED PRECEDING) AS balance_minor FROM (
		  SELECT issued_at AS at, 0 AS ord, 'invoice' AS kind, number AS reference,
		    coalesce(lines->0->>'description', kind) || CASE WHEN period_start IS NOT NULL THEN ' (' || to_char(period_start AT TIME ZONE 'Asia/Qatar', 'DD Mon YYYY') || ' – ' || to_char(period_end AT TIME ZONE 'Asia/Qatar', 'DD Mon YYYY') || ')' ELSE '' END AS description,
		    total_minor AS debit_minor, 0::bigint AS credit_minor FROM platform_invoices WHERE store_id = $1 AND number IS NOT NULL AND status <> 'void'
		  UNION ALL
		  SELECT created_at, 1, 'payment', ref, coalesce(card_brand || ' ' || card_last4, gateway), 0, amount_minor
		    FROM platform_payments WHERE store_id = $1 AND kind = 'charge' AND status = 'paid' AND invoice_id IS NOT NULL
		  UNION ALL
		  SELECT created_at, 2, 'refund', ref, coalesce(nullif(failure_reason, ''), 'Refund'), amount_minor, 0
		    FROM platform_payments WHERE store_id = $1 AND kind = 'refund'
		  UNION ALL
		  SELECT voided_at, 3, 'uncollectible', number, 'Not collected (store reactivated or closed)', 0, total_minor
		    FROM platform_invoices WHERE store_id = $1 AND status = 'uncollectible'
		) l ORDER BY at, ord`, storeID); err != nil {
		return out, err
	}
	if out.Invoices, err = s.Invoices(ctx, storeID); err != nil {
		return out, err
	}
	var err2 error
	q := func(dst *[]row, sql string) {
		if err2 == nil {
			*dst, err2 = s.rows(ctx, sql, storeID)
		}
	}
	q(&out.Payments, `SELECT pp.id, pp.kind, pp.status, pp.gateway, pp.ref, pp.amount_minor, pp.currency, pp.card_brand, pp.card_last4,
		pp.failure_reason, pp.recurring_ref, i.number AS invoice, pp.created_by, pp.created_at
		FROM platform_payments pp LEFT JOIN platform_invoices i ON i.id = pp.invoice_id WHERE pp.store_id = $1 ORDER BY pp.created_at DESC LIMIT 200`)
	q(&out.Checkouts, `SELECT c.id, c.kind, c.status, coalesce(p.name, c.purpose) AS plan, c.amount_minor, c.first_amount_minor, c.credit_minor, c.promo_code::text AS promo_code,
		c.gateway_ref, c.replaces_ref, c.replaced_cancelled_at, c.failure_reason, c.created_at, c.completed_at
		FROM billing_checkouts c LEFT JOIN plans p ON p.id = c.plan_id WHERE c.store_id = $1 ORDER BY c.created_at DESC LIMIT 50`)
	q(&out.Credits, `SELECT c.id, c.amount_minor, c.used_minor, c.currency, c.reason, c.expires_at, c.created_by, c.created_at
		FROM billing_credits c JOIN stores st ON st.org_id = c.org_id WHERE st.id = $1 AND (c.store_id IS NULL OR c.store_id = $1) ORDER BY c.created_at DESC`)
	q(&out.Events, `SELECT kind, data, actor, created_at FROM billing_events WHERE store_id = $1 ORDER BY created_at DESC LIMIT 200`)
	q(&out.Usage, `SELECT period_day, metric, quantity FROM usage_records WHERE store_id = $1 AND period_day > current_date - 30 ORDER BY period_day, metric`)
	if err2 != nil {
		return out, err2
	}
	partners, err := s.rows(ctx, `SELECT o.name AS partner, r.share_percent, r.started_at, r.ends_at,
		coalesce((SELECT sum(amount_minor) FROM partner_earnings e WHERE e.store_id = r.store_id AND e.status <> 'reversed'), 0) AS earned_minor
		FROM partner_referrals r JOIN organizations o ON o.id = r.partner_org_id WHERE r.store_id = $1`, storeID)
	if err != nil {
		return out, err
	}
	if len(partners) == 1 {
		out.Partner = partners[0]
	}
	out.Profile, err = s.Profile(ctx, storeID)
	return out, err
}

// PlatformInvoices lists invoices across stores (ops), newest first.
func (s *Service) PlatformInvoices(ctx context.Context, status, store, month string) ([]row, error) {
	var from, to *time.Time
	if m, err := time.ParseInLocation("2006-01", month, doha); err == nil {
		end := m.AddDate(0, 1, 0)
		from, to = &m, &end
	}
	return s.rows(ctx, `SELECT i.id, i.number, i.kind, i.status::text AS status, i.currency, i.total_minor, i.refunded_minor, i.issued_at, i.due_at, i.paid_at,
		i.period_start, i.period_end, i.attempts, i.store_id, st.handle::text AS handle, st.name AS store, p.name AS plan
		FROM platform_invoices i JOIN stores st ON st.id = i.store_id LEFT JOIN plans p ON p.id = i.plan_id
		WHERE i.number IS NOT NULL AND ($1 = '' OR i.status::text = $1)
		  AND ($2 = '' OR st.handle::text ILIKE '%' || $2 || '%' OR st.name ILIKE '%' || $2 || '%' OR i.number ILIKE '%' || $2 || '%')
		  AND ($3::timestamptz IS NULL OR (i.issued_at >= $3::timestamptz AND i.issued_at < $4::timestamptz))
		ORDER BY i.issued_at DESC LIMIT 500`, status, store, from, to)
}

// PlatformPayments lists payments across stores (ops).
func (s *Service) PlatformPayments(ctx context.Context, status, kind string) ([]row, error) {
	return s.rows(ctx, `SELECT pp.id, pp.kind, pp.status, pp.gateway, pp.ref, pp.amount_minor, pp.currency, pp.card_brand, pp.card_last4,
		pp.failure_reason, i.number AS invoice, pp.store_id, st.handle::text AS handle, st.name AS store, pp.created_by, pp.created_at
		FROM platform_payments pp JOIN stores st ON st.id = pp.store_id LEFT JOIN platform_invoices i ON i.id = pp.invoice_id
		WHERE ($1 = '' OR pp.status = $1) AND ($2 = '' OR pp.kind = $2) ORDER BY pp.created_at DESC LIMIT 500`, status, kind)
}

// Webhooks lists recent gateway calls (ops support).
func (s *Service) Webhooks(ctx context.Context) ([]row, error) {
	return s.rows(ctx, `SELECT id, gateway, payment_ref, status_id, signature_ok, result, received_at, body FROM billing_webhooks ORDER BY received_at DESC LIMIT 200`)
}

// InvoicePayments lists the payments on an invoice.
func (s *Service) InvoicePayments(ctx context.Context, invoiceID uuid.UUID) ([]row, error) {
	return s.rows(ctx, `SELECT id, kind, status, gateway, ref, amount_minor, currency, card_brand, card_last4, failure_reason, created_by, created_at
		FROM platform_payments WHERE invoice_id = $1 ORDER BY created_at`, invoiceID)
}

// SetCollection switches how a store pays: by card (the gateway's
// schedule), or by invoice and bank transfer (Enterprise), from a date.
func (s *Service) SetCollection(ctx context.Context, storeID uuid.UUID, method string, periodEnd *time.Time, actor string) error {
	if method != "bank_transfer" && method != "manual" {
		return ErrBillingUnavailable
	}
	var x sub
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if x, err = s.loadSub(ctx, tx, storeID, true); err != nil {
			return err
		}
		end := x.PeriodEnd
		if periodEnd != nil {
			end = *periodEnd
		}
		if _, err := tx.Exec(ctx, `UPDATE subscriptions SET gateway = $2, status = CASE WHEN status = 'trialing' THEN 'active' ELSE status END,
			current_period_end = $3, last_paid_at = coalesce(last_paid_at, $4), version = version + 1 WHERE id = $1`, x.ID, method, end, s.clock.Now()); err != nil {
			return err
		}
		return s.event(ctx, tx, storeID, "collection_changed", actor, map[string]any{"method": method, "period_end": end})
	})
	if err != nil {
		return err
	}
	// The card schedule stops: from now on ops invoices this store.
	if gw := s.gateway(ctx); gw != nil && x.GatewayRef != nil && x.GatewayCancelledAt == nil {
		if err := gw.CancelRecurring(ctx, *x.GatewayRef); err == nil {
			_, _ = s.pool.Exec(ctx, `UPDATE subscriptions SET gateway_cancelled_at = $2, gateway_subscription_ref = NULL WHERE id = $1`, x.ID, s.clock.Now())
		}
	}
	s.refresh(ctx, storeID, false)
	return nil
}
