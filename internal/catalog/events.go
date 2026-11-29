package catalog

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/shell"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Subscribe registers catalog reactions to domain events (worker side).
func (s *Service) Subscribe(bus *outbox.Bus, stores *tenancy.Resolver) {
	// Smart collections follow product changes (specs 08 §3: within 10s).
	bus.Subscribe("catalog.smart_collections", "product.*", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // bulk events have no single product: nothing to recompute
		}
		sc, err := stores.ByID(ctx, e.StoreID)
		if err != nil {
			return err
		}
		return s.recomputeProduct(ctx, tx, id, sc.Currency)
	})
	// "Inventory stock" conditions follow stock changes (debounced events).
	bus.Subscribe("catalog.smart_collections_stock", "inventory_level.updated", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		itemID, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not an inventory item
		}
		var productID uuid.UUID
		err = tx.QueryRow(ctx, `SELECT v.product_id FROM inventory_items ii JOIN variants v ON v.store_id = ii.store_id AND v.id = ii.variant_id
			WHERE ii.id = $1 AND EXISTS (SELECT 1 FROM collections c WHERE c.kind = 'smart' AND c.rules @> '[{"column": "inventory_stock"}]')`,
			itemID).Scan(&productID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // item gone, or no stock-based collections
		}
		if err != nil {
			return err
		}
		sc, err := stores.ByID(ctx, e.StoreID)
		if err != nil {
			return err
		}
		return s.recomputeProduct(ctx, tx, productID, sc.Currency)
	})
}

// ---------- scheduled publishing ----------

// PublishScheduledArgs publishes products whose publish_at has passed.
type PublishScheduledArgs struct{}

func (PublishScheduledArgs) Kind() string { return "catalog.publish_scheduled" }

type PublishScheduledWorker struct {
	river.WorkerDefaults[PublishScheduledArgs]
	Catalog *Service
}

func (w *PublishScheduledWorker) Work(ctx context.Context, _ *river.Job[PublishScheduledArgs]) error {
	s := w.Catalog
	due, err := catalogdb.New(s.pool).DueScheduledProducts(ctx)
	if err != nil {
		return err
	}
	ctx = audit.WithActor(ctx, audit.Actor{Type: "system", Name: "scheduled publishing"})
	if err := s.unpublishDue(ctx); err != nil {
		return err
	}
	for _, d := range due {
		err := s.tdb.WithStore(ctx, d.StoreID, func(tx db.TenantTx) error {
			q := catalogdb.New(tx)
			if err := q.PublishScheduled(ctx, d.ID); err != nil {
				return err
			}
			if err := s.setChannel(ctx, tx, q, d.ID, true); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, audit.Entry{Action: "product.published", ResourceType: resourceProduct, ResourceID: d.ID.String(),
				Metadata: map[string]any{"scheduled": true}}); err != nil {
				return err
			}
			return s.events.Emit(ctx, tx, "product.updated", outbox.Resource{Type: resourceProduct, ID: d.ID.String()}, nil)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func PublishScheduledJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return PublishScheduledArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// ---------- nightly smart collection reconciliation ----------

// ReconcileArgs rebuilds every smart collection of one store.
type ReconcileArgs struct {
	jobs.Store
}

func (ReconcileArgs) Kind() string { return "catalog.reconcile_collections" }
func (ReconcileArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true, ByPeriod: time.Hour}}
}

// ReconcileAllArgs fans out ReconcileArgs per store with smart collections.
type ReconcileAllArgs struct{}

func (ReconcileAllArgs) Kind() string { return "catalog.reconcile_all" }

type ReconcileAllWorker struct {
	river.WorkerDefaults[ReconcileAllArgs]
	Catalog *Service
	Jobs    func() *jobs.Client
}

func (w *ReconcileAllWorker) Work(ctx context.Context, _ *river.Job[ReconcileAllArgs]) error {
	rows, err := w.Catalog.pool.Query(ctx, `SELECT DISTINCT store_id FROM collections WHERE kind = 'smart'`)
	if err != nil {
		return err
	}
	var stores []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		stores = append(stores, id)
	}
	rows.Close()
	for _, id := range stores {
		if _, err := w.Jobs().Insert(ctx, ReconcileArgs{Store: jobs.Store{ID: id}}, nil); err != nil {
			return err
		}
	}
	return nil
}

func ReconcileAllJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return ReconcileAllArgs{}, nil }, nil)
}

// RegisterWorkers adds every catalog worker.
func (s *Service) RegisterWorkers(workers *river.Workers, stores *tenancy.Resolver, client func() *jobs.Client, runner shell.Runner) {
	river.AddWorker(workers, &BulkWorker{Catalog: s, Runner: runner})
	river.AddWorker(workers, &ImportWorker{Catalog: s, Runner: runner, Stores: stores})
	river.AddWorker(workers, &ExportWorker{Catalog: s, Runner: runner, Stores: stores})
	river.AddWorker(workers, &PublishScheduledWorker{Catalog: s})
	river.AddWorker(workers, &ReconcileAllWorker{Catalog: s, Jobs: client})
	jobs.AddStoreWorker(workers, s.tdb, func(ctx context.Context, tx db.TenantTx, job *river.Job[ReconcileArgs]) error {
		sc, err := stores.ByID(ctx, job.Args.ID)
		if err != nil {
			return err
		}
		cols, err := catalogdb.New(tx).SmartCollections(ctx)
		if err != nil {
			return err
		}
		ctx = tenancy.NewContext(ctx, sc)
		for _, c := range cols {
			if err := s.recomputeCollection(ctx, tx, c); err != nil {
				return err
			}
		}
		return nil
	})
}
