package opsapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/errs"
)

// ---------- support: canned responses ----------

func (s *Service) httpCanned(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.rows(r, `SELECT c.id, c.title, c.category, c.body, coalesce(u.name, '') AS author, c.updated_at
		FROM ops_canned_responses c LEFT JOIN ops_users u ON u.id = c.created_by ORDER BY c.category, c.title`)
	return map[string]any{"data": list, "helpdesk_url": s.cfg.HelpdeskURL}, err
}

func (s *Service) httpSaveCanned(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	var in struct {
		Title    string `json:"title"`
		Category string `json:"category"`
		Body     string `json:"body"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.Title, in.Body = strings.TrimSpace(in.Title), strings.TrimSpace(in.Body)
	if in.Title == "" || in.Body == "" || len(in.Title) > 200 || len(in.Body) > 10000 {
		return nil, errs.Invalid("invalid_response", "Give a title and the reply text.")
	}
	if in.Category == "" {
		in.Category = "general"
	}
	id := uuid.New()
	if cid := chiParam(r, "cid"); cid != "new" {
		var err error
		if id, err = uuid.Parse(cid); err != nil {
			return nil, errs.NotFound("not_found", "Reply not found.")
		}
	}
	_, err := s.d.Platform.Exec(r.Context(), `INSERT INTO ops_canned_responses (id, title, category, body, created_by) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (id) DO UPDATE SET title = excluded.title, category = excluded.category, body = excluded.body, updated_at = now()`,
		id, in.Title, in.Category, in.Body, o.UserID)
	return map[string]any{"id": id}, err
}

func (s *Service) httpDeleteCanned(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "cid")
	if err != nil {
		return nil, err
	}
	_, err = s.d.Platform.Exec(r.Context(), `DELETE FROM ops_canned_responses WHERE id = $1`, id)
	return nil, err
}

// ---------- metrics ----------

// httpMetrics is the business dashboard. Money is grouped by currency:
// nothing is converted (there's no FX source yet), so sums never mix
// currencies.
func (s *Service) httpMetrics(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if days <= 0 || days > 365 {
		days = 30
	}
	period := strconv.Itoa(days) + " days"
	type query struct {
		key, sql string
	}
	out := map[string]any{"days": days}
	for _, q := range []query{
		{"signups", `SELECT date_trunc('day', created_at)::date AS day, count(*) AS users FROM users
			WHERE created_at > now() - $1::interval GROUP BY 1 ORDER BY 1`},
		{"stores_created", `SELECT date_trunc('day', created_at)::date AS day, count(*) FILTER (WHERE NOT is_development) AS stores,
			count(*) FILTER (WHERE is_development) AS development FROM stores WHERE created_at > now() - $1::interval GROUP BY 1 ORDER BY 1`},
		{"mrr", `SELECT p.currency, sum(CASE WHEN p.interval = 'year' THEN p.price_minor / 12 ELSE p.price_minor END) AS mrr_minor,
			sum(CASE WHEN p.interval = 'year' THEN p.price_minor ELSE p.price_minor * 12 END) AS arr_minor, count(*) AS paying
			FROM subscriptions su JOIN plans p ON p.id = su.plan_id JOIN stores st ON st.id = su.store_id
			WHERE su.status IN ('active', 'past_due') AND NOT st.is_development AND $1::interval IS NOT NULL GROUP BY p.currency`},
		// Of the trials that ended in the period, the share now paying.
		{"trial_conversion", `SELECT count(*) AS trials_ended, count(*) FILTER (WHERE su.status IN ('active', 'past_due')) AS converted
			FROM subscriptions su JOIN stores st ON st.id = su.store_id
			WHERE su.trial_ends_at BETWEEN now() - $1::interval AND now() AND NOT st.is_development`},
		{"churn", `SELECT count(*) FILTER (WHERE su.status = 'cancelled' AND su.updated_at > now() - $1::interval) AS cancelled,
			count(*) FILTER (WHERE su.status IN ('active', 'past_due')) AS active
			FROM subscriptions su JOIN stores st ON st.id = su.store_id WHERE NOT st.is_development`},
		{"gmv", `SELECT currency, sum(total) AS gmv_minor, count(*) AS orders, count(DISTINCT store_id) AS stores FROM orders
			WHERE cancelled_at IS NULL AND NOT is_sample AND processed_at > now() - $1::interval GROUP BY currency ORDER BY 2 DESC`},
		{"gmv_daily", `SELECT date_trunc('day', processed_at)::date AS day, currency, sum(total) AS gmv_minor, count(*) AS orders FROM orders
			WHERE cancelled_at IS NULL AND NOT is_sample AND processed_at > now() - $1::interval GROUP BY 1, 2 ORDER BY 1`},
		{"active_stores", `SELECT count(DISTINCT store_id) AS with_orders FROM orders WHERE NOT is_sample AND processed_at > now() - $1::interval`},
		{"stores_by_status", `SELECT status::text AS status, count(*) AS stores FROM stores WHERE $1::interval IS NOT NULL GROUP BY status ORDER BY status`},
		{"payments_by_gateway", `SELECT provider, currency, sum(amount) FILTER (WHERE kind IN ('sale', 'capture') AND status = 'success') AS volume_minor,
			count(*) FILTER (WHERE kind IN ('sale', 'capture') AND status = 'success') AS payments,
			count(*) FILTER (WHERE status IN ('failure', 'error')) AS failures,
			count(*) FILTER (WHERE kind = 'chargeback') AS chargebacks
			FROM payment_transactions WHERE created_at > now() - $1::interval AND NOT test GROUP BY provider, currency ORDER BY 3 DESC NULLS LAST`},
		{"top_api_errors", `SELECT surface, method, path, count(*) AS errors FROM api_request_logs
			WHERE status >= 500 AND created_at > now() - least($1::interval, interval '30 days') GROUP BY 1, 2, 3 ORDER BY 4 DESC LIMIT 20`},
		// Launch events coming up (specs-v2/57 via 31): big sales for capacity planning.
		{"upcoming_launches", `SELECT st.name AS store, le.name, le.status, le.starts_at, le.ends_at, count(a.id) AS changes,
			coalesce(sum(CASE WHEN a.kind = 'prices' THEN coalesce(jsonb_array_length(a.params->'changes'), 0) ELSE 0 END), 0) AS price_changes
			FROM launch_events le JOIN stores st ON st.id = le.store_id
			LEFT JOIN launch_event_actions a ON a.store_id = le.store_id AND a.event_id = le.id
			WHERE le.status IN ('scheduled', 'running', 'live') AND le.starts_at < now() + interval '14 days' AND $1::interval IS NOT NULL
			GROUP BY st.name, le.store_id, le.id ORDER BY le.starts_at LIMIT 50`},
		{"top_job_failures", `SELECT kind, count(*) AS failures, max(finalized_at) AS last FROM river_job
			WHERE state = 'discarded' AND finalized_at > now() - $1::interval GROUP BY kind ORDER BY 2 DESC LIMIT 20`},
	} {
		list, err := s.rows(r, q.sql, period)
		if err != nil {
			return nil, err
		}
		out[q.key] = list
	}
	return out, nil
}

// ---------- data requests (GDPR / PDPL) across stores ----------

func (s *Service) httpPrivacyRequests(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	status := r.URL.Query().Get("status")
	list, err := s.rows(r, `SELECT p.id, p.store_id, st.handle::text AS handle, st.name AS store, p.kind, p.status, p.source, p.requested_at,
		p.completed_at, p.result ->> 'error' AS error,
		extract(epoch FROM (coalesce(p.completed_at, now()) - p.requested_at)) / 86400 AS age_days
		FROM privacy_requests p JOIN stores st ON st.id = p.store_id
		WHERE ($1 = '' OR p.status = $1) ORDER BY (p.status IN ('pending', 'processing', 'failed')) DESC, p.requested_at LIMIT 500`, status)
	return map[string]any{"data": list, "deadline_days": 30}, err
}
