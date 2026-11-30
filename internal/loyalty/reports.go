package loyalty

import (
	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/authz"
)

// Reports (specs-v2/50 §3, 26): members by tier, points over time, the
// points liability, member vs non-member sales, referrals.
func init() {
	col := func(key, typ string) analytics.Column { return analytics.Column{Key: key, Type: typ} }
	analytics.RegisterReport(analytics.ReportDef{Key: "loyalty_members", Category: "customers", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []analytics.Column{col("tier", "text"), col("members", "int"), col("points_available", "int"), col("points_pending", "int")}},
		func(p analytics.Params) (string, []any) {
			return `SELECT coalesce(nullif(tier, ''), '—'), count(*), sum(points_available), sum(points_pending) FROM loyalty_accounts
				GROUP BY 1 ORDER BY 2 DESC LIMIT $1`, []any{p.Limit}
		})
	analytics.RegisterReport(analytics.ReportDef{Key: "loyalty_points", Category: "customers", Chart: "line", GroupBy: analytics.Periods(),
		Permission: authz.AnalyticsView, Columns: []analytics.Column{col("period", "date"), col("points_earned", "int"), col("points_redeemed", "int"),
			col("redemptions", "int"), col("points_expired", "int"), col("points_reversed", "int")}},
		func(p analytics.Params) (string, []any) {
			b := analytics.Bucket(p.GroupBy, "g")
			return `SELECT ` + b + `,
				coalesce(sum(t.points) FILTER (WHERE t.bucket = 'available' AND t.points > 0 AND t.kind IN ('earn', 'release', 'adjust')), 0),
				coalesce(-sum(t.points) FILTER (WHERE t.kind = 'redeem'), 0), count(t.id) FILTER (WHERE t.kind = 'redeem'),
				coalesce(-sum(t.points) FILTER (WHERE t.kind = 'expire'), 0), coalesce(-sum(t.points) FILTER (WHERE t.kind = 'reverse'), 0)
				FROM generate_series($1::date, $2::date, interval '1 day') g
				LEFT JOIN loyalty_transactions t ON (t.created_at AT TIME ZONE $3)::date = g::date
				GROUP BY 1 ORDER BY 1`, []any{p.Range.From, p.Range.To, p.TZ}
		})
	// Outstanding points at what a point is worth (the best fixed-amount
	// reward): what the store owes its members.
	analytics.RegisterReport(analytics.ReportDef{Key: "loyalty_liability", Category: "finance", Chart: "none", Permission: authz.ReportsFinancial,
		Columns: []analytics.Column{col("points_available", "int"), col("points_pending", "int"), col("point_value", "money"), col("liability", "money")}},
		func(p analytics.Params) (string, []any) {
			return `WITH v AS (SELECT coalesce(max((r->>'value')::numeric * $1 / nullif((r->>'points')::numeric, 0)), 0) AS per_point
				FROM loyalty_programs, jsonb_array_elements(rewards) r WHERE r->>'kind' = 'fixed_amount' AND (r->>'value') ~ '^[0-9]+(\.[0-9]+)?$')
				SELECT coalesce(sum(a.points_available), 0), coalesce(sum(a.points_pending), 0), round(max(v.per_point))::bigint,
				round(coalesce(sum(greatest(a.points_available, 0)), 0) * max(v.per_point))::bigint
				FROM v LEFT JOIN loyalty_accounts a ON true`, []any{p.Div}
		})
	analytics.RegisterReport(analytics.ReportDef{Key: "loyalty_member_sales", Category: "sales", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []analytics.Column{col("customer_type", "text"), col("orders", "int"), col("net_sales", "money"), col("average_order_value", "money")}},
		func(p analytics.Params) (string, []any) {
			return `SELECT CASE WHEN a.customer_id IS NULL THEN 'non_members' ELSE 'members' END, count(*), coalesce(sum(o.total - o.total_refunded), 0),
				coalesce(round(avg(o.total - o.total_refunded)), 0)::bigint
				FROM orders o LEFT JOIN loyalty_accounts a ON a.store_id = o.store_id AND a.customer_id = o.customer_id
				WHERE o.cancelled_at IS NULL AND NOT o.is_sample AND (o.processed_at AT TIME ZONE $3)::date BETWEEN $1 AND $2
				GROUP BY 1 ORDER BY 1`, []any{p.Range.From, p.Range.To, p.TZ}
		})
	analytics.RegisterReport(analytics.ReportDef{Key: "referral_conversions", Category: "marketing", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []analytics.Column{col("status", "text"), col("referrals", "int"), col("points_rewarded", "int")}},
		func(p analytics.Params) (string, []any) {
			return `SELECT status, count(*), coalesce(sum(reward_points), 0) FROM referrals
				WHERE (created_at AT TIME ZONE $3)::date BETWEEN $1 AND $2 GROUP BY 1 ORDER BY 2 DESC`, []any{p.Range.From, p.Range.To, p.TZ}
		})
}
