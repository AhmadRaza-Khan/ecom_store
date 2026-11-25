package wacommerce

// The WhatsApp report (specs-v2/58, 26): what chats bring in, how many
// cash on delivery orders customers confirm, and whether confirmed orders
// are refused at the door less often than orders nobody asked about.

import (
	"context"
	"fmt"
	"time"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

type Report struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Chats: conversations customers started, orders credited to a chat
	// (7-day last touch) and their sales.
	Conversations int    `json:"conversations"`
	ChatOrders    int    `json:"chat_orders"`
	ChatSales     string `json:"chat_sales"`
	// Cash on delivery: orders asked to confirm, and the answers.
	CODOrders int `json:"cod_orders"`
	CODAsked  int `json:"cod_asked"`
	Confirmed int `json:"cod_confirmed"`
	Declined  int `json:"cod_declined"`
	NoAnswer  int `json:"cod_no_answer"`
	// Refused at the door (a shipped COD order whose delivery failed):
	// orders customers confirmed vs orders nobody asked about.
	ShippedConfirmed  int `json:"shipped_confirmed"`
	RefusedConfirmed  int `json:"refused_confirmed"`
	ShippedNotAsked   int `json:"shipped_not_asked"`
	RefusedNotAsked   int `json:"refused_not_asked"`
	BroadcastsSent    int `json:"broadcasts_sent"`
	BroadcastMessages int `json:"broadcast_messages"`
}

// Report covers [from, to] (days in the store's time zone).
func (s *Service) Report(ctx context.Context, from, to time.Time) (Report, error) {
	if err := authz.Require(ctx, authz.AnalyticsView); err != nil {
		return Report{}, err
	}
	if to.Before(from) || to.Sub(from) > 366*24*time.Hour {
		return Report{}, errs.Invalid("invalid_range", "Choose up to a year.")
	}
	sc := current(ctx)
	out := Report{From: from.Format(time.DateOnly), To: to.Format(time.DateOnly), ChatSales: decimal(0, sc.Currency)}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		// In the store's time zone: [from 00:00, to+1 00:00).
		const span = `>= ($1::date::timestamp AT TIME ZONE $3) AND %s < (($2::date + 1)::timestamp AT TIME ZONE $3)`
		r := func(col string) string { return col + " " + fmt.Sprintf(span, col) }
		args := []any{out.From, out.To, sc.Timezone}
		var sales int64
		// nosemgrep: sql-string-concat -- r(): fixed column names and $1-$3 dates
		if err := tx.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM conversations WHERE `+r("created_at")+`),
			(SELECT count(*) FROM orders WHERE conversation_id IS NOT NULL AND cancelled_at IS NULL AND NOT is_sample AND `+r("created_at")+`),
			(SELECT coalesce(sum(total), 0) FROM orders WHERE conversation_id IS NOT NULL AND cancelled_at IS NULL AND NOT is_sample AND `+r("created_at")+`)`,
			args...).Scan(&out.Conversations, &out.ChatOrders, &sales); err != nil {
			return err
		}
		out.ChatSales = decimal(sales, sc.Currency)
		// nosemgrep: sql-string-concat -- r(): fixed column names and $1-$3 dates
		if err := tx.QueryRow(ctx, `SELECT count(*), count(cod_status), count(*) FILTER (WHERE cod_status = 'confirmed'),
			count(*) FILTER (WHERE cod_status = 'declined'), count(*) FILTER (WHERE cod_status = 'pending')
			FROM orders WHERE payment_method = 'cod' AND NOT is_sample AND `+r("created_at"), args...).
			Scan(&out.CODOrders, &out.CODAsked, &out.Confirmed, &out.Declined, &out.NoAnswer); err != nil {
			return err
		}
		// nosemgrep: sql-string-concat -- r(): fixed column names and $1-$3 dates
		if err := tx.QueryRow(ctx, `WITH shipped AS (
			SELECT o.cod_status, bool_or(f.shipment_status = 'failure') AS refused FROM orders o
			JOIN fulfillments f ON f.store_id = o.store_id AND f.order_id = o.id AND f.status = 'success'
			WHERE o.payment_method = 'cod' AND NOT o.is_sample AND `+r("o.created_at")+` GROUP BY o.id, o.cod_status)
			SELECT count(*) FILTER (WHERE cod_status = 'confirmed'), count(*) FILTER (WHERE cod_status = 'confirmed' AND refused),
			  count(*) FILTER (WHERE cod_status IS NULL), count(*) FILTER (WHERE cod_status IS NULL AND refused) FROM shipped`, args...).
			Scan(&out.ShippedConfirmed, &out.RefusedConfirmed, &out.ShippedNotAsked, &out.RefusedNotAsked); err != nil {
			return err
		}
		// nosemgrep: sql-string-concat -- r(): fixed column names and $1-$3 dates
		return tx.QueryRow(ctx, `SELECT count(DISTINCT b.id), count(m.id) FROM whatsapp_broadcasts b
			LEFT JOIN whatsapp_broadcast_messages m ON m.store_id = b.store_id AND m.broadcast_id = b.id AND m.status IN ('sent', 'delivered', 'read')
			WHERE b.sent_at IS NOT NULL AND `+r("b.sent_at"), args...).Scan(&out.BroadcastsSent, &out.BroadcastMessages)
	})
	return out, err
}
