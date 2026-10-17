package controls

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

// KeywordScanArgs scans products changed in the last day for prohibited
// keywords (counterfeit, weapons, drugs, ... as the trust team lists them)
// and flags their stores for review.
type KeywordScanArgs struct{}

func (KeywordScanArgs) Kind() string { return "controls.keyword_scan" }

type KeywordScanWorker struct {
	river.WorkerDefaults[KeywordScanArgs]
	Controls *Service
}

// scanWindow overlaps the daily schedule so nothing falls between runs.
const scanWindow = 26 * time.Hour

func (w *KeywordScanWorker) Work(ctx context.Context, _ *river.Job[KeywordScanArgs]) error {
	if err := w.Controls.scanChargebacks(ctx); err != nil {
		return err
	}
	s := w.Controls
	kws := s.prohibitedKeywords(ctx)
	if len(kws) == 0 {
		return nil
	}
	patterns := make([]string, len(kws))
	for i, k := range kws {
		patterns[i] = "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(k) + "%"
	}
	// sooquna_platform reads across stores (BYPASSRLS).
	rows, err := s.platform.Query(ctx, `SELECT p.store_id, p.id, p.title FROM products p
		WHERE p.deleted_at IS NULL AND p.updated_at > now() - $2::interval
		  AND (lower(p.title) LIKE ANY ($1) OR lower(p.body_html) LIKE ANY ($1) OR lower(p.vendor) LIKE ANY ($1))
		ORDER BY p.store_id LIMIT 5000`, patterns, scanWindow.String())
	if err != nil {
		return err
	}
	type hit struct {
		id    uuid.UUID
		title string
	}
	byStore := map[uuid.UUID][]hit{}
	for rows.Next() {
		var store uuid.UUID
		var h hit
		if err := rows.Scan(&store, &h.id, &h.title); err != nil {
			rows.Close()
			return err
		}
		byStore[store] = append(byStore[store], h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for store, hits := range byStore {
		sample := []map[string]any{}
		matched := map[string]bool{}
		for i, h := range hits {
			for _, k := range s.keywordHits(ctx, h.title) {
				matched[k] = true
			}
			if i < 10 {
				sample = append(sample, map[string]any{"product_id": h.id, "title": h.title})
			}
		}
		keywords := make([]string, 0, len(matched))
		for k := range matched {
			keywords = append(keywords, k)
		}
		score := min(30+10*len(hits), 90)
		if err := s.RaiseFlag(ctx, store, "prohibited_products", score, map[string]any{
			"products": len(hits), "sample": sample, "keywords": keywords}); err != nil {
			return err
		}
	}
	return nil
}

func KeywordScanJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return KeywordScanArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// Chargeback thresholds: card schemes start monitoring merchants around 1%.
const (
	chargebackRate = 0.01
	chargebackMin  = 3
)

// scanChargebacks flags stores whose chargebacks over 90 days pass 1% of
// their successful card payments (and at least 3, so one bad week on a tiny
// store isn't a pattern).
func (s *Service) scanChargebacks(ctx context.Context) error {
	rows, err := s.platform.Query(ctx, `SELECT store_id,
		count(*) FILTER (WHERE kind = 'chargeback' AND status = 'success') AS chargebacks,
		count(*) FILTER (WHERE kind IN ('sale', 'capture') AND status = 'success') AS payments
		FROM payment_transactions WHERE created_at > now() - interval '90 days' AND NOT test
		GROUP BY store_id HAVING count(*) FILTER (WHERE kind = 'chargeback' AND status = 'success') >= $1`, chargebackMin)
	if err != nil {
		return err
	}
	type stat struct {
		store            uuid.UUID
		chargebacks, pay int64
	}
	stats, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (stat, error) {
		var x stat
		return x, r.Scan(&x.store, &x.chargebacks, &x.pay)
	})
	if err != nil {
		return err
	}
	for _, x := range stats {
		rate := float64(x.chargebacks) / float64(max(x.pay, 1))
		if rate < chargebackRate {
			continue
		}
		score := min(40+int(rate*1000), 95)
		if err := s.RaiseFlag(ctx, x.store, "chargebacks", score, map[string]any{
			"chargebacks_90d": x.chargebacks, "payments_90d": x.pay, "rate": rate}); err != nil {
			return err
		}
	}
	return nil
}
