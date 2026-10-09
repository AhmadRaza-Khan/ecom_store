package customers

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// TestSegmentPerformance checks specs 10 §9: segment queries answer in under
// 2s for a store with 1M customers. Slow to set up; run with SOOQUNA_PERF=1.
func TestSegmentPerformance(t *testing.T) {
	if os.Getenv("SOOQUNA_PERF") == "" {
		t.Skip("set SOOQUNA_PERF=1 to run")
	}
	e := newEnv(t)
	ctx := context.Background()
	start := time.Now()
	_, err := e.owner.Exec(ctx, `
		INSERT INTO customers (store_id, id, email, first_name, last_name, currency, orders_count, total_spent, first_order_at, last_order_at,
		  email_marketing_state, created_at)
		SELECT $1, gen_random_uuid(), 'c' || i || '@example.com', 'First' || (i % 5000), 'Last' || (i % 7000), 'QAR',
		  (i % 7), (i % 7) * ((i::bigint * 7919) % 50000), CASE WHEN i % 7 > 0 THEN now() - ((i % 700) || ' days')::interval END,
		  CASE WHEN i % 7 > 0 THEN now() - ((i % 400) || ' days')::interval END,
		  CASE WHEN i % 3 = 0 THEN 'subscribed' ELSE 'not_subscribed' END, now() - ((i % 1000) || ' days')::interval
		FROM generate_series(1, 1000000) i`, e.store)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO customer_tags (store_id, customer_id, tag)
		SELECT store_id, id, CASE WHEN orders_count > 4 THEN 'vip' ELSE 'regular' END FROM customers WHERE store_id = $1 AND orders_count > 2`, e.store)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO customer_addresses (store_id, id, customer_id, city, country_code, is_default)
		SELECT store_id, gen_random_uuid(), id, (ARRAY['Doha', 'Al Rayyan', 'Al Wakrah', 'Lusail'])[1 + (orders_count % 4)], 'QA', true
		FROM customers WHERE store_id = $1 AND orders_count > 0`, e.store)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, "ANALYZE customers; ANALYZE customer_tags; ANALYZE customer_addresses")
	require.NoError(t, err)
	t.Logf("seeded 1M customers in %s", time.Since(start).Round(time.Second))

	queries := []string{
		"number_of_orders >= 3 AND amount_spent > 500 AND last_order_date > -90d",
		"customer_tags CONTAINS 'vip'",
		"email_subscription_status = 'SUBSCRIBED'",
		"customer_cities CONTAINS 'Doha' AND number_of_orders >= 2",
		"customer_email_domain = 'example.com' AND NOT customer_tags CONTAINS 'regular'",
	}
	for _, d := range DefaultSegments {
		queries = append(queries, d.Query)
	}
	if only := os.Getenv("SOOQUNA_PERF_ONLY"); only != "" {
		queries = []string{only}
	}
	for _, q := range queries {
		if os.Getenv("SOOQUNA_PERF_EXPLAIN") != "" {
			_, sql, args, err := e.s.compileQuery(e.ctx, q, nil)
			require.NoError(t, err)
			require.NoError(t, e.s.tdb.WithStore(e.ctx, e.store, func(tx db.TenantTx) error {
				if err := noJIT(e.ctx, tx); err != nil {
					return err
				}
				rows, err := tx.Query(e.ctx, "EXPLAIN (ANALYZE, BUFFERS) SELECT count(*) FROM customers c WHERE c.deleted_at IS NULL AND ("+sql+")", args...)
				if err != nil {
					return err
				}
				plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
				t.Logf("%s\n%s", q, strings.Join(plan, "\n"))
				return err
			}))
		}
		began := time.Now()
		p, err := e.s.PreviewSegment(e.ctx, q)
		took := time.Since(began)
		require.NoError(t, err, q)
		require.True(t, p.Valid, q)
		t.Logf("%6dms %8d  %s", took.Milliseconds(), p.Count, q)
		assert.Less(t, took, 2*time.Second, q)
	}
}
