package opsapi

import (
	"net/http"
	"strconv"
)

// httpAIMetrics is the AI Builder's cost and quality dashboard (brief
// section 9): cost per store, per task type and per model, and the rates
// that say whether it works: escalations, validation failures, applies,
// thumbs down. Costs are US$ (the API's currency); credits are what
// merchants used.
func (s *Service) httpAIMetrics(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if days <= 0 || days > 365 {
		days = 30
	}
	period := strconv.Itoa(days) + " days"
	out := map[string]any{"days": days}
	for _, q := range []struct{ key, sql string }{
		{"totals", `SELECT count(*) AS jobs, coalesce(sum(cost_usd), 0)::float8 AS cost_usd, coalesce(sum(credits), 0)::float8 AS credits,
			count(DISTINCT store_id) AS stores,
			round(100.0 * count(*) FILTER (WHERE escalations > 0) / greatest(count(*), 1), 1) AS escalation_rate,
			round(100.0 * count(*) FILTER (WHERE validation_failures > 0) / greatest(count(*), 1), 1) AS validation_failure_rate,
			round(100.0 * count(*) FILTER (WHERE status = 'failed') / greatest(count(*), 1), 1) AS failure_rate,
			round(100.0 * count(*) FILTER (WHERE feedback = -1) / greatest(count(*) FILTER (WHERE feedback IS NOT NULL), 1), 1) AS thumbs_down_rate
			FROM ai_jobs WHERE created_at > now() - $1::interval`},
		{"apply_rate", `SELECT count(*) AS changesets, count(*) FILTER (WHERE c.status IN ('applied', 'undone')) AS applied,
			count(*) FILTER (WHERE c.status = 'undone') AS undone, count(*) FILTER (WHERE c.status = 'discarded') AS discarded
			FROM ai_changesets c WHERE c.created_at > now() - $1::interval
			  AND EXISTS (SELECT 1 FROM ai_changeset_items i WHERE i.store_id = c.store_id AND i.changeset_id = c.id)`},
		{"by_store", `SELECT st.handle, st.name, count(*) AS jobs, sum(j.cost_usd)::float8 AS cost_usd, sum(j.credits)::float8 AS credits
			FROM ai_jobs j JOIN stores st ON st.id = j.store_id WHERE j.created_at > now() - $1::interval
			GROUP BY st.handle, st.name ORDER BY 4 DESC LIMIT 50`},
		{"by_task", `SELECT task_type, count(*) AS jobs, sum(cost_usd)::float8 AS cost_usd, round(avg(cost_usd), 4)::float8 AS avg_cost_usd,
			round(avg(turns), 1)::float8 AS avg_turns, count(*) FILTER (WHERE escalations > 0) AS escalated,
			count(*) FILTER (WHERE status = 'budget') AS hit_budget, count(*) FILTER (WHERE feedback = -1) AS thumbs_down
			FROM ai_jobs WHERE created_at > now() - $1::interval GROUP BY task_type ORDER BY 3 DESC`},
		{"by_model", `SELECT tier, model, count(*) AS calls, count(*) FILTER (WHERE batch) AS batched, sum(cost_usd)::float8 AS cost_usd,
			sum(input_tokens) AS input_tokens, sum(output_tokens) AS output_tokens, sum(cache_read_tokens) AS cache_read_tokens,
			round(100.0 * sum(cache_read_tokens) / greatest(sum(input_tokens + cache_read_tokens + cache_write_tokens), 1), 1) AS cache_hit_pct,
			round(avg(latency_ms) FILTER (WHERE NOT batch))::int AS avg_latency_ms,
			count(*) FILTER (WHERE outcome = 'unavailable') AS unavailable, count(*) FILTER (WHERE outcome = 'refused') AS refused
			FROM ai_calls WHERE created_at > now() - $1::interval GROUP BY tier, model ORDER BY 5 DESC`},
		{"daily", `SELECT date_trunc('day', created_at)::date AS day, count(*) AS calls, sum(cost_usd)::float8 AS cost_usd
			FROM ai_calls WHERE created_at > now() - $1::interval GROUP BY 1 ORDER BY 1`},
		// specs-v2/54: drafts, translations and the assistant (one call each).
		{"requests_by_feature", `SELECT feature, count(*) AS requests, sum(cost_usd)::float8 AS cost_usd, sum(credits)::float8 AS credits,
			count(DISTINCT store_id) AS stores, count(*) FILTER (WHERE status <> 'ok') AS failed
			FROM ai_requests WHERE created_at > now() - $1::interval GROUP BY feature ORDER BY 3 DESC`},
		{"requests_by_store", `SELECT st.handle, st.name, count(*) AS requests, sum(r.cost_usd)::float8 AS cost_usd, sum(r.credits)::float8 AS credits,
			count(DISTINCT r.user_id) AS people
			FROM ai_requests r JOIN stores st ON st.id = r.store_id WHERE r.created_at > now() - $1::interval
			GROUP BY st.handle, st.name ORDER BY 3 DESC LIMIT 50`},
		{"thumbs_down", `SELECT st.handle, j.task_type, j.feedback_comment, j.created_at FROM ai_jobs j JOIN stores st ON st.id = j.store_id
			WHERE j.feedback = -1 AND j.created_at > now() - $1::interval ORDER BY j.created_at DESC LIMIT 30`},
	} {
		list, err := s.rows(r, q.sql, period)
		if err != nil {
			return nil, err
		}
		out[q.key] = list
	}
	return out, nil
}
