package opsapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

func (s *Service) rows(r *http.Request, q string, args ...any) ([]map[string]any, error) {
	rows, err := s.d.Platform.Query(r.Context(), q, args...)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToMap)
	if list == nil {
		list = []map[string]any{}
	}
	return list, err
}

func (s *Service) httpBillingOverview(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	byStatus, err := s.rows(r, `SELECT status::text AS status, count(*) AS stores FROM subscriptions GROUP BY status ORDER BY status`)
	if err != nil {
		return nil, err
	}
	mrr, err := s.rows(r, `SELECT p.currency, sum(CASE WHEN p.interval = 'year' THEN p.price_minor / 12 ELSE p.price_minor END) AS mrr_minor, count(*) AS paying
		FROM subscriptions su JOIN plans p ON p.id = su.plan_id JOIN stores st ON st.id = su.store_id
		WHERE su.status IN ('active', 'past_due') AND NOT st.is_development GROUP BY p.currency`)
	if err != nil {
		return nil, err
	}
	trials, err := s.rows(r, `SELECT su.store_id, st.handle::text AS handle, st.name, p.name AS plan, su.trial_ends_at
		FROM subscriptions su JOIN stores st ON st.id = su.store_id JOIN plans p ON p.id = su.plan_id
		WHERE su.status = 'trialing' AND su.trial_ends_at < now() + interval '7 days' ORDER BY su.trial_ends_at LIMIT 50`)
	if err != nil {
		return nil, err
	}
	pastDue, err := s.rows(r, `SELECT su.store_id, st.handle::text AS handle, st.name, p.name AS plan, su.status::text AS status, su.updated_at
		FROM subscriptions su JOIN stores st ON st.id = su.store_id JOIN plans p ON p.id = su.plan_id
		WHERE su.status IN ('past_due', 'frozen') ORDER BY su.updated_at LIMIT 100`)
	if err != nil {
		return nil, err
	}
	return map[string]any{"by_status": byStatus, "mrr": mrr, "trials_ending": trials, "past_due": pastDue,
		// Platform invoices and card payments arrive with paid plans (spec 29).
		"invoices_available": false}, nil
}

func (s *Service) httpSubscriptions(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	q := r.URL.Query()
	list, err := s.rows(r, `SELECT su.store_id, st.handle::text AS handle, st.name, p.name AS plan, p.key AS plan_key, p.family, p.plan_version,
		su.status::text AS status, su.trial_ends_at, su.current_period_end, su.cancel_at_period_end, su.billing_currency
		FROM subscriptions su JOIN stores st ON st.id = su.store_id JOIN plans p ON p.id = su.plan_id
		WHERE ($1 = '' OR su.status::text = $1) AND ($2 = '' OR p.family = $2)
		ORDER BY su.updated_at DESC LIMIT 500`, q.Get("status"), q.Get("family"))
	return map[string]any{"data": list}, err
}

func (s *Service) httpPlans(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.rows(r, `SELECT p.id, p.key, p.family, p.plan_version, p.name, p.interval, p.price_minor, p.currency, p.features, p.limits,
		p.active, p.visible_public, p.sort, p.created_at, (SELECT count(*) FROM subscriptions su WHERE su.plan_id = p.id) AS subscribers
		FROM plans p ORDER BY p.sort, p.family, p.plan_version DESC`)
	return map[string]any{"data": list}, err
}

var familyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,39}$`)

// httpCreatePlanVersion publishes a new version of a plan family (or a new
// family). Its key is the family for v1, family_vN after. When public, it
// replaces the older versions on the pricing page; their subscribers keep
// them until migrated.
func (s *Service) httpCreatePlanVersion(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ctx := r.Context()
	var in struct {
		Family        string          `json:"family"`
		Name          string          `json:"name"`
		Interval      string          `json:"interval"`
		PriceMinor    int64           `json:"price_minor"`
		Currency      string          `json:"currency"`
		Features      json.RawMessage `json:"features"`
		Limits        json.RawMessage `json:"limits"`
		VisiblePublic bool            `json:"visible_public"`
		Sort          int             `json:"sort"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if !familyRe.MatchString(in.Family) || strings.TrimSpace(in.Name) == "" || (in.Interval != "month" && in.Interval != "year") ||
		in.PriceMinor < 0 || len(in.Currency) != 3 {
		return nil, errs.Invalid("invalid_plan", "Give a family key (a-z, 0-9, _), a name, month or year, a price and a currency.")
	}
	for _, raw := range []json.RawMessage{in.Features, in.Limits} {
		var m map[string]any
		if len(raw) > 0 && json.Unmarshal(raw, &m) != nil {
			return nil, errs.Invalid("invalid_plan", "Features and limits are JSON objects.")
		}
	}
	if len(in.Features) == 0 {
		in.Features = json.RawMessage("{}")
	}
	if len(in.Limits) == 0 {
		in.Limits = json.RawMessage("{}")
	}
	id := ids.New()
	var key string
	var version int
	err := pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(plan_version), 0) + 1 FROM plans WHERE family = $1`, in.Family).Scan(&version); err != nil {
			return err
		}
		key = in.Family
		if version > 1 {
			key = in.Family + "_v" + itoa(version)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO plans (id, key, family, plan_version, name, interval, price_minor, currency, features, limits,
			active, visible_public, sort) VALUES ($1, $2, $3, $4, $5, $6, $7, upper($8), $9, $10, true, $11, $12)`,
			id, key, in.Family, version, strings.TrimSpace(in.Name), in.Interval, in.PriceMinor, in.Currency, in.Features, in.Limits,
			in.VisiblePublic, in.Sort); err != nil {
			var pg *pgconn.PgError
			if errors.As(err, &pg) && pg.Code == "23505" {
				return errs.Conflict("plan_exists", "A plan with this key exists.")
			}
			return err
		}
		if in.VisiblePublic {
			_, err := tx.Exec(ctx, `UPDATE plans SET visible_public = false WHERE family = $1 AND id <> $2`, in.Family, id)
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "key": key, "plan_version": version}, nil
}

func (s *Service) httpUpdatePlan(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Name          *string `json:"name"`
		Active        *bool   `json:"active"`
		VisiblePublic *bool   `json:"visible_public"`
		Sort          *int    `json:"sort"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Active != nil && !*in.Active {
		var n int
		if err := s.d.Platform.QueryRow(r.Context(), `SELECT count(*) FROM subscriptions WHERE plan_id = $1`, id).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, errs.Conflict("plan_in_use", "Migrate this plan's subscribers before retiring it.")
		}
	}
	tag, err := s.d.Platform.Exec(r.Context(), `UPDATE plans SET name = coalesce($2, name), active = coalesce($3, active),
		visible_public = coalesce($4, visible_public), sort = coalesce($5, sort) WHERE id = $1`, id, in.Name, in.Active, in.VisiblePublic, in.Sort)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, errs.NotFound("plan_not_found", "Plan not found.")
	}
	return nil, nil
}

// httpMigratePlan moves a plan version's subscribers to another plan.
func (s *Service) httpMigratePlan(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ctx := r.Context()
	from, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		To uuid.UUID `json:"to_plan_id"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	var stores []uuid.UUID
	err = pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM plans WHERE id = $1 AND active) AND $1 <> $2`, in.To, from).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return errs.Invalid("invalid_plan", "Choose another, active plan.")
		}
		rows, err := tx.Query(ctx, `UPDATE subscriptions SET plan_id = $2, version = version + 1 WHERE plan_id = $1 RETURNING store_id`, from, in.To)
		if err != nil {
			return err
		}
		stores, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, id := range stores {
		s.d.Services.Billing.InvalidatePlan(ctx, id)
	}
	return map[string]any{"migrated": len(stores)}, nil
}

func (s *Service) httpCredits(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.rows(r, `SELECT c.id, c.org_id, o.name AS organization, c.store_id, st.name AS store, c.amount_minor, c.used_minor, c.currency,
		c.reason, c.expires_at, c.created_by, c.created_at
		FROM billing_credits c JOIN organizations o ON o.id = c.org_id LEFT JOIN stores st ON st.id = c.store_id
		ORDER BY c.created_at DESC LIMIT 500`)
	return map[string]any{"data": list}, err
}

func (s *Service) httpPromoCodes(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.rows(r, `SELECT code::text AS code, description, rules, max_redemptions, redemptions, expires_at, active, created_by, created_at
		FROM promo_codes ORDER BY created_at DESC`)
	return map[string]any{"data": list}, err
}

var promoRe = regexp.MustCompile(`^[A-Za-z0-9_-]{3,40}$`)

func (s *Service) httpSavePromoCode(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	code := chiParam(r, "code")
	if !promoRe.MatchString(code) {
		return nil, errs.Invalid("invalid_code", "Codes are 3-40 letters, digits, - or _.")
	}
	var in struct {
		Description    string     `json:"description"`
		Rules          promoRules `json:"rules"`
		MaxRedemptions *int       `json:"max_redemptions"`
		ExpiresAt      *time.Time `json:"expires_at"`
		Active         bool       `json:"active"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if err := in.Rules.validate(); err != nil {
		return nil, err
	}
	rules, _ := json.Marshal(in.Rules)
	_, err := s.d.Platform.Exec(r.Context(), `INSERT INTO promo_codes (code, description, rules, max_redemptions, expires_at, active, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (code) DO UPDATE SET description = excluded.description, rules = excluded.rules, max_redemptions = excluded.max_redemptions,
		  expires_at = excluded.expires_at, active = excluded.active`, code, in.Description, rules, in.MaxRedemptions, in.ExpiresAt, in.Active, o.Email)
	return nil, err
}

type promoRules struct {
	PercentOff            int      `json:"percent_off,omitempty"`
	AmountOffMinor        int64    `json:"amount_off_minor,omitempty"`
	Currency              string   `json:"currency,omitempty"`
	Months                int      `json:"months,omitempty"`
	Plans                 []string `json:"plans,omitempty"` // families
	FirstSubscriptionOnly bool     `json:"first_subscription_only,omitempty"`
}

func (p promoRules) validate() error {
	switch {
	case (p.PercentOff > 0) == (p.AmountOffMinor > 0):
		return errs.Invalid("invalid_rules", "Give either a percentage or an amount off.")
	case p.PercentOff < 0 || p.PercentOff > 100:
		return errs.Invalid("invalid_rules", "Percent off is 1 to 100.")
	case p.AmountOffMinor > 0 && len(p.Currency) != 3:
		return errs.Invalid("invalid_rules", "An amount off needs its currency.")
	case p.Months < 0 || p.Months > 36:
		return errs.Invalid("invalid_rules", "Months is 0 (forever) to 36.")
	}
	return nil
}
