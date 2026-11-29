package launchpad

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// The cache warm-up (17): right after a start or an end, the store's top
// pages (home, its biggest collections, its best sellers of the last 30
// days; 200 at most) are fetched once so they're cached again before the
// rush. It runs in the background and never holds up the event.

const warmPages = 200

func (s *Service) warm(ctx context.Context, storeID uuid.UUID) {
	if s.storefront == nil || s.fetch == nil {
		return
	}
	sc := current(ctx)
	if sc.ID != storeID {
		return
	}
	var paths []string
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		paths, err = topPaths(ctx, tx)
		return err
	}); err != nil {
		s.log.WarnContext(ctx, "launchpad warm-up", slog.Any("error", err))
		return
	}
	base := s.storefront(sc.Handle)
	go func() {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		work := make(chan string)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for p := range work {
					if err := s.fetch(wctx, base+p); err != nil {
						s.log.DebugContext(wctx, "launchpad warm-up fetch", slog.String("path", p), slog.Any("error", err))
					}
				}
			}()
		}
		for _, p := range paths {
			select {
			case work <- p:
			case <-wctx.Done():
			}
		}
		close(work)
		wg.Wait()
	}()
}

// topPaths: home, then collections by size, then best sellers.
func topPaths(ctx context.Context, tx db.TenantTx) ([]string, error) {
	out := []string{"/"}
	rows, err := tx.Query(ctx, `SELECT '/collections/' || c.handle FROM collections c
		WHERE c.published_at IS NOT NULL ORDER BY c.products_count DESC, c.id LIMIT 40`)
	if err != nil {
		return nil, err
	}
	cols, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out = append(out, cols...)
	rows, err = tx.Query(ctx, `SELECT '/products/' || p.handle FROM products p
		LEFT JOIN (SELECT l.product_id, sum(l.quantity) AS n FROM order_lines l JOIN orders o ON o.store_id = l.store_id AND o.id = l.order_id
			WHERE o.created_at > now() - interval '30 days' GROUP BY l.product_id) s ON s.product_id = p.id
		WHERE p.deleted_at IS NULL AND p.published_at IS NOT NULL AND p.status = 'active'
		ORDER BY coalesce(s.n, 0) DESC, p.created_at DESC LIMIT $1`, warmPages-len(out))
	if err != nil {
		return nil, err
	}
	prods, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	return append(out, prods...), nil
}
