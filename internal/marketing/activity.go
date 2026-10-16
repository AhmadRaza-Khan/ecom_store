package marketing

// Marketing overview (27 §6): what each channel and campaign brought in,
// from UTM attribution (26), with email results, abandoned checkout
// recovery and the month's email quota.

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
)

type ChannelRow struct {
	Source     string  `json:"source"`
	Medium     string  `json:"medium"`
	Campaign   string  `json:"campaign"`
	Channel    string  `json:"channel"`
	Sessions   int     `json:"sessions"`
	Orders     int     `json:"orders"`
	Sales      int64   `json:"sales"`
	Conversion float64 `json:"conversion"`
}

type Overview struct {
	Range    analytics.Range `json:"range"`
	Currency string          `json:"currency"`
	Sessions int             `json:"sessions"`
	Orders   int             `json:"orders"`
	Sales    int64           `json:"sales"`
	Channels []ChannelRow    `json:"channels"`
	Email    struct {
		Sent    int   `json:"sent"`
		Opened  int   `json:"opened"`
		Clicked int   `json:"clicked"`
		Orders  int   `json:"orders"`
		Sales   int64 `json:"sales"`
	} `json:"email"`
	Recovery struct {
		Abandoned int   `json:"abandoned"`
		Reminded  int   `json:"reminded"`
		Recovered int   `json:"recovered"`
		Sales     int64 `json:"sales"`
	} `json:"recovery"`
	Usage Usage `json:"usage"`
}

func (s *Service) Overview(ctx context.Context, r analytics.Range) (Overview, error) {
	if err := authz.Require(ctx, authz.MarketingView); err != nil {
		return Overview{}, err
	}
	sc := current(ctx)
	tz := sc.Timezone
	if tz == "" {
		tz = "UTC"
	}
	o := Overview{Range: r, Currency: sc.Currency, Channels: []ChannelRow{}}
	from, to := r.From.Format("2006-01-02"), r.To.Format("2006-01-02")
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT s.utm_source, s.utm_medium, s.utm_campaign, s.channel, count(*), count(f.order_id), coalesce(sum(f.total), 0)
			FROM analytics_sessions s LEFT JOIN fact_orders f ON f.store_id = s.store_id AND f.order_id = s.order_id AND NOT f.cancelled
			WHERE s.day BETWEEN $1 AND $2 GROUP BY 1, 2, 3, 4 ORDER BY 7 DESC, 5 DESC LIMIT 100`, from, to)
		if err != nil {
			return err
		}
		o.Channels, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ChannelRow, error) {
			var c ChannelRow
			err := r.Scan(&c.Source, &c.Medium, &c.Campaign, &c.Channel, &c.Sessions, &c.Orders, &c.Sales)
			if c.Sessions > 0 {
				c.Conversion = float64(int(10000*float64(c.Orders)/float64(c.Sessions))) / 100
			}
			return c, err
		})
		if err != nil {
			return err
		}
		if o.Channels == nil {
			o.Channels = []ChannelRow{}
		}
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM analytics_sessions WHERE day BETWEEN $1 AND $2),
			count(*), coalesce(sum(total), 0) FROM fact_orders WHERE day BETWEEN $1 AND $2 AND NOT cancelled`, from, to).
			Scan(&o.Sessions, &o.Orders, &o.Sales); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'sent'), count(opened_at), count(clicked_at), count(attributed_order_id),
			coalesce(sum(attributed_total), 0) FROM marketing_messages
			WHERE (sent_at AT TIME ZONE $3)::date BETWEEN $1 AND $2`, from, to, tz).
			Scan(&o.Email.Sent, &o.Email.Opened, &o.Email.Clicked, &o.Email.Orders, &o.Email.Sales); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE c.recovery_sent_at IS NOT NULL),
			count(*) FILTER (WHERE c.completed_order_id IS NOT NULL AND c.recovery_clicked_at IS NOT NULL),
			coalesce(sum(o.total) FILTER (WHERE c.recovery_clicked_at IS NOT NULL), 0)
			FROM checkouts c LEFT JOIN orders o ON o.store_id = c.store_id AND o.id = c.completed_order_id AND o.cancelled_at IS NULL
			WHERE c.abandoned_at IS NOT NULL AND (c.abandoned_at AT TIME ZONE $3)::date BETWEEN $1 AND $2`, from, to, tz).
			Scan(&o.Recovery.Abandoned, &o.Recovery.Reminded, &o.Recovery.Recovered, &o.Recovery.Sales); err != nil {
			return err
		}
		o.Usage.Limit, o.Usage.Used, err = s.quota(ctx, tx)
		return err
	})
	return o, err
}
