package combined

import (
	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/authz"
)

// Sales by family (specs-v2/64 §3, 26): a combined listing's children add
// up under their family; other products stand alone.
func init() {
	col := func(key, typ string) analytics.Column { return analytics.Column{Key: key, Type: typ} }
	analytics.RegisterReport(analytics.ReportDef{Key: "sales_by_family", Category: "sales", Chart: "bar", Permission: authz.AnalyticsView,
		Columns: []analytics.Column{col("product_family", "text"), col("orders", "int"), col("units", "int"), col("gross_sales", "money"),
			col("discounts", "money"), col("returns", "money"), col("net_sales", "money")}},
		func(p analytics.Params) (string, []any) {
			return `SELECT coalesce(fp.title, l.title, ''), count(DISTINCT l.order_id), sum(l.quantity - l.refunded), sum(l.gross), sum(l.discount),
				sum(l.returns), sum(l.net)
				FROM fact_order_lines l
				LEFT JOIN combined_listing_children c ON c.store_id = l.store_id AND c.child_product_id = l.product_id
				LEFT JOIN products fp ON fp.store_id = c.store_id AND fp.id = c.parent_product_id
				WHERE l.day BETWEEN $1 AND $2 AND NOT l.cancelled GROUP BY 1 ORDER BY 7 DESC NULLS LAST LIMIT $3`,
				[]any{p.Range.From, p.Range.To, p.Limit}
		})
}
