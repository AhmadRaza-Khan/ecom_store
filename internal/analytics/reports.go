package analytics

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// The report library (spec 26 §3). Each report is a whitelisted query over
// facts, rollups and sessions (no raw SQL from users), with typed columns
// the admin formats and exports.

type Column struct {
	Key  string `json:"key"`
	Type string `json:"type"` // text | money | int | number | percent | date | hours | days
}

type ReportDef struct {
	Key        string           `json:"key"`
	Category   string           `json:"category"` // sales | finance | orders | customers | inventory | behavior | marketing
	Columns    []Column         `json:"columns"`
	GroupBy    []string         `json:"group_by,omitempty"` // first is the default
	Chart      string           `json:"chart"`              // line | bar | none
	Permission authz.Permission `json:"-"`
	query      func(p Params) (string, []any)
}

// Params narrow a report.
type Params struct {
	Range   Range
	GroupBy string
	TZ      string
	Div     float64
	Limit   int
}

type Result struct {
	Report   ReportDef `json:"report"`
	Range    Range     `json:"range"`
	GroupBy  string    `json:"group_by,omitempty"`
	Currency string    `json:"currency"`
	Rows     [][]any   `json:"rows"`
	Totals   []any     `json:"totals"`
}

func col(key, typ string) Column { return Column{Key: key, Type: typ} }

// bucket turns the group-by into a date expression over expr.
func bucket(group, expr string) string {
	switch group {
	case "week":
		return "date_trunc('week', " + expr + ")::date"
	case "month":
		return "date_trunc('month', " + expr + ")::date"
	case "quarter":
		return "date_trunc('quarter', " + expr + ")::date"
	case "year":
		return "date_trunc('year', " + expr + ")::date"
	}
	return expr + "::date"
}

var periods = []string{"day", "week", "month", "quarter", "year"}

// salesBy is a sales report grouped by one dimension of the order lines.
func salesBy(key, dim, label string) ReportDef {
	return ReportDef{Key: key, Category: "sales", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col(label, "text"), col("orders", "int"), col("units", "int"), col("gross_sales", "money"), col("discounts", "money"),
			col("returns", "money"), col("net_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT ` + dim + `, count(DISTINCT l.order_id), sum(l.quantity - l.refunded), sum(l.gross), sum(l.discount), sum(l.returns), sum(l.net)
				FROM fact_order_lines l WHERE l.day BETWEEN $1 AND $2 AND NOT l.cancelled GROUP BY 1 ORDER BY 7 DESC NULLS LAST LIMIT $3`,
				[]any{p.Range.From, p.Range.To, p.Limit}
		}}
}

func ordersBy(key, dim, label string) ReportDef {
	return ReportDef{Key: key, Category: "sales", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col(label, "text"), col("orders", "int"), col("gross_sales", "money"), col("discounts", "money"), col("returns", "money"),
			col("net_sales", "money"), col("total_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT ` + dim + `, count(*), sum(gross), sum(discounts), sum(returns), sum(net), sum(total)
				FROM fact_orders WHERE day BETWEEN $1 AND $2 AND NOT cancelled GROUP BY 1 ORDER BY 7 DESC NULLS LAST LIMIT $3`,
				[]any{p.Range.From, p.Range.To, p.Limit}
		}}
}

func sessionsBy(key, dim, label string) ReportDef {
	return ReportDef{Key: key, Category: "behavior", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col(label, "text"), col("sessions", "int"), col("visitors", "int"), col("added_to_cart", "int"), col("reached_checkout", "int"),
			col("converted", "int"), col("conversion_rate", "percent")},
		query: func(p Params) (string, []any) {
			return `SELECT ` + dim + `, count(*), count(DISTINCT coalesce(visitor_id, id)), count(*) FILTER (WHERE added_to_cart),
				count(*) FILTER (WHERE reached_checkout), count(*) FILTER (WHERE converted),
				round(100.0 * count(*) FILTER (WHERE converted) / greatest(count(*), 1), 2)
				FROM analytics_sessions WHERE day BETWEEN $1 AND $2 GROUP BY 1 ORDER BY 2 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}}
}

var reportDefs = []ReportDef{
	// ---- sales ----
	{Key: "sales_over_time", Category: "sales", Chart: "line", GroupBy: periods, Permission: authz.AnalyticsView,
		Columns: []Column{col("period", "date"), col("orders", "int"), col("gross_sales", "money"), col("discounts", "money"), col("returns", "money"),
			col("net_sales", "money"), col("shipping", "money"), col("taxes", "money"), col("total_sales", "money")},
		query: func(p Params) (string, []any) {
			b := bucket(p.GroupBy, "g")
			return `SELECT ` + b + `, sum(coalesce(s.orders, 0)), sum(coalesce(s.gross, 0)), sum(coalesce(s.discounts, 0)), sum(coalesce(s.returns, 0)),
				sum(coalesce(s.net, 0)), sum(coalesce(s.shipping, 0)), sum(coalesce(s.tax, 0)), sum(coalesce(s.total, 0))
				FROM generate_series($1::date, $2::date, interval '1 day') g LEFT JOIN rollup_daily_sales s ON s.day = g::date
				GROUP BY 1 ORDER BY 1`, []any{p.Range.From, p.Range.To}
		}},
	salesBy("sales_by_product", "coalesce(l.title, '')", "product"),
	salesBy("sales_by_variant", "l.title || CASE WHEN l.variant <> '' THEN ' · ' || l.variant ELSE '' END || CASE WHEN l.sku <> '' THEN ' (' || l.sku || ')' ELSE '' END", "variant"),
	salesBy("sales_by_vendor", "nullif(l.vendor, '')", "vendor"),
	salesBy("sales_by_type", "nullif(l.product_type, '')", "product_type"),
	{Key: "sales_by_collection", Category: "sales", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("collection", "text"), col("orders", "int"), col("units", "int"), col("net_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT c.title, count(DISTINCT l.order_id), sum(l.quantity - l.refunded), sum(l.net)
				FROM fact_order_lines l JOIN collection_products cp ON cp.store_id = l.store_id AND cp.product_id = l.product_id
				JOIN collections c ON c.store_id = cp.store_id AND c.id = cp.collection_id
				WHERE l.day BETWEEN $1 AND $2 AND NOT l.cancelled GROUP BY c.title ORDER BY 4 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	{Key: "sales_by_discount", Category: "sales", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("discount_code", "text"), col("orders", "int"), col("discounts", "money"), col("net_sales", "money"), col("total_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT upper(code), count(*), sum(discounts), sum(net), sum(total) FROM fact_orders, unnest(discount_codes) code
				WHERE day BETWEEN $1 AND $2 AND NOT cancelled GROUP BY 1 ORDER BY 2 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	ordersBy("sales_by_channel", "channel", "channel"),
	{Key: "sales_by_customer", Category: "sales", Chart: "none", Permission: authz.AnalyticsView,
		Columns: []Column{col("customer", "text"), col("email", "text"), col("orders", "int"), col("net_sales", "money"), col("total_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT coalesce(nullif(trim(c.first_name || ' ' || c.last_name), ''), c.email::text, '—'), coalesce(c.email::text, ''), count(*), sum(f.net), sum(f.total)
				FROM fact_orders f JOIN customers c ON c.store_id = f.store_id AND c.id = f.customer_id
				WHERE f.day BETWEEN $1 AND $2 AND NOT f.cancelled GROUP BY c.id, c.first_name, c.last_name, c.email ORDER BY 5 DESC LIMIT $3`,
				[]any{p.Range.From, p.Range.To, p.Limit}
		}},
	ordersBy("sales_by_location", "CASE WHEN city <> '' THEN country || ' · ' || city ELSE country END", "location"),
	ordersBy("sales_by_staff", "nullif(staff, '')", "staff"),
	ordersBy("sales_by_gateway", "nullif(payment_method, '')", "payment_method"),
	// ---- finance ----
	{Key: "finance_summary", Category: "finance", Chart: "none", GroupBy: periods, Permission: authz.ReportsFinancial,
		Columns: []Column{col("period", "date"), col("gross_sales", "money"), col("discounts", "money"), col("returns", "money"), col("net_sales", "money"),
			col("shipping", "money"), col("taxes", "money"), col("total_sales", "money"), col("cod_outstanding", "money"), col("gift_card_sales", "money")},
		query: func(p Params) (string, []any) {
			b := bucket(p.GroupBy, "g")
			return `SELECT ` + b + `, sum(coalesce(s.gross, 0)), sum(coalesce(s.discounts, 0)), sum(coalesce(s.returns, 0)), sum(coalesce(s.net, 0)),
				sum(coalesce(s.shipping, 0)), sum(coalesce(s.tax, 0)), sum(coalesce(s.total, 0)),
				sum((SELECT coalesce(sum(o.total - o.total_received), 0) FROM orders o JOIN fact_orders f ON f.store_id = o.store_id AND f.order_id = o.id
				     WHERE f.day = g::date AND o.payment_method = 'cod' AND o.cancelled_at IS NULL AND o.financial_status IN ('pending', 'partially_paid'))),
				sum((SELECT coalesce(sum(l.net), 0) FROM fact_order_lines l JOIN order_lines ol ON ol.store_id = l.store_id AND ol.id = l.line_id
				     WHERE l.day = g::date AND ol.gift_card AND NOT l.cancelled))
				FROM generate_series($1::date, $2::date, interval '1 day') g LEFT JOIN rollup_daily_sales s ON s.day = g::date GROUP BY 1 ORDER BY 1`,
				[]any{p.Range.From, p.Range.To}
		}},
	{Key: "payments_by_gateway", Category: "finance", Chart: "bar", Permission: authz.ReportsFinancial,
		Columns: []Column{col("payment_method", "text"), col("orders", "int"), col("received", "money"), col("refunded", "money"), col("outstanding", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT nullif(o.payment_method, ''), count(*), sum(o.total_received), sum(o.total_refunded), sum(greatest(o.total - o.total_received, 0))
				FROM orders o JOIN fact_orders f ON f.store_id = o.store_id AND f.order_id = o.id
				WHERE f.day BETWEEN $1 AND $2 AND o.cancelled_at IS NULL GROUP BY 1 ORDER BY 3 DESC`, []any{p.Range.From, p.Range.To}
		}},
	{Key: "taxes", Category: "finance", Chart: "none", Permission: authz.ReportsFinancial,
		Columns: []Column{col("tax", "text"), col("rate", "number"), col("orders", "int"), col("tax_collected", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT t->>'title', (t->>'rate_percent')::numeric, count(DISTINCT o.id), sum((t->>'amount')::bigint)
				FROM orders o JOIN fact_orders f ON f.store_id = o.store_id AND f.order_id = o.id, jsonb_array_elements(o.tax_lines) t
				WHERE f.day BETWEEN $1 AND $2 AND o.cancelled_at IS NULL GROUP BY 1, 2 ORDER BY 4 DESC`, []any{p.Range.From, p.Range.To}
		}},
	{Key: "cod_reconciliation", Category: "finance", Chart: "none", Permission: authz.ReportsFinancial,
		Columns: []Column{col("courier", "text"), col("cod_orders", "int"), col("delivered", "int"), col("cod_amount", "money"), col("collected", "money"),
			col("outstanding", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT coalesce(nullif(f.courier, ''), 'own'), count(*), count(*) FILTER (WHERE f.delivered_at IS NOT NULL), sum(o.total),
				sum(o.total_received), sum(greatest(o.total - o.total_received, 0))
				FROM fact_orders f JOIN orders o ON o.store_id = f.store_id AND o.id = f.order_id
				WHERE f.day BETWEEN $1 AND $2 AND f.payment_method = 'cod' AND NOT f.cancelled GROUP BY 1 ORDER BY 2 DESC`, []any{p.Range.From, p.Range.To}
		}},
	{Key: "gross_profit", Category: "finance", Chart: "bar", Permission: authz.ProductsCostView,
		Columns: []Column{col("product", "text"), col("units", "int"), col("net_sales", "money"), col("cost", "money"), col("gross_profit", "money"),
			col("margin", "percent")},
		query: func(p Params) (string, []any) {
			return `SELECT l.title, sum(l.quantity - l.refunded), sum(l.net), sum(l.cost), sum(l.net) - sum(l.cost),
				round(100.0 * (sum(l.net) - sum(l.cost)) / nullif(sum(l.net), 0), 2)
				FROM fact_order_lines l WHERE l.day BETWEEN $1 AND $2 AND NOT l.cancelled AND l.cost IS NOT NULL GROUP BY l.title ORDER BY 5 DESC LIMIT $3`,
				[]any{p.Range.From, p.Range.To, p.Limit}
		}},
	// ---- orders ----
	{Key: "orders_over_time", Category: "orders", Chart: "line", GroupBy: periods, Permission: authz.AnalyticsView,
		Columns: []Column{col("period", "date"), col("orders", "int"), col("units", "int"), col("average_order_value", "money"), col("units_per_order", "number")},
		query: func(p Params) (string, []any) {
			b := bucket(p.GroupBy, "g")
			return `SELECT ` + b + `, sum(coalesce(s.orders, 0)), sum(coalesce(s.units, 0)),
				coalesce(sum(s.total) / nullif(sum(s.orders), 0), 0), round(coalesce(sum(s.units)::numeric / nullif(sum(s.orders), 0), 0), 2)
				FROM generate_series($1::date, $2::date, interval '1 day') g LEFT JOIN rollup_daily_sales s ON s.day = g::date GROUP BY 1 ORDER BY 1`,
				[]any{p.Range.From, p.Range.To}
		}},
	{Key: "fulfillment_time", Category: "orders", Chart: "line", GroupBy: periods, Permission: authz.AnalyticsView,
		Columns: []Column{col("period", "date"), col("fulfilled_orders", "int"), col("avg_hours_to_fulfil", "hours"), col("avg_days_to_deliver", "days")},
		query: func(p Params) (string, []any) {
			b := bucket(p.GroupBy, "day")
			return `SELECT ` + b + `, count(*) FILTER (WHERE fulfilled_at IS NOT NULL),
				round(avg(extract(epoch FROM fulfilled_at - processed_at) / 3600)::numeric, 1),
				round(avg(extract(epoch FROM delivered_at - fulfilled_at) / 86400)::numeric, 1)
				FROM fact_orders WHERE day BETWEEN $1 AND $2 AND NOT cancelled GROUP BY 1 ORDER BY 1`, []any{p.Range.From, p.Range.To}
		}},
	{Key: "delivery_performance", Category: "orders", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("courier", "text"), col("shipments", "int"), col("delivered", "int"), col("failed", "int"), col("delivered_rate", "percent"),
			col("avg_days_to_deliver", "days")},
		query: func(p Params) (string, []any) {
			return `SELECT sh.carrier, count(*), count(*) FILTER (WHERE sh.status = 'delivered'), count(*) FILTER (WHERE sh.status IN ('failed', 'returned')),
				round(100.0 * count(*) FILTER (WHERE sh.status = 'delivered') / greatest(count(*), 1), 2),
				round(avg(extract(epoch FROM sh.finished_at - sh.created_at) / 86400) FILTER (WHERE sh.status = 'delivered')::numeric, 1)
				FROM shipments sh WHERE NOT sh.test AND (sh.created_at AT TIME ZONE $3)::date BETWEEN $1 AND $2 GROUP BY 1 ORDER BY 2 DESC`,
				[]any{p.Range.From, p.Range.To, p.TZ}
		}},
	{Key: "shipping_labels", Category: "orders", Chart: "none", Permission: authz.AnalyticsView,
		Columns: []Column{col("courier", "text"), col("service", "text"), col("labels", "int"), col("cod_amount", "money"), col("weight_kg", "number")},
		query: func(p Params) (string, []any) {
			return `SELECT carrier, nullif(service, ''), count(*), sum(cod_amount), round(sum(weight_grams) / 1000.0, 2) FROM shipments
				WHERE NOT test AND status <> 'cancelled' AND (created_at AT TIME ZONE $3)::date BETWEEN $1 AND $2 GROUP BY 1, 2 ORDER BY 3 DESC`,
				[]any{p.Range.From, p.Range.To, p.TZ}
		}},
	{Key: "returns_by_product", Category: "orders", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("product", "text"), col("units_sold", "int"), col("units_returned", "int"), col("return_rate", "percent"), col("returns", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT l.title, sum(l.quantity), sum(l.refunded), round(100.0 * sum(l.refunded) / greatest(sum(l.quantity), 1), 2), sum(l.returns)
				FROM fact_order_lines l WHERE l.day BETWEEN $1 AND $2 AND NOT l.cancelled GROUP BY l.title HAVING sum(l.refunded) > 0 ORDER BY 3 DESC LIMIT $3`,
				[]any{p.Range.From, p.Range.To, p.Limit}
		}},
	{Key: "returns_by_reason", Category: "orders", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("reason", "text"), col("requests", "int"), col("units", "int")},
		query: func(p Params) (string, []any) {
			return `SELECT l->>'reason', count(DISTINCT r.id), sum((l->>'quantity')::int) FROM return_requests r, jsonb_array_elements(r.lines) l
				WHERE (r.created_at AT TIME ZONE $3)::date BETWEEN $1 AND $2 AND r.status <> 'cancelled' GROUP BY 1 ORDER BY 3 DESC`,
				[]any{p.Range.From, p.Range.To, p.TZ}
		}},
	// Customers' own cancellations and changes (specs-v2/60), with their reasons.
	{Key: "customer_order_changes", Category: "orders", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("change", "text"), col("reason", "text"), col("requests", "int"), col("applied", "int"), col("refunded", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT kind, nullif(reason, ''), count(*), count(*) FILTER (WHERE status = 'applied'), sum(amount_refund) FROM order_customer_requests
				WHERE (created_at AT TIME ZONE $3)::date BETWEEN $1 AND $2 GROUP BY 1, 2 ORDER BY 3 DESC`, []any{p.Range.From, p.Range.To, p.TZ}
		}},
	{Key: "cod_refusals", Category: "orders", Chart: "line", GroupBy: periods, Permission: authz.AnalyticsView,
		Columns: []Column{col("period", "date"), col("cod_orders", "int"), col("declined", "int"), col("cancelled", "int"), col("refusal_rate", "percent")},
		query: func(p Params) (string, []any) {
			b := bucket(p.GroupBy, "f.day")
			return `SELECT ` + b + `, count(*), count(*) FILTER (WHERE o.cod_status = 'declined'), count(*) FILTER (WHERE f.cancelled),
				round(100.0 * count(*) FILTER (WHERE f.cancelled) / greatest(count(*), 1), 2)
				FROM fact_orders f JOIN orders o ON o.store_id = f.store_id AND o.id = f.order_id
				WHERE f.day BETWEEN $1 AND $2 AND f.payment_method = 'cod' GROUP BY 1 ORDER BY 1`, []any{p.Range.From, p.Range.To}
		}},
	// ---- customers ----
	{Key: "new_vs_returning", Category: "customers", Chart: "line", GroupBy: periods, Permission: authz.AnalyticsView,
		Columns: []Column{col("period", "date"), col("new_customers", "int"), col("returning_customers", "int"), col("new_customer_sales", "money"),
			col("returning_customer_sales", "money")},
		query: func(p Params) (string, []any) {
			b := bucket(p.GroupBy, "day")
			return `SELECT ` + b + `, count(DISTINCT customer_id) FILTER (WHERE first_order), count(DISTINCT customer_id) FILTER (WHERE NOT first_order),
				coalesce(sum(total) FILTER (WHERE first_order), 0), coalesce(sum(total) FILTER (WHERE NOT first_order), 0)
				FROM fact_orders WHERE day BETWEEN $1 AND $2 AND NOT cancelled AND customer_id IS NOT NULL GROUP BY 1 ORDER BY 1`, []any{p.Range.From, p.Range.To}
		}},
	{Key: "customer_cohorts", Category: "customers", Chart: "none", Permission: authz.AnalyticsView,
		Columns: []Column{col("cohort", "date"), col("customers", "int"), col("month_1", "percent"), col("month_2", "percent"), col("month_3", "percent"),
			col("month_6", "percent"), col("month_12", "percent")},
		query: func(p Params) (string, []any) {
			return `WITH firsts AS (SELECT customer_id, date_trunc('month', min(day))::date AS cohort FROM fact_orders
				  WHERE customer_id IS NOT NULL AND NOT cancelled GROUP BY customer_id),
				activity AS (SELECT DISTINCT f.customer_id, (extract(year FROM age(date_trunc('month', o.day), f.cohort)) * 12
				  + extract(month FROM age(date_trunc('month', o.day), f.cohort)))::int AS m
				  FROM firsts f JOIN fact_orders o ON o.customer_id = f.customer_id AND NOT o.cancelled)
				SELECT f.cohort, count(DISTINCT f.customer_id),
				  round(100.0 * count(DISTINCT a.customer_id) FILTER (WHERE a.m = 1) / count(DISTINCT f.customer_id), 1),
				  round(100.0 * count(DISTINCT a.customer_id) FILTER (WHERE a.m = 2) / count(DISTINCT f.customer_id), 1),
				  round(100.0 * count(DISTINCT a.customer_id) FILTER (WHERE a.m = 3) / count(DISTINCT f.customer_id), 1),
				  round(100.0 * count(DISTINCT a.customer_id) FILTER (WHERE a.m = 6) / count(DISTINCT f.customer_id), 1),
				  round(100.0 * count(DISTINCT a.customer_id) FILTER (WHERE a.m = 12) / count(DISTINCT f.customer_id), 1)
				FROM firsts f LEFT JOIN activity a ON a.customer_id = f.customer_id
				WHERE f.cohort BETWEEN date_trunc('month', $1::date) AND $2 GROUP BY f.cohort ORDER BY f.cohort`, []any{p.Range.From, p.Range.To}
		}},
	{Key: "customers_by_location", Category: "customers", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("location", "text"), col("customers", "int"), col("orders", "int"), col("total_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT CASE WHEN city <> '' THEN country || ' · ' || city ELSE country END, count(DISTINCT customer_id), count(*), sum(total)
				FROM fact_orders WHERE day BETWEEN $1 AND $2 AND NOT cancelled GROUP BY 1 ORDER BY 2 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	{Key: "customer_lifetime", Category: "customers", Chart: "none", Permission: authz.AnalyticsView,
		Columns: []Column{col("customer", "text"), col("email", "text"), col("orders", "int"), col("total_spent", "money"), col("average_order_value", "money"),
			col("first_order", "date"), col("last_order", "date")},
		query: func(p Params) (string, []any) {
			return `SELECT coalesce(nullif(trim(c.first_name || ' ' || c.last_name), ''), '—'), coalesce(c.email::text, ''), count(*), sum(f.total),
				sum(f.total) / count(*), min(f.day), max(f.day)
				FROM fact_orders f JOIN customers c ON c.store_id = f.store_id AND c.id = f.customer_id WHERE NOT f.cancelled
				GROUP BY c.id, c.first_name, c.last_name, c.email HAVING max(f.day) BETWEEN $1 AND $2 ORDER BY 4 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	{Key: "one_time_customers", Category: "customers", Chart: "none", Permission: authz.AnalyticsView,
		Columns: []Column{col("customer", "text"), col("email", "text"), col("order_date", "date"), col("total_spent", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT coalesce(nullif(trim(c.first_name || ' ' || c.last_name), ''), '—'), coalesce(c.email::text, ''), max(f.day), sum(f.total)
				FROM fact_orders f JOIN customers c ON c.store_id = f.store_id AND c.id = f.customer_id WHERE NOT f.cancelled
				GROUP BY c.id, c.first_name, c.last_name, c.email HAVING count(*) = 1 AND max(f.day) BETWEEN $1 AND $2 ORDER BY 3 DESC LIMIT $3`,
				[]any{p.Range.From, p.Range.To, p.Limit}
		}},
	{Key: "at_risk_customers", Category: "customers", Chart: "none", Permission: authz.AnalyticsView,
		Columns: []Column{col("customer", "text"), col("email", "text"), col("orders", "int"), col("total_spent", "money"), col("last_order", "date")},
		query: func(p Params) (string, []any) {
			return `SELECT coalesce(nullif(trim(c.first_name || ' ' || c.last_name), ''), '—'), coalesce(c.email::text, ''), count(*), sum(f.total), max(f.day)
				FROM fact_orders f JOIN customers c ON c.store_id = f.store_id AND c.id = f.customer_id WHERE NOT f.cancelled
				GROUP BY c.id, c.first_name, c.last_name, c.email HAVING count(*) >= 2 AND max(f.day) < $2::date - 90 AND max(f.day) >= $1::date - 365 ORDER BY 4 DESC LIMIT $3`,
				[]any{p.Range.From, p.Range.To, p.Limit}
		}},
	// ---- inventory ----
	{Key: "stock_on_hand", Category: "inventory", Chart: "none", Permission: authz.InventoryView,
		Columns: []Column{col("product", "text"), col("variant", "text"), col("sku", "text"), col("available", "int"), col("committed", "int"), col("incoming", "int")},
		query: func(p Params) (string, []any) {
			return `SELECT pr.title, nullif(v.title, 'Default Title'), coalesce(v.sku, ''), sum(l.available), sum(l.committed), sum(l.incoming)
				FROM variants v JOIN products pr ON pr.store_id = v.store_id AND pr.id = v.product_id
				JOIN inventory_levels l ON l.store_id = v.store_id AND l.inventory_item_id = v.inventory_item_id
				WHERE pr.deleted_at IS NULL GROUP BY pr.title, v.title, v.sku ORDER BY 1, 2 LIMIT $1`, []any{p.Limit}
		}},
	{Key: "sell_through", Category: "inventory", Chart: "bar", Permission: authz.InventoryView,
		Columns: []Column{col("product", "text"), col("units_sold", "int"), col("on_hand", "int"), col("sell_through", "percent"), col("days_of_inventory", "days")},
		query: func(p Params) (string, []any) {
			return `WITH sold AS (SELECT product_id, sum(quantity - refunded) AS units FROM fact_order_lines
				  WHERE day BETWEEN $1 AND $2 AND NOT cancelled AND product_id IS NOT NULL GROUP BY product_id),
				stock AS (SELECT v.product_id, sum(l.available) AS on_hand FROM variants v
				  JOIN inventory_levels l ON l.store_id = v.store_id AND l.inventory_item_id = v.inventory_item_id GROUP BY v.product_id)
				SELECT pr.title, coalesce(s.units, 0), coalesce(k.on_hand, 0),
				  round(100.0 * coalesce(s.units, 0) / greatest(coalesce(s.units, 0) + greatest(coalesce(k.on_hand, 0), 0), 1), 2),
				  round(coalesce(k.on_hand, 0) / nullif(coalesce(s.units, 0)::numeric / ($2::date - $1::date + 1), 0), 1)
				FROM products pr LEFT JOIN sold s ON s.product_id = pr.id LEFT JOIN stock k ON k.product_id = pr.id
				WHERE pr.deleted_at IS NULL AND pr.status = 'active' ORDER BY 2 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	{Key: "abc_analysis", Category: "inventory", Chart: "none", Permission: authz.InventoryView,
		Columns: []Column{col("product", "text"), col("net_sales", "money"), col("share", "percent"), col("cumulative_share", "percent"), col("grade", "text")},
		query: func(p Params) (string, []any) {
			return `WITH s AS (SELECT l.title, sum(l.net) AS net FROM fact_order_lines l WHERE l.day BETWEEN $1 AND $2 AND NOT l.cancelled GROUP BY l.title),
				r AS (SELECT title, net, 100.0 * net / nullif(sum(net) OVER (), 0) AS share,
				  100.0 * sum(net) OVER (ORDER BY net DESC ROWS UNBOUNDED PRECEDING) / nullif(sum(net) OVER (), 0) AS cum FROM s)
				SELECT title, net, round(share, 2), round(cum, 2), CASE WHEN cum - share < 80 THEN 'A' WHEN cum - share < 95 THEN 'B' ELSE 'C' END
				FROM r ORDER BY net DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	{Key: "inventory_valuation", Category: "inventory", Chart: "none", Permission: authz.ProductsCostView,
		Columns: []Column{col("product", "text"), col("variant", "text"), col("on_hand", "int"), col("unit_cost", "money"), col("value", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT pr.title, nullif(v.title, 'Default Title'), sum(l.available), max(v.cost), sum(greatest(l.available, 0)) * max(v.cost)
				FROM variants v JOIN products pr ON pr.store_id = v.store_id AND pr.id = v.product_id
				JOIN inventory_levels l ON l.store_id = v.store_id AND l.inventory_item_id = v.inventory_item_id
				WHERE pr.deleted_at IS NULL AND v.cost IS NOT NULL GROUP BY pr.title, v.title ORDER BY 5 DESC NULLS LAST LIMIT $1`, []any{p.Limit}
		}},
	{Key: "low_stock", Category: "inventory", Chart: "none", Permission: authz.InventoryView,
		Columns: []Column{col("product", "text"), col("variant", "text"), col("sku", "text"), col("available", "int"), col("threshold", "int")},
		query: func(p Params) (string, []any) {
			return `SELECT pr.title, nullif(v.title, 'Default Title'), coalesce(v.sku, ''), sum(l.available),
				coalesce(max(i.low_stock_threshold), (SELECT coalesce(max(low_stock_threshold), 5) FROM inventory_settings))
				FROM variants v JOIN products pr ON pr.store_id = v.store_id AND pr.id = v.product_id
				JOIN inventory_items i ON i.store_id = v.store_id AND i.id = v.inventory_item_id AND i.tracked
				JOIN inventory_levels l ON l.store_id = v.store_id AND l.inventory_item_id = v.inventory_item_id
				WHERE pr.deleted_at IS NULL AND pr.status = 'active' GROUP BY pr.title, v.title, v.sku
				HAVING sum(l.available) <= coalesce(max(i.low_stock_threshold), (SELECT coalesce(max(low_stock_threshold), 5) FROM inventory_settings))
				ORDER BY 4 LIMIT $1`, []any{p.Limit}
		}},
	// ---- behaviour ----
	{Key: "conversion_over_time", Category: "behavior", Chart: "line", GroupBy: periods, Permission: authz.AnalyticsView,
		Columns: []Column{col("period", "date"), col("sessions", "int"), col("added_to_cart", "int"), col("reached_checkout", "int"), col("converted", "int"),
			col("conversion_rate", "percent")},
		query: func(p Params) (string, []any) {
			b := bucket(p.GroupBy, "g")
			return `SELECT ` + b + `, sum(coalesce(t.sessions, 0)), sum(coalesce(t.added_to_cart, 0)), sum(coalesce(t.reached_checkout, 0)),
				sum(coalesce(t.converted, 0)), round(100.0 * sum(coalesce(t.converted, 0)) / greatest(sum(coalesce(t.sessions, 0)), 1), 2)
				FROM generate_series($1::date, $2::date, interval '1 day') g LEFT JOIN rollup_daily_traffic t ON t.day = g::date GROUP BY 1 ORDER BY 1`,
				[]any{p.Range.From, p.Range.To}
		}},
	sessionsBy("sessions_by_channel", "channel", "channel"),
	sessionsBy("sessions_by_referrer", "coalesce(nullif(referrer_host, ''), '(direct)')", "referrer"),
	sessionsBy("sessions_by_utm", "coalesce(nullif(utm_source, ''), '(none)') || ' / ' || coalesce(nullif(utm_medium, ''), '(none)') || ' / ' || coalesce(nullif(utm_campaign, ''), '(none)')", "utm"),
	sessionsBy("sessions_by_device", "device || ' · ' || browser || ' · ' || os", "device"),
	sessionsBy("sessions_by_location", "CASE WHEN city <> '' THEN country || ' · ' || city ELSE coalesce(nullif(country, ''), '(unknown)') END", "location"),
	sessionsBy("landing_pages", "landing_path", "landing_page"),
	{Key: "top_searches", Category: "behavior", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("search", "text"), col("searches", "int"), col("results", "int"), col("clicks", "int")},
		query: func(p Params) (string, []any) {
			return `SELECT term, sum(searches), max(results), sum(clicks) FROM search_terms WHERE day BETWEEN $1 AND $2 GROUP BY term ORDER BY 2 DESC LIMIT $3`,
				[]any{p.Range.From, p.Range.To, p.Limit}
		}},
	{Key: "zero_result_searches", Category: "behavior", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("search", "text"), col("searches", "int")},
		query: func(p Params) (string, []any) {
			return `SELECT term, sum(searches) FROM search_terms WHERE day BETWEEN $1 AND $2 GROUP BY term HAVING max(results) = 0 ORDER BY 2 DESC LIMIT $3`,
				[]any{p.Range.From, p.Range.To, p.Limit}
		}},
	{Key: "product_views", Category: "behavior", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("product", "text"), col("views", "int"), col("added_to_cart", "int"), col("orders", "int"), col("units", "int"),
			col("view_to_order", "percent"), col("net_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT pr.title, sum(r.views), sum(r.added), sum(r.orders), sum(r.units), round(100.0 * sum(r.orders) / greatest(sum(r.views), 1), 2), sum(r.sales)
				FROM rollup_product_daily r JOIN products pr ON pr.store_id = r.store_id AND pr.id = r.product_id
				WHERE r.day BETWEEN $1 AND $2 GROUP BY pr.title ORDER BY 2 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	{Key: "cart_abandonment", Category: "behavior", Chart: "line", GroupBy: periods, Permission: authz.AnalyticsView,
		Columns: []Column{col("period", "date"), col("checkouts", "int"), col("completed", "int"), col("abandoned", "int"), col("recovered", "int"),
			col("abandonment_rate", "percent")},
		query: func(p Params) (string, []any) {
			b := bucket(p.GroupBy, "(c.created_at AT TIME ZONE $3)::date")
			return `SELECT ` + b + `, count(*), count(*) FILTER (WHERE c.status = 'completed'), count(*) FILTER (WHERE c.abandoned_at IS NOT NULL),
				count(*) FILTER (WHERE c.recovered_at IS NOT NULL),
				round(100.0 * count(*) FILTER (WHERE c.status <> 'completed') / greatest(count(*), 1), 2)
				FROM checkouts c WHERE (c.created_at AT TIME ZONE $3)::date BETWEEN $1 AND $2 AND (c.email IS NOT NULL OR c.phone IS NOT NULL)
				GROUP BY 1 ORDER BY 1`, []any{p.Range.From, p.Range.To, p.TZ}
		}},
	{Key: "web_vitals", Category: "behavior", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("page_type", "text"), col("samples", "int"), col("lcp_ms", "number"), col("inp_ms", "number"), col("cls", "number"), col("ttfb_ms", "number")},
		query: func(p Params) (string, []any) {
			return `SELECT coalesce(nullif(page_type, ''), 'other'), count(*),
				round(percentile_cont(0.75) WITHIN GROUP (ORDER BY (data->>'lcp')::float8)::numeric),
				round(percentile_cont(0.75) WITHIN GROUP (ORDER BY (data->>'inp')::float8)::numeric),
				round((percentile_cont(0.75) WITHIN GROUP (ORDER BY (data->>'cls')::float8) / 1000)::numeric, 3),
				round(percentile_cont(0.75) WITHIN GROUP (ORDER BY (data->>'ttfb')::float8)::numeric)
				FROM analytics_events WHERE type = 'web_vitals' AND ts >= $1::date::timestamp AT TIME ZONE $3 AND ts < ($2::date + 1)::timestamp AT TIME ZONE $3
				GROUP BY 1 ORDER BY 2 DESC`, []any{p.Range.From, p.Range.To, p.TZ}
		}},
	// ---- marketing ----
	{Key: "discount_performance", Category: "marketing", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("discount", "text"), col("uses", "int"), col("discount_amount", "money"), col("total_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT d.title, count(r.*), sum(r.amount), sum(f.total)
				FROM discount_redemptions r JOIN discounts d ON d.store_id = r.store_id AND d.id = r.discount_id
				JOIN fact_orders f ON f.store_id = r.store_id AND f.order_id = r.order_id
				WHERE f.day BETWEEN $1 AND $2 AND NOT f.cancelled GROUP BY d.title ORDER BY 2 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	{Key: "marketing_attribution", Category: "marketing", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("source_medium_campaign", "text"), col("sessions", "int"), col("orders", "int"), col("conversion_rate", "percent"), col("total_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT coalesce(nullif(s.utm_source, ''), s.channel) || ' / ' || coalesce(nullif(s.utm_medium, ''), '—') || ' / ' || coalesce(nullif(s.utm_campaign, ''), '—'),
				count(*), count(f.order_id), round(100.0 * count(f.order_id) / greatest(count(*), 1), 2), coalesce(sum(f.total), 0)
				FROM analytics_sessions s LEFT JOIN fact_orders f ON f.store_id = s.store_id AND f.order_id = s.order_id AND NOT f.cancelled
				WHERE s.day BETWEEN $1 AND $2 GROUP BY 1 ORDER BY 5 DESC, 2 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	// Pre-orders (specs-v2/52): units pre-ordered and still waiting,
	// deposits collected, balances still to come.
	{Key: "preorders", Category: "orders", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("product", "text"), col("units", "int"), col("waiting", "int"), col("deposits", "money"), col("balance_outstanding", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT l.title || CASE WHEN l.variant_title IN ('', 'Default Title') THEN '' ELSE ' (' || l.variant_title || ')' END,
				sum(l.quantity), sum(l.quantity) FILTER (WHERE l.selling_plan ->> 'released_at' IS NULL),
				coalesce(sum((l.selling_plan ->> 'deposit')::bigint), 0),
				coalesce(sum((l.selling_plan ->> 'balance')::bigint) FILTER (WHERE NOT EXISTS (SELECT 1 FROM order_balance_requests b
				  WHERE b.store_id = o.store_id AND b.order_id = o.id AND b.status IN ('paid', 'cancelled'))), 0)
				FROM order_lines l JOIN orders o ON o.store_id = l.store_id AND o.id = l.order_id
				WHERE l.selling_plan ->> 'category' = 'pre_order' AND o.cancelled_at IS NULL
				  AND (o.processed_at AT TIME ZONE $3)::date BETWEEN $1 AND $2
				GROUP BY 1 ORDER BY 2 DESC LIMIT $4`, []any{p.Range.From, p.Range.To, p.TZ, p.Limit}
		}},
	// Social networks (specs-v2/63): orders whose visit came from a social
	// network or a catalog channel (UTM source, else the referring site):
	// Instagram, Facebook, TikTok, Snapchat, Google Shopping, WhatsApp.
	{Key: "sales_by_social_network", Category: "marketing", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("network", "text"), col("orders", "int"), col("net_sales", "money"), col("total_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT network, count(*), sum(net), sum(total) FROM (
				SELECT f.net, f.total, CASE
				  WHEN src ~ 'instagram|^ig$' THEN 'Instagram'
				  WHEN src ~ 'facebook|^fb$|^meta$' THEN 'Facebook'
				  WHEN src ~ 'tiktok' THEN 'TikTok'
				  WHEN src ~ 'snapchat|^snap$' THEN 'Snapchat'
				  WHEN src ~ 'whatsapp|^wa$' THEN 'WhatsApp'
				  WHEN src ~ '^google$' AND lower(f.utm_campaign) = 'sooquna_catalog' THEN 'Google Shopping'
				  WHEN src ~ 'x\.com|twitter|t\.co' THEN 'X'
				  WHEN src ~ 'youtube' THEN 'YouTube'
				  WHEN src ~ 'pinterest' THEN 'Pinterest'
				END AS network
				FROM (SELECT f.*, lower(coalesce(nullif(f.utm_source, ''), s.referrer_host, '')) AS src FROM fact_orders f
				  LEFT JOIN analytics_sessions s ON s.store_id = f.store_id AND s.id = f.session_id
				  WHERE f.day BETWEEN $1 AND $2 AND NOT f.cancelled) f) x
				WHERE network IS NOT NULL GROUP BY network ORDER BY 4 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	// Marketplaces (specs-v2/62): orders from each marketplace, what they
	// came to here, and the marketplace's own totals and fees (in its
	// currency) once settled.
	{Key: "marketplace_sales", Category: "sales", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("marketplace", "text"), col("orders", "int"), col("total_sales", "money"), col("marketplace_sales", "text"),
			col("marketplace_fees", "text"), col("net", "text")},
		query: func(p Params) (string, []any) {
			return `SELECT c.name || ' (' || co.marketplace_id || ')', count(*), coalesce(sum(o.total), 0),
				co.currency || ' ' || to_char(sum(co.gross) / 100.0, 'FM999999990.00'),
				co.currency || ' ' || to_char(coalesce(sum(co.fees), 0) / 100.0, 'FM999999990.00') ||
				  CASE WHEN bool_or(co.fees IS NULL) THEN ' (some not settled yet)' ELSE '' END,
				co.currency || ' ' || to_char((sum(co.gross) - coalesce(sum(co.fees), 0)) / 100.0, 'FM999999990.00')
				FROM channel_orders co JOIN channel_connections c ON c.store_id = co.store_id AND c.id = co.connection_id
				JOIN orders o ON o.store_id = co.store_id AND o.id = co.order_id
				WHERE o.cancelled_at IS NULL AND (o.processed_at AT TIME ZONE $3)::date BETWEEN $1 AND $2
				GROUP BY c.name, co.marketplace_id, co.currency ORDER BY 3 DESC LIMIT $4`, []any{p.Range.From, p.Range.To, p.TZ, p.Limit}
		}},
	// Bundles (specs-v2/51): bundles sold, what they brought in (their
	// items' allocated prices) and the items they took.
	{Key: "bundle_sales", Category: "sales", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("product", "text"), col("units", "int"), col("total_sales", "money"), col("components", "text")},
		query: func(p Params) (string, []any) {
			return `SELECT b.title, sum(b.quantity),
				coalesce(sum((SELECT sum(c.price * c.quantity - c.total_discount) FROM order_lines c WHERE c.store_id = b.store_id AND c.parent_line_id = b.id)), 0),
				(SELECT string_agg(x.q || ' × ' || x.t, ', ' ORDER BY x.q DESC) FROM (
				   SELECT sum(c.quantity) AS q, c.title AS t FROM order_lines c JOIN order_lines pb ON pb.store_id = c.store_id AND pb.id = c.parent_line_id
				   JOIN fact_orders f2 ON f2.store_id = pb.store_id AND f2.order_id = pb.order_id
				   WHERE pb.title = b.title AND f2.day BETWEEN $1 AND $2 AND NOT f2.cancelled GROUP BY c.title) x)
				FROM order_lines b JOIN fact_orders f ON f.store_id = b.store_id AND f.order_id = b.order_id
				WHERE EXISTS (SELECT 1 FROM order_lines c WHERE c.store_id = b.store_id AND c.parent_line_id = b.id)
				  AND f.day BETWEEN $1 AND $2 AND NOT f.cancelled
				GROUP BY b.title ORDER BY 3 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	// Reviews (specs-v2/48): how many came in, the average rating, how many
	// the store answered; and what reviewed products sell.
	{Key: "review_volume", Category: "marketing", Chart: "line", GroupBy: periods, Permission: authz.AnalyticsView,
		Columns: []Column{col("period", "date"), col("reviews", "int"), col("published", "int"), col("average_rating", "number"),
			col("response_rate", "percent")},
		query: func(p Params) (string, []any) {
			b := bucket(p.GroupBy, "(created_at AT TIME ZONE $3)::date")
			return `SELECT ` + b + `, count(*) FILTER (WHERE status <> 'spam'), count(*) FILTER (WHERE status = 'published'),
				round(coalesce(avg(rating) FILTER (WHERE status = 'published'), 0), 2),
				round(100.0 * count(*) FILTER (WHERE status = 'published' AND reply <> '') / greatest(count(*) FILTER (WHERE status = 'published'), 1), 2)
				FROM product_reviews WHERE (created_at AT TIME ZONE $3)::date BETWEEN $1 AND $2 GROUP BY 1 ORDER BY 1`, []any{p.Range.From, p.Range.To, p.TZ}
		}},
	{Key: "reviewed_products", Category: "marketing", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("product", "text"), col("reviews", "int"), col("average_rating", "number"), col("units", "int"), col("total_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT pr.title, pr.rating_count, round(coalesce(pr.rating, 0), 2),
				coalesce((SELECT sum(l.quantity) FROM order_lines l JOIN fact_orders f ON f.store_id = l.store_id AND f.order_id = l.order_id
				  WHERE l.product_id = pr.id AND f.day BETWEEN $1 AND $2 AND NOT f.cancelled), 0),
				coalesce((SELECT sum(l.price * l.quantity - l.total_discount) FROM order_lines l JOIN fact_orders f ON f.store_id = l.store_id AND f.order_id = l.order_id
				  WHERE l.product_id = pr.id AND f.day BETWEEN $1 AND $2 AND NOT f.cancelled), 0)
				FROM products pr WHERE pr.rating_count > 0 AND pr.deleted_at IS NULL ORDER BY 5 DESC, 2 DESC LIMIT $3`, []any{p.Range.From, p.Range.To, p.Limit}
		}},
	// Back-in-stock alerts (specs-v2/49): requests, alerts sent, clicks, and
	// orders within 7 days of an alert (the order's total, once per order).
	{Key: "back_in_stock_alerts", Category: "marketing", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("product", "text"), col("requests", "int"), col("notified", "int"), col("clicked", "int"), col("converted", "int"),
			col("conversion_rate", "percent"), col("total_sales", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT p.title, count(*), count(*) FILTER (WHERE n.notified_at IS NOT NULL), count(*) FILTER (WHERE n.clicked_at IS NOT NULL),
				count(*) FILTER (WHERE n.status = 'converted'),
				round(100.0 * count(*) FILTER (WHERE n.status = 'converted') / greatest(count(*) FILTER (WHERE n.notified_at IS NOT NULL), 1), 2),
				coalesce((SELECT sum(o.total) FROM orders o WHERE o.id IN (SELECT DISTINCT m.converted_order_id FROM stock_notifications m
				  WHERE m.product_id = n.product_id AND m.converted_order_id IS NOT NULL
				  AND (m.created_at AT TIME ZONE $3)::date BETWEEN $1 AND $2) AND o.cancelled_at IS NULL), 0)
				FROM stock_notifications n JOIN products p ON p.store_id = n.store_id AND p.id = n.product_id
				WHERE (n.created_at AT TIME ZONE $3)::date BETWEEN $1 AND $2 GROUP BY n.product_id, p.title ORDER BY 2 DESC LIMIT $4`,
				[]any{p.Range.From, p.Range.To, p.TZ, p.Limit}
		}},
	// Post-purchase offers (specs-v2/61): how often each was taken and what
	// it added; added_per_order is the lift on the average order it showed to.
	{Key: "post_purchase_offers", Category: "marketing", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []Column{col("offer", "text"), col("views", "int"), col("accepted", "int"), col("acceptance_rate", "percent"),
			col("added_revenue", "money"), col("added_per_order", "money")},
		query: func(p Params) (string, []any) {
			return `SELECT coalesce(o.name, '—'), count(*), count(*) FILTER (WHERE v.result = 'accepted'),
				round(100.0 * count(*) FILTER (WHERE v.result = 'accepted') / greatest(count(*), 1), 2),
				coalesce(sum(v.amount_added) FILTER (WHERE v.result = 'accepted'), 0),
				round(coalesce(sum(v.amount_added) FILTER (WHERE v.result = 'accepted'), 0)::numeric / greatest(count(DISTINCT v.order_id), 1))::bigint
				FROM post_purchase_offer_views v LEFT JOIN post_purchase_offers o ON o.store_id = v.store_id AND o.id = v.offer_id
				WHERE (v.shown_at AT TIME ZONE $3)::date BETWEEN $1 AND $2 GROUP BY 1 ORDER BY 5 DESC, 2 DESC LIMIT $4`,
				[]any{p.Range.From, p.Range.To, p.TZ, p.Limit}
		}},
}

// Reports lists what the caller may run.
func Reports(ctx context.Context) []ReportDef {
	out := make([]ReportDef, 0, len(reportDefs)+len(extraReports))
	for _, d := range append(append([]ReportDef{}, reportDefs...), extraReports...) {
		if authz.Require(ctx, d.Permission) == nil {
			out = append(out, d)
		}
	}
	return out
}

// extraReports are added by other modules (marketing: campaigns, recovery).
var extraReports []ReportDef

// RegisterReport adds a report (another module's data, same runner).
func RegisterReport(d ReportDef, query func(p Params) (string, []any)) {
	d.query = query
	extraReports = append(extraReports, d)
}

func findReport(key string) (ReportDef, bool) {
	for _, d := range append(append([]ReportDef{}, reportDefs...), extraReports...) {
		if d.Key == key {
			return d, true
		}
	}
	return ReportDef{}, false
}

// RunReport runs one report for a range.
func (s *Service) RunReport(ctx context.Context, key string, r Range, groupBy string, limit int) (Result, error) {
	d, ok := findReport(key)
	if !ok {
		return Result{}, ErrNotFound
	}
	if err := authz.Require(ctx, authz.AnalyticsView); err != nil {
		return Result{}, err
	}
	if err := authz.Require(ctx, d.Permission); err != nil {
		return Result{}, err
	}
	if len(d.GroupBy) > 0 {
		valid := false
		for _, g := range d.GroupBy {
			valid = valid || g == groupBy
		}
		if !valid {
			groupBy = d.GroupBy[0]
		}
	} else {
		groupBy = ""
	}
	if limit <= 0 || limit > 5000 {
		limit = 500
	}
	sc := current(ctx)
	p := Params{Range: r, GroupBy: groupBy, TZ: tzOf(ctx), Div: math.Pow10(decimalsOf(sc.Currency)), Limit: limit}
	out := Result{Report: d, Range: r, GroupBy: groupBy, Currency: sc.Currency, Rows: [][]any{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		q, args := d.query(p)
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("report %s: %w", key, err)
		}
		defer rows.Close()
		for rows.Next() {
			vals, err := rows.Values()
			if err != nil {
				return err
			}
			out.Rows = append(out.Rows, normalizeRow(d.Columns, vals, p.Div))
		}
		return rows.Err()
	})
	out.Totals = totalsOf(d.Columns, out.Rows)
	return out, err
}

// normalizeRow turns database values into JSON-friendly ones: money in
// major units, dates as YYYY-MM-DD, numerics as numbers.
func normalizeRow(cols []Column, vals []any, div float64) []any {
	out := make([]any, len(cols))
	for i, c := range cols {
		if i >= len(vals) {
			break
		}
		v := vals[i]
		switch c.Type {
		case "money":
			out[i] = math.Round(toFloat(v)/div*100) / 100
			if div == 1000 {
				out[i] = math.Round(toFloat(v)/div*1000) / 1000
			}
		case "int":
			out[i] = int64(toFloat(v))
		case "number", "percent", "hours", "days":
			if v == nil {
				out[i] = nil
			} else {
				out[i] = toFloat(v)
			}
		case "date":
			if t, ok := v.(time.Time); ok {
				out[i] = t.Format("2006-01-02")
			} else {
				out[i] = v
			}
		default:
			if v == nil {
				out[i] = ""
			} else {
				out[i] = fmt.Sprint(v)
			}
		}
	}
	return out
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case int64:
		return float64(x)
	case int32:
		return float64(x)
	case int:
		return float64(x)
	case float64:
		return x
	case float32:
		return float64(x)
	case pgtype.Numeric:
		f, _ := x.Float64Value()
		return f.Float64
	default:
		var f float64
		_, _ = fmt.Sscan(strings.TrimSpace(fmt.Sprint(v)), &f)
		return f
	}
}

// totalsOf sums money and counts (not rates or averages).
func totalsOf(cols []Column, rows [][]any) []any {
	out := make([]any, len(cols))
	for i, c := range cols {
		switch c.Type {
		case "money", "int":
			var sum float64
			for _, r := range rows {
				sum += toFloat(r[i])
			}
			if c.Type == "int" {
				out[i] = int64(sum)
			} else {
				out[i] = math.Round(sum*1000) / 1000
			}
		default:
			out[i] = nil
		}
	}
	return out
}

// Bucket and Periods let other modules' reports group by period like these.
func Bucket(group, expr string) string { return bucket(group, expr) }

func Periods() []string { return periods }
