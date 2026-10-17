package marketing

import (
	"context"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Subscribe connects automations and attribution to store events (worker).
func (s *Service) Subscribe(bus *outbox.Bus) {
	handle := func(fn func(ctx context.Context, tx db.TenantTx, id uuid.UUID) error) outbox.Handler {
		return func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
			id, err := uuid.Parse(e.Resource.ID)
			if err != nil {
				return nil //nolint:nilerr // not a resource id we handle
			}
			if isSample, err := e.SampleWork(ctx, tx); err != nil || isSample {
				return err // sample data has no outside effects (specs 32)
			}
			ctx, err = s.forStore(ctx, e.StoreID)
			if err != nil {
				return err
			}
			return fn(system(ctx), tx, id)
		}
	}
	bus.Subscribe("marketing.order_placed", "order.created", handle(s.orderPlaced))
	bus.Subscribe("marketing.order_fulfilled", "order.fulfilled", handle(s.orderFulfilled))
	bus.Subscribe("marketing.customer_created", "customer.created", handle(s.customerSubscribed))
	bus.Subscribe("marketing.customer_updated", "customer.updated", handle(s.customerSubscribed))
	// Product changes refresh feeds within the hour anyway; deletions and
	// price changes drop the cache so channels don't advertise them.
	bus.Subscribe("marketing.feeds", "product.*", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		if s.rc == nil {
			return nil
		}
		ctx, err := s.forStore(ctx, e.StoreID)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM feeds`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			s.dropFeedCache(ctx, id)
		}
		return rows.Err()
	})
}
