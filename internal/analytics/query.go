package analytics

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// The query layer: reports and the dashboard ask through these functions,
// never the tables directly, so storage can move (ClickHouse) per store
// without the API changing (spec 26 §2).

// Range is a date range in the store's time zone, both ends included.
type Range struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func (r Range) days() int { return int(r.To.Sub(r.From).Hours()/24) + 1 }

// Previous is the same length just before (dashboard comparison).
func (r Range) Previous() Range {
	n := r.days()
	return Range{From: r.From.AddDate(0, 0, -n), To: r.From.AddDate(0, 0, -1)}
}

// ParseRange reads from/to (YYYY-MM-DD); the default is the last 30 days.
func ParseRange(ctx context.Context, from, to string) (Range, error) {
	loc := location(current(ctx).Timezone)
	now := time.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	r := Range{From: today.AddDate(0, 0, -29), To: today}
	if from != "" {
		t, err := time.Parse("2006-01-02", from)
		if err != nil {
			return r, fieldErr("from", "invalid", "Use a date like 2026-01-31.")
		}
		r.From = t
	}
	if to != "" {
		t, err := time.Parse("2006-01-02", to)
		if err != nil {
			return r, fieldErr("to", "invalid", "Use a date like 2026-01-31.")
		}
		r.To = t
	}
	if r.To.Before(r.From) {
		return r, fieldErr("to", "invalid", "The end is before the start.")
	}
	if r.days() > 800 {
		return r, fieldErr("from", "too_long", "Choose at most about two years.")
	}
	return r, nil
}

// ---------- dashboard ----------

type Metric struct {
	Value   float64  `json:"value"`
	Compare *float64 `json:"compare"`
	Change  *float64 `json:"change"` // percent
}

func metric(v, prev float64) Metric {
	m := Metric{Value: v, Compare: &prev}
	if prev != 0 {
		c := math.Round((v-prev)/math.Abs(prev)*1000) / 10
		m.Change = &c
	}
	return m
}

type Point struct {
	Day      string  `json:"day"`
	Sales    float64 `json:"sales"`
	Orders   int64   `json:"orders"`
	Sessions int64   `json:"sessions"`
}

type Row struct {
	Key    string  `json:"key"`
	Label  string  `json:"label,omitempty"`
	Count  int64   `json:"count"`
	Value  float64 `json:"value"`
	Extra  float64 `json:"extra,omitempty"`
	Extra2 float64 `json:"extra2,omitempty"`
}

type Dashboard struct {
	Range        Range             `json:"range"`
	Compare      Range             `json:"compare"`
	Currency     string            `json:"currency"`
	Decimals     int               `json:"decimals"`
	Metrics      map[string]Metric `json:"metrics"`
	Series       []Point           `json:"series"`
	SeriesPrev   []Point           `json:"series_previous"`
	Funnel       []Row             `json:"funnel"`
	TopProducts  []Row             `json:"top_products"`
	ByChannel    []Row             `json:"by_channel"`
	ByDevice     []Row             `json:"by_device"`
	ByCountry    []Row             `json:"by_country"`
	ByReferrer   []Row             `json:"by_referrer"`
	LandingPages []Row             `json:"landing_pages"`
	TopSearches  []Row             `json:"top_searches"`
	Marketing    []Row             `json:"marketing"`
	Speed        map[string]any    `json:"speed"`
}

func decimalsOf(cur string) int {
	switch cur {
	case "KWD", "BHD", "OMR", "JOD", "TND", "LYD", "IQD":
		return 3
	case "JPY", "KRW":
		return 0
	}
	return 2
}

func (s *Service) Dashboard(ctx context.Context, r Range) (Dashboard, error) {
	if err := authz.Require(ctx, authz.AnalyticsView); err != nil {
		return Dashboard{}, err
	}
	sc := current(ctx)
	d := Dashboard{Range: r, Compare: r.Previous(), Currency: sc.Currency, Decimals: decimalsOf(sc.Currency), Metrics: map[string]Metric{}}
	div := math.Pow10(d.Decimals)
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		type totals struct {
			sales, net, gross, discounts, returns                    float64
			orders, units, customers, newCust                        int64
			sessions, visitors, cart, checkout, converted, returning int64
		}
		load := func(rg Range) (totals, error) {
			var t totals
			if err := tx.QueryRow(ctx, `SELECT coalesce(sum(total), 0)::float8, coalesce(sum(net), 0)::float8, coalesce(sum(gross), 0)::float8,
				coalesce(sum(discounts), 0)::float8, coalesce(sum(returns), 0)::float8, coalesce(sum(orders), 0), coalesce(sum(units), 0),
				coalesce(sum(customers), 0), coalesce(sum(new_customers), 0)
				FROM rollup_daily_sales WHERE day BETWEEN $1 AND $2`, rg.From, rg.To).Scan(&t.sales, &t.net, &t.gross, &t.discounts, &t.returns,
				&t.orders, &t.units, &t.customers, &t.newCust); err != nil {
				return t, err
			}
			err := tx.QueryRow(ctx, `SELECT coalesce(sum(sessions), 0), coalesce(sum(visitors), 0), coalesce(sum(added_to_cart), 0),
				coalesce(sum(reached_checkout), 0), coalesce(sum(converted), 0), coalesce(sum(returning_sessions), 0)
				FROM rollup_daily_traffic WHERE day BETWEEN $1 AND $2`, rg.From, rg.To).Scan(&t.sessions, &t.visitors, &t.cart, &t.checkout, &t.converted, &t.returning)
			return t, err
		}
		cur, err := load(r)
		if err != nil {
			return err
		}
		prev, err := load(d.Compare)
		if err != nil {
			return err
		}
		aov := func(t totals) float64 {
			if t.orders == 0 {
				return 0
			}
			return t.sales / div / float64(t.orders)
		}
		rate := func(a, b int64) float64 {
			if b == 0 {
				return 0
			}
			return math.Round(float64(a)/float64(b)*10000) / 100
		}
		var retCur, retPrev float64
		if err := tx.QueryRow(ctx, `SELECT coalesce(avg(CASE WHEN first_order THEN 0 ELSE 1 END) * 100, 0)::float8 FROM fact_orders
			WHERE day BETWEEN $1 AND $2 AND customer_id IS NOT NULL AND NOT cancelled`, r.From, r.To).Scan(&retCur); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce(avg(CASE WHEN first_order THEN 0 ELSE 1 END) * 100, 0)::float8 FROM fact_orders
			WHERE day BETWEEN $1 AND $2 AND customer_id IS NOT NULL AND NOT cancelled`, d.Compare.From, d.Compare.To).Scan(&retPrev); err != nil {
			return err
		}
		d.Metrics["total_sales"] = metric(cur.sales/div, prev.sales/div)
		d.Metrics["net_sales"] = metric(cur.net/div, prev.net/div)
		d.Metrics["gross_sales"] = metric(cur.gross/div, prev.gross/div)
		d.Metrics["discounts"] = metric(cur.discounts/div, prev.discounts/div)
		d.Metrics["returns"] = metric(cur.returns/div, prev.returns/div)
		d.Metrics["orders"] = metric(float64(cur.orders), float64(prev.orders))
		d.Metrics["average_order_value"] = metric(aov(cur), aov(prev))
		d.Metrics["sessions"] = metric(float64(cur.sessions), float64(prev.sessions))
		d.Metrics["visitors"] = metric(float64(cur.visitors), float64(prev.visitors))
		d.Metrics["conversion_rate"] = metric(rate(cur.converted, cur.sessions), rate(prev.converted, prev.sessions))
		d.Metrics["returning_customer_rate"] = metric(math.Round(retCur*100)/100, math.Round(retPrev*100)/100)
		d.Metrics["units"] = metric(float64(cur.units), float64(prev.units))
		d.Funnel = []Row{{Key: "sessions", Count: cur.sessions}, {Key: "added_to_cart", Count: cur.cart}, {Key: "reached_checkout", Count: cur.checkout},
			{Key: "converted", Count: cur.converted}}

		series := func(rg Range) ([]Point, error) {
			rows, err := tx.Query(ctx, `SELECT g::date, coalesce(s.total, 0)::float8, coalesce(s.orders, 0), coalesce(t.sessions, 0)
				FROM generate_series($1::date, $2::date, interval '1 day') g
				LEFT JOIN rollup_daily_sales s ON s.day = g::date LEFT JOIN rollup_daily_traffic t ON t.day = g::date ORDER BY g`, rg.From, rg.To)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Point, error) {
				var p Point
				var day time.Time
				err := row.Scan(&day, &p.Sales, &p.Orders, &p.Sessions)
				p.Day, p.Sales = day.Format("2006-01-02"), p.Sales/div
				return p, err
			})
		}
		if d.Series, err = series(r); err != nil {
			return err
		}
		if d.SeriesPrev, err = series(d.Compare); err != nil {
			return err
		}
		rowsOf := func(q string, args ...any) ([]Row, error) {
			rows, err := tx.Query(ctx, q, args...)
			if err != nil {
				return nil, err
			}
			out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Row, error) {
				var x Row
				return x, row.Scan(&x.Key, &x.Label, &x.Count, &x.Value)
			})
			if out == nil {
				out = []Row{}
			}
			return out, err
		}
		if d.TopProducts, err = rowsOf(`SELECT coalesce(l.product_id::text, ''), max(l.title), sum(l.quantity - l.refunded)::bigint, sum(l.net)::float8 / $3
			FROM fact_order_lines l WHERE l.day BETWEEN $1 AND $2 AND NOT l.cancelled GROUP BY l.product_id ORDER BY 4 DESC LIMIT 10`, r.From, r.To, div); err != nil {
			return err
		}
		if d.ByChannel, err = rowsOf(`SELECT s.channel, s.channel, count(*), coalesce(sum(o.total), 0)::float8 / $3
			FROM analytics_sessions s LEFT JOIN fact_orders o ON o.store_id = s.store_id AND o.order_id = s.order_id AND NOT o.cancelled
			WHERE s.day BETWEEN $1 AND $2 GROUP BY s.channel ORDER BY 3 DESC, 4 DESC`, r.From, r.To, div); err != nil {
			return err
		}
		if d.ByDevice, err = rowsOf(`SELECT device, device, count(*), (count(*) FILTER (WHERE converted))::float8 FROM analytics_sessions
			WHERE day BETWEEN $1 AND $2 GROUP BY device ORDER BY 3 DESC`, r.From, r.To); err != nil {
			return err
		}
		if d.ByCountry, err = rowsOf(`SELECT country, country, count(*), (count(*) FILTER (WHERE converted))::float8 FROM analytics_sessions
			WHERE day BETWEEN $1 AND $2 AND country <> '' GROUP BY country ORDER BY 3 DESC LIMIT 10`, r.From, r.To); err != nil {
			return err
		}
		if d.ByReferrer, err = rowsOf(`SELECT referrer_host, referrer_host, count(*), (count(*) FILTER (WHERE converted))::float8 FROM analytics_sessions
			WHERE day BETWEEN $1 AND $2 AND referrer_host <> '' GROUP BY referrer_host ORDER BY 3 DESC LIMIT 10`, r.From, r.To); err != nil {
			return err
		}
		if d.LandingPages, err = rowsOf(`SELECT landing_path, landing_path, count(*), (count(*) FILTER (WHERE converted))::float8 FROM analytics_sessions
			WHERE day BETWEEN $1 AND $2 GROUP BY landing_path ORDER BY 3 DESC LIMIT 10`, r.From, r.To); err != nil {
			return err
		}
		if d.TopSearches, err = rowsOf(`SELECT lower(search_query), lower(search_query), count(*), 0::float8 FROM analytics_events
			WHERE type = 'search_submitted' AND ts >= $1::date::timestamp AT TIME ZONE $3 AND ts < ($2::date + 1)::timestamp AT TIME ZONE $3
			  AND search_query IS NOT NULL GROUP BY lower(search_query) ORDER BY 3 DESC LIMIT 10`, r.From, r.To, tzOf(ctx)); err != nil {
			return err
		}
		if d.Marketing, err = rowsOf(`SELECT utm_source || ' / ' || utm_medium || CASE WHEN utm_campaign <> '' THEN ' / ' || utm_campaign ELSE '' END,
			utm_campaign, count(*), coalesce(sum(total), 0)::float8 / $3 FROM fact_orders
			WHERE day BETWEEN $1 AND $2 AND NOT cancelled AND utm_source <> '' GROUP BY utm_source, utm_medium, utm_campaign ORDER BY 4 DESC LIMIT 10`,
			r.From, r.To, div); err != nil {
			return err
		}
		d.Speed, err = speed(ctx, tx, r)
		return err
	})
	return d, err
}

func tzOf(ctx context.Context) string {
	if tz := current(ctx).Timezone; tz != "" {
		return tz
	}
	return "UTC"
}

// speed: 75th percentile web vitals and a 0–100 score (Shopify's speed
// report idea: LCP and INP weigh most).
func speed(ctx context.Context, tx db.TenantTx, r Range) (map[string]any, error) {
	var lcp, inp, cls, ttfb *float64
	var n int64
	err := tx.QueryRow(ctx, `SELECT percentile_cont(0.75) WITHIN GROUP (ORDER BY (data->>'lcp')::float8),
		  percentile_cont(0.75) WITHIN GROUP (ORDER BY (data->>'inp')::float8),
		  percentile_cont(0.75) WITHIN GROUP (ORDER BY (data->>'cls')::float8),
		  percentile_cont(0.75) WITHIN GROUP (ORDER BY (data->>'ttfb')::float8), count(*)
		FROM analytics_events WHERE type = 'web_vitals' AND ts >= $1::date::timestamp AT TIME ZONE $3 AND ts < ($2::date + 1)::timestamp AT TIME ZONE $3`,
		r.From, r.To, tzOf(ctx)).Scan(&lcp, &inp, &cls, &ttfb, &n)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"samples": n, "lcp": lcp, "inp": inp, "cls": cls, "ttfb": ttfb, "score": nil}
	if n == 0 || lcp == nil {
		return out, nil
	}
	// Each vital scores 100 when "good", 0 when "poor", linear between.
	scale := func(v *float64, good, poor float64) float64 {
		if v == nil {
			return 100
		}
		switch {
		case *v <= good:
			return 100
		case *v >= poor:
			return 0
		}
		return 100 * (poor - *v) / (poor - good)
	}
	clsV := (*float64)(nil)
	if cls != nil {
		c := *cls / 1000 // the script sends CLS × 1000
		clsV = &c
	}
	score := 0.4*scale(lcp, 2500, 4000) + 0.3*scale(inp, 200, 500) + 0.2*scale(clsV, 0.1, 0.25) + 0.1*scale(ttfb, 800, 1800)
	out["score"] = math.Round(score)
	out["cls"] = clsV
	return out, nil
}

// ---------- live view ----------

type Live struct {
	Visitors  int64             `json:"visitors"`
	Carts     int64             `json:"carts"`
	Checkout  int64             `json:"checkout"`
	Purchased int64             `json:"purchased"`
	Locations []Row             `json:"locations"`
	Today     map[string]Metric `json:"today"`
	Currency  string            `json:"currency"`
	Decimals  int               `json:"decimals"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// LiveView: the last 10 minutes (Redis) and today against yesterday.
func (s *Service) LiveView(ctx context.Context) (Live, error) {
	if err := authz.Require(ctx, authz.AnalyticsView); err != nil {
		return Live{}, err
	}
	sc := current(ctx)
	out := Live{Today: map[string]Metric{}, Currency: sc.Currency, Decimals: decimalsOf(sc.Currency), UpdatedAt: time.Now().UTC(), Locations: []Row{}}
	if s.rc != nil {
		k := liveKeys(sc.ID)
		min := fmt.Sprint(time.Now().Add(-10 * time.Minute).Unix())
		if n, err := s.rc.ZCount(ctx, k("visitors"), min, "+inf").Result(); err == nil {
			out.Visitors = n
		}
		members, err := s.rc.ZRangeByScore(ctx, k("geo"), &redis.ZRangeBy{Min: min, Max: "+inf"}).Result()
		if err == nil {
			geo := map[string]int64{}
			seen := map[string]bool{}
			for _, m := range members {
				parts := splitN(m, "|", 3)
				if len(parts) != 3 || seen[parts[0]] {
					continue
				}
				seen[parts[0]] = true
				geo[parts[1]+"|"+parts[2]]++
			}
			for g, n := range geo {
				p := splitN(g, "|", 2)
				out.Locations = append(out.Locations, Row{Key: p[0], Label: p[1], Count: n})
			}
			sort.Slice(out.Locations, func(i, j int) bool {
				if out.Locations[i].Count != out.Locations[j].Count {
					return out.Locations[i].Count > out.Locations[j].Count
				}
				return out.Locations[i].Key < out.Locations[j].Key
			})
		}
		for name, dst := range map[string]*int64{"carts": &out.Carts, "checkout": &out.Checkout, "purchased": &out.Purchased} {
			if n, err := s.rc.ZCount(ctx, k(name), min, "+inf").Result(); err == nil {
				*dst = n
			}
		}
	}
	loc := location(sc.Timezone)
	now := time.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	div := math.Pow10(out.Decimals)
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		// Yesterday up to the same time of day, for a fair comparison.
		var salesT, salesY float64
		var ordersT, ordersY, sessT, sessY int64
		startT := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		startY := startT.AddDate(0, 0, -1)
		elapsed := now.Sub(startT)
		q := `SELECT coalesce(sum(total + refunded), 0)::float8, count(*) FROM fact_orders WHERE processed_at >= $1 AND processed_at < $2 AND NOT cancelled`
		if err := tx.QueryRow(ctx, q, startT, now).Scan(&salesT, &ordersT); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, q, startY, startY.Add(elapsed)).Scan(&salesY, &ordersY); err != nil {
			return err
		}
		sq := `SELECT count(*) FROM analytics_sessions WHERE started_at >= $1 AND started_at < $2`
		if err := tx.QueryRow(ctx, sq, startT, now).Scan(&sessT); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, sq, startY, startY.Add(elapsed)).Scan(&sessY); err != nil {
			return err
		}
		out.Today["total_sales"] = metric(salesT/div, salesY/div)
		out.Today["orders"] = metric(float64(ordersT), float64(ordersY))
		out.Today["sessions"] = metric(float64(sessT), float64(sessY))
		_ = today
		return nil
	})
	return out, err
}

func liveKeys(store uuid.UUID) func(string) string {
	k := cache.ForStore(store)
	return func(name string) string { return k.Key("live", name) }
}

func splitN(s, sep string, n int) []string { return strings.SplitN(s, sep, n) }
