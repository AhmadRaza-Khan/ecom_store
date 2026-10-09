package shipping

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// ExpireSlotHoldsArgs frees delivery slots held by checkouts that were never
// completed.
type ExpireSlotHoldsArgs struct{}

func (ExpireSlotHoldsArgs) Kind() string { return "shipping.expire_slot_holds" }

type ExpireSlotHoldsWorker struct {
	river.WorkerDefaults[ExpireSlotHoldsArgs]
	Shipping *Service
	Pool     *pgxpool.Pool // sooquna_platform: finds expired holds across stores
}

func (w *ExpireSlotHoldsWorker) Work(ctx context.Context, _ *river.Job[ExpireSlotHoldsArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT store_id, ref FROM delivery_slot_holds WHERE expires_at < now() ORDER BY expires_at LIMIT 1000`)
	if err != nil {
		return err
	}
	type hold struct {
		store uuid.UUID
		ref   string
	}
	holds, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (hold, error) {
		var h hold
		return h, r.Scan(&h.store, &h.ref)
	})
	if err != nil {
		return err
	}
	for _, h := range holds {
		err := w.Shipping.tdb.WithStore(ctx, h.store, func(tx db.TenantTx) error {
			// Re-check under the transaction: the order may have confirmed it.
			var expired bool
			if err := tx.QueryRow(ctx, `SELECT coalesce(expires_at < now(), false) FROM delivery_slot_holds WHERE ref = $1 FOR UPDATE`, h.ref).
				Scan(&expired); err != nil || !expired {
				if noRows(err) {
					return nil
				}
				return err
			}
			return w.Shipping.ReleaseSlot(ctx, tx, h.ref)
		})
		if err != nil {
			w.Shipping.log.WarnContext(ctx, "releasing expired delivery slot failed", slog.String("ref", h.ref), slog.Any("error", err))
		}
	}
	return nil
}

func ExpireSlotHoldsJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return ExpireSlotHoldsArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}
