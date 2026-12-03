package opsapi

import (
	"encoding/csv"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/money"
)

func (s *Service) httpPartners(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	status := r.URL.Query().Get("status")
	rows, err := s.d.Platform.Query(r.Context(), `SELECT o.id, o.name, o.country, o.billing_email::text AS email, o.partner_status::text AS status,
		o.created_at, pp.website, pp.services, pp.team_size, pp.approved_at,
		(SELECT count(*) FROM partner_referrals pr WHERE pr.partner_org_id = o.id) AS referrals,
		(SELECT count(*) FROM stores st WHERE st.org_id = o.id) AS stores
		FROM organizations o LEFT JOIN partner_profiles pp ON pp.org_id = o.id
		WHERE o.type = 'partner' AND ($1 = '' OR o.partner_status::text = $1)
		ORDER BY (o.partner_status = 'pending') DESC, o.created_at DESC LIMIT 200`, status)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToMap)
	if list == nil {
		list = []map[string]any{}
	}
	return map[string]any{"data": list}, err
}

func (s *Service) httpPartner(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	rows, err := s.d.Platform.Query(ctx, `SELECT o.id, o.name, o.country, o.billing_email::text AS email, o.partner_status::text AS status, o.created_at,
		o.referral_code, pp.website, pp.services, pp.team_size, pp.agreement_version, pp.agreement_accepted_at, pp.approved_at,
		pp.payout_details_encrypted IS NOT NULL AS payout_details_on_file
		FROM organizations o LEFT JOIN partner_profiles pp ON pp.org_id = o.id WHERE o.id = $1 AND o.type = 'partner'`, id)
	if err != nil {
		return nil, err
	}
	p, err := pgx.CollectExactlyOneRow(rows, pgx.RowToMap)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errs.NotFound("partner_not_found", "Partner not found.")
	}
	if err != nil {
		return nil, err
	}
	many := func(q string) []map[string]any {
		rows, err := s.d.Platform.Query(ctx, q, id)
		if err != nil {
			return []map[string]any{}
		}
		out, _ := pgx.CollectRows(rows, pgx.RowToMap)
		if out == nil {
			out = []map[string]any{}
		}
		return out
	}
	p["members"] = many(`SELECT u.email::text AS email, u.name, m.role FROM organization_members m JOIN users u ON u.id = m.user_id WHERE m.org_id = $1`)
	p["referrals"] = many(`SELECT pr.id, pr.store_id, st.name AS store, st.status::text AS store_status, pr.source, pr.share_percent, pr.started_at, pr.ends_at
		FROM partner_referrals pr LEFT JOIN stores st ON st.id = pr.store_id WHERE pr.partner_org_id = $1 ORDER BY pr.started_at DESC LIMIT 200`)
	p["earnings"] = many(`SELECT currency, status::text AS status, sum(amount_minor) AS amount_minor, count(*) AS entries
		FROM partner_earnings WHERE partner_org_id = $1 GROUP BY currency, status ORDER BY currency, status`)
	p["payouts"] = many(`SELECT id, period, amount_minor, currency, status, reference, paid_at, created_at FROM partner_payouts
		WHERE partner_org_id = $1 ORDER BY created_at DESC LIMIT 50`)
	return p, nil
}

func (s *Service) httpPartnerStatus(status string) handlerFunc {
	return func(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
		ctx := r.Context()
		id, err := uuidArg(r, "id")
		if err != nil {
			return nil, err
		}
		return nil, pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE organizations SET partner_status = $2::partner_status, version = version + 1
				WHERE id = $1 AND type = 'partner'`, id, status)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return errs.NotFound("partner_not_found", "Partner not found.")
			}
			if status == "approved" {
				_, err = tx.Exec(ctx, `UPDATE partner_profiles SET approved_by_ops = $2, approved_at = coalesce(approved_at, now()) WHERE org_id = $1`, id, o.UserID)
			}
			return err
		})
	}
}

// ---------- payouts ----------

func (s *Service) httpPayouts(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	status := r.URL.Query().Get("status")
	rows, err := s.d.Platform.Query(r.Context(), `SELECT p.id, p.partner_org_id, o.name AS partner, p.period, p.amount_minor, p.currency, p.status,
		p.reference, p.paid_at, p.created_at,
		coalesce((SELECT pp.payout_details_encrypted IS NOT NULL FROM partner_profiles pp WHERE pp.org_id = p.partner_org_id), false) AS payout_details_on_file
		FROM partner_payouts p JOIN organizations o ON o.id = p.partner_org_id
		WHERE $1 = '' OR p.status = $1 ORDER BY p.created_at DESC LIMIT 500`, status)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToMap)
	if list == nil {
		list = []map[string]any{}
	}
	return map[string]any{"data": list}, err
}

var periodRe = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])$`)

// httpGeneratePayouts gathers each partner's payable earnings up to the end
// of a month into a payout waiting for approval (one per partner and currency).
func (s *Service) httpGeneratePayouts(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ctx := r.Context()
	var in struct {
		Period string `json:"period"` // YYYY-MM
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if !periodRe.MatchString(in.Period) {
		return nil, errs.Invalid("invalid_period", "Give the month as YYYY-MM.")
	}
	start, _ := time.Parse("2006-01", in.Period)
	end := start.AddDate(0, 1, 0)
	if end.After(s.now()) {
		return nil, errs.Invalid("period_open", "Pay out a month only after it has ended.")
	}
	created := 0
	err := pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT partner_org_id, currency, sum(amount_minor) FROM partner_earnings
			WHERE status IN ('accrued', 'payable') AND payout_id IS NULL AND created_at < $1
			AND (payable_after IS NULL OR payable_after <= $2)
			GROUP BY partner_org_id, currency HAVING sum(amount_minor) > 0`, end, s.now())
		if err != nil {
			return err
		}
		type group struct {
			org      uuid.UUID
			currency string
			amount   int64
		}
		groups, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (group, error) {
			var g group
			return g, r.Scan(&g.org, &g.currency, &g.amount)
		})
		if err != nil {
			return err
		}
		for _, g := range groups {
			id := ids.New()
			if _, err := tx.Exec(ctx, `INSERT INTO partner_payouts (id, partner_org_id, amount_minor, currency, period, status)
				VALUES ($1, $2, $3, $4, $5, 'pending_approval')`, id, g.org, g.amount, g.currency, in.Period); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE partner_earnings SET payout_id = $1, status = 'payable'
				WHERE partner_org_id = $2 AND currency = $3 AND status IN ('accrued', 'payable') AND payout_id IS NULL AND created_at < $4
				AND (payable_after IS NULL OR payable_after <= $5)`, id, g.org, g.currency, end, s.now()); err != nil {
				return err
			}
			created++
		}
		return nil
	})
	return map[string]any{"created": created}, err
}

func (s *Service) httpApprovePayout(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	tag, err := s.d.Platform.Exec(r.Context(), `UPDATE partner_payouts SET status = 'approved' WHERE id = $1 AND status = 'pending_approval'`, id)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, errs.Conflict("not_pending", "Only payouts waiting for approval can be approved.")
	}
	return nil, nil
}

func (s *Service) httpMarkPaid(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Reference string `json:"reference"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if len(in.Reference) < 3 {
		return nil, errs.Invalid("reference_required", "Give the bank transfer reference.")
	}
	return nil, pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE partner_payouts SET status = 'paid', reference = $2, paid_at = now() WHERE id = $1 AND status = 'approved'`,
			id, in.Reference)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.Conflict("not_approved", "Only approved payouts can be marked paid.")
		}
		_, err = tx.Exec(ctx, `UPDATE partner_earnings SET status = 'paid' WHERE payout_id = $1`, id)
		return err
	})
}

// httpBankFile exports approved payouts as CSV for the bank's bulk transfer.
func (s *Service) httpBankFile(w http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	rows, err := s.d.Platform.Query(r.Context(), `SELECT p.id, o.name, coalesce(o.billing_email::text, ''), p.period, p.amount_minor, p.currency,
		coalesce((SELECT pp.payout_details_encrypted IS NOT NULL FROM partner_profiles pp WHERE pp.org_id = p.partner_org_id), false)
		FROM partner_payouts p JOIN organizations o ON o.id = p.partner_org_id WHERE p.status = 'approved' ORDER BY o.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="sooquna-partner-payouts-`+s.now().Format("2006-01-02")+`.csv"`)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"payout_id", "partner", "email", "period", "amount", "currency", "bank_details_on_file"})
	for rows.Next() {
		var id uuid.UUID
		var name, email, period, currency string
		var amount int64
		var onFile bool
		if err := rows.Scan(&id, &name, &email, &period, &amount, &currency, &onFile); err != nil {
			return nil, err
		}
		_ = cw.Write([]string{id.String(), name, email, period, decimal(amount, currency), currency, strconv.FormatBool(onFile)})
	}
	cw.Flush()
	return streamed, rows.Err()
}

// decimal formats minor units with the currency's own decimals (KWD has 3).
func decimal(minor int64, currency string) string {
	exp, err := money.Currency(currency).Exponent()
	if err != nil {
		exp = 2
	}
	f := float64(minor)
	for range exp {
		f /= 10
	}
	return strconv.FormatFloat(f, 'f', exp, 64)
}
