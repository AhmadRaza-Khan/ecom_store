// Package sample adds and removes sample data (specs 32): the store
// wizard's "Start with sample products", the Home "Explore with sample
// data" card and the developer seeder. Everything goes through the real
// services (catalog, inventory, customers, orders, discounts, content), in a
// sample context so nothing is emailed, sent to apps, invoiced or counted as
// revenue; seed_records is the source of truth for removal.
package sample

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/localize"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	samplectx "github.com/sooquna/sooquna/internal/platform/sample"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Rasterizer turns an SVG into a JPEG (libvips; the worker and the seeder
// set it, the API process only queues jobs).
type Rasterizer func(svg []byte) ([]byte, error)

type Service struct {
	tdb       *db.TenantDB
	platform  *pgxpool.Pool
	rc        redis.Cmdable
	jobs      *jobs.Client
	stores    *tenancy.Resolver
	catalog   *catalog.Service
	inventory *inventory.Service
	customers *customers.Service
	discounts *discounts.Service
	content   *content.Service
	media     *media.Service
	orders    *orders.Service
	localize  *localize.Service
	shipping  *shipping.Service
	analytics *analytics.Service
	log       *slog.Logger

	raster    Rasterizer
	rasterMu  sync.Mutex
	rasterOut map[string][]byte // rendered pictures, by spec
}

// Deps are the services sample data goes through.
type Deps struct {
	Catalog   *catalog.Service
	Inventory *inventory.Service
	Customers *customers.Service
	Discounts *discounts.Service
	Content   *content.Service
	Media     *media.Service
	Orders    *orders.Service
	Localize  *localize.Service
	Shipping  *shipping.Service
	Analytics *analytics.Service
}

func NewService(tdb *db.TenantDB, platform *pgxpool.Pool, rc redis.Cmdable, jc *jobs.Client, stores *tenancy.Resolver, d Deps, log *slog.Logger) *Service {
	return &Service{tdb: tdb, platform: platform, rc: rc, jobs: jc, stores: stores, catalog: d.Catalog, inventory: d.Inventory, customers: d.Customers,
		discounts: d.Discounts, content: d.Content, media: d.Media, orders: d.Orders, localize: d.Localize, shipping: d.Shipping,
		analytics: d.Analytics, log: log, rasterOut: map[string][]byte{}}
}

// SetRasterizer enables pictures (worker, seeder).
func (s *Service) SetRasterizer(r Rasterizer) { s.raster = r }

var (
	ErrHasOrders = errs.Conflict("store_has_orders", "Sample data can only be added to a store without real orders.")
	ErrPresent   = errs.Conflict("sample_data_present", "This store already has sample data. Remove it first.")
	ErrNone      = errs.NotFound("no_sample_data", "This store has no sample data.")
	ErrBusy      = errs.Conflict("sample_data_busy", "Sample data is still being added or removed. Try again in a minute.")
)

// Kinds of batches.
const (
	KindMerchant  = "merchant"
	KindDeveloper = "developer"
	KindLoadTest  = "load_test"
)

// tables with is_sample, by resource type.
var flagged = map[string]string{"product": "products", "customer": "customers", "order": "orders", "collection": "collections",
	"page": "pages", "article": "articles", "discount": "discounts"}

// editable: types the merchant can change and may want to keep.
var editable = map[string]string{"product": "products", "collection": "collections", "page": "pages", "article": "articles",
	"discount": "discounts", "blog": "blogs"}

// ---------- status ----------

type Batch struct {
	ID         uuid.UUID        `json:"id"`
	Kind       string           `json:"kind"`
	Industry   string           `json:"industry"`
	Status     string           `json:"status"` // seeding | ready | failed | removing | removed
	Counts     map[string]int   `json:"counts"`
	Kept       map[string][]any `json:"kept,omitempty"`
	Error      string           `json:"error,omitempty"`
	CreatedAt  time.Time        `json:"created_at"`
	FinishedAt *time.Time       `json:"finished_at"`
	RemovedAt  *time.Time       `json:"removed_at"`
}

type Status struct {
	Present       bool                   `json:"present"` // a batch is seeding, ready or being removed
	Batch         *Batch                 `json:"batch"`
	IDs           map[string][]uuid.UUID `json:"ids"`    // sample rows by type (badges)
	Edited        map[string]int         `json:"edited"` // changed since seeding, by type
	ShowInReports bool                   `json:"show_in_reports"`
	CanAdd        bool                   `json:"can_add"` // no batch and no real orders
	Industries    []string               `json:"industries"`
}

const batchCols = `id, kind, industry, status, counts, kept, coalesce(error, ''), created_at, finished_at, removed_at`

func scanBatch(r pgx.Row) (Batch, error) {
	var b Batch
	var counts, kept []byte
	if err := r.Scan(&b.ID, &b.Kind, &b.Industry, &b.Status, &counts, &kept, &b.Error, &b.CreatedAt, &b.FinishedAt, &b.RemovedAt); err != nil {
		return b, err
	}
	_ = json.Unmarshal(counts, &b.Counts)
	_ = json.Unmarshal(kept, &b.Kept)
	return b, nil
}

// liveBatch is the store's seeding, ready or removing batch, if any.
func liveBatch(ctx context.Context, tx db.TenantTx) (*Batch, error) {
	b, err := scanBatch(tx.QueryRow(ctx, `SELECT `+batchCols+` FROM seed_batches WHERE status IN ('seeding', 'ready', 'removing')`))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// Status reports the store's sample data (any member: the admin shows
// badges and the Home banner).
func (s *Service) Status(ctx context.Context) (Status, error) {
	out := Status{IDs: map[string][]uuid.UUID{}, Edited: map[string]int{}, Industries: Industries}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		b, err := liveBatch(ctx, tx)
		if err != nil {
			return err
		}
		if b == nil {
			// The last removed or failed batch, for the "removed" notice.
			last, err := scanBatch(tx.QueryRow(ctx, `SELECT `+batchCols+` FROM seed_batches ORDER BY created_at DESC LIMIT 1`))
			if err == nil {
				out.Batch = &last
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		} else {
			out.Present, out.Batch = true, b
			rows, err := tx.Query(ctx, `SELECT resource_type, resource_id FROM seed_records WHERE batch_id = $1 AND resource_type = ANY($2)
				ORDER BY resource_type LIMIT 20000`, b.ID, []string{"product", "customer", "order", "collection", "page", "article", "discount"})
			if err != nil {
				return err
			}
			for rows.Next() {
				var t string
				var id uuid.UUID
				if err := rows.Scan(&t, &id); err != nil {
					rows.Close()
					return err
				}
				out.IDs[t] = append(out.IDs[t], id)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if b.Status == "ready" {
				if out.Edited, err = editedCounts(ctx, tx, b.ID); err != nil {
					return err
				}
			}
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT sample_in_reports FROM store_settings), false)`).Scan(&out.ShowInReports); err != nil {
			return err
		}
		real, err := hasRealOrders(ctx, tx)
		out.CanAdd = b == nil && !real
		return err
	})
	return out, err
}

func hasRealOrders(ctx context.Context, tx db.TenantTx) (bool, error) {
	var real bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM orders WHERE NOT is_sample)`).Scan(&real)
	return real, err
}

// editedCounts: rows whose version moved since seeding finished.
func editedCounts(ctx context.Context, tx db.TenantTx, batch uuid.UUID) (map[string]int, error) {
	out := map[string]int{}
	for typ, table := range editable {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM seed_records r JOIN `+table+` t ON t.store_id = r.store_id AND t.id = r.resource_id
			WHERE r.batch_id = $1 AND r.resource_type = $2 AND r.version_at_seed IS NOT NULL AND t.version > r.version_at_seed`, batch, typ).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			out[typ] = n
		}
	}
	return out, nil
}

// ---------- start / remove ----------

// Options size a batch (the developer seeder scales them up).
type Options struct {
	Industry  string `json:"industry"`
	Products  int    `json:"products,omitempty"`  // 0: the dataset (20–30)
	Customers int    `json:"customers,omitempty"` // 0: 25
	Orders    int    `json:"orders,omitempty"`    // 0: 40
	Days      int    `json:"days,omitempty"`      // orders spread over; 0: 60
	Seed      uint64 `json:"seed,omitempty"`      // 0: from the batch id
	NoImages  bool   `json:"no_images,omitempty"`
}

func (o Options) withDefaults() Options {
	if o.Customers <= 0 {
		o.Customers = 25
	}
	if o.Orders < 0 {
		o.Orders = 0
	} else if o.Orders == 0 {
		o.Orders = 40
	}
	if o.Days <= 0 {
		o.Days = 60
	}
	o.Industry = IndustryOf(o.Industry)
	return o
}

// Start records a batch and queues the seeding (merchant: only in a store
// without real orders).
func (s *Service) Start(ctx context.Context, kind string, o Options) (uuid.UUID, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return uuid.Nil, err
	}
	o.Industry = IndustryOf(o.Industry)
	id := ids.New()
	var by *uuid.UUID
	if e, ok := authz.FromContext(ctx); ok && e.UserID != uuid.Nil {
		by = &e.UserID
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if b, err := liveBatch(ctx, tx); err != nil {
			return err
		} else if b != nil {
			return ErrPresent
		}
		if kind == KindMerchant {
			if real, err := hasRealOrders(ctx, tx); err != nil {
				return err
			} else if real {
				return ErrHasOrders
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO seed_batches (store_id, id, kind, industry, created_by) VALUES ($1, $2, $3, $4, $5)`,
			tx.StoreID(), id, kind, o.Industry, by); err != nil {
			if isUnique(err) {
				return ErrPresent
			}
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, SeedArgs{Store: jobs.Store{ID: tx.StoreID()}, BatchID: id, BatchKind: kind, Options: o}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "sample_data.requested", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"industry": o.Industry, "kind": kind, "batch": id}})
	})
	return id, err
}

// Remove queues removing the store's sample data. keepEdited keeps what
// the merchant changed (as their own data).
func (s *Service) Remove(ctx context.Context, keepEdited bool) (uuid.UUID, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return uuid.Nil, err
	}
	var id uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		b, err := liveBatch(ctx, tx)
		if err != nil {
			return err
		}
		switch {
		case b == nil:
			return ErrNone
		case b.Status == "removing":
			id = b.ID // already queued: idempotent
			return nil
		}
		id = b.ID
		if _, err := tx.Exec(ctx, `UPDATE seed_batches SET status = 'removing', version = version + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, RemoveArgs{Store: jobs.Store{ID: tx.StoreID()}, BatchID: id, KeepEdited: keepEdited}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "sample_data.remove_requested", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"batch": id, "keep_edited": keepEdited}})
	})
	return id, err
}

// SetShowInReports changes "Show sample data in reports" and re-applies it.
func (s *Service) SetShowInReports(ctx context.Context, show bool) error {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE store_settings SET sample_in_reports = $1`, show); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, ReportsArgs{Store: jobs.Store{ID: tx.StoreID()}}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "sample_data.reports_changed", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"show": show}})
	})
}

// HasSampleData backs the setup guide's "Remove sample data" item.
func (s *Service) HasSampleData(ctx context.Context, storeID uuid.UUID) (bool, error) {
	var live bool
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM seed_batches WHERE status IN ('seeding', 'ready', 'removing'))`).Scan(&live)
	})
	return live, err
}

// ---------- helpers ----------

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	sc, _ := tenancy.FromContext(ctx)
	return s.tdb.WithStore(ctx, sc.ID, fn)
}

// workCtx is the context sample work runs in: the store, a system actor
// with every permission, and the sample mark.
func (s *Service) workCtx(ctx context.Context, storeID uuid.UUID) (context.Context, tenancy.StoreContext, error) {
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, sc, err
	}
	eff := authz.Effective{StoreID: storeID, Kind: "system", ActorName: "Sample data", Permissions: authz.All()}
	ctx = audit.WithActor(authz.WithEffective(ctx, eff), audit.Actor{Type: "system", Name: "Sample data"})
	return samplectx.With(tenancy.NewContext(ctx, sc)), sc, nil
}

// record writes provenance rows for one resource type.
func record(ctx context.Context, tx db.TenantTx, batch uuid.UUID, typ string, list ...uuid.UUID) error {
	if len(list) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO seed_records (store_id, batch_id, resource_type, resource_id)
		SELECT $1, $2, $3, unnest($4::uuid[]) ON CONFLICT DO NOTHING`, tx.StoreID(), batch, typ, list)
	return err
}

func (s *Service) purgeStorefront(ctx context.Context, storeID uuid.UUID) {
	if s.rc == nil {
		return
	}
	if err := cache.ForStore(storeID).BumpEpoch(ctx, s.rc); err != nil {
		s.log.WarnContext(ctx, "sample data: storefront cache purge", slog.Any("error", err))
	}
}

func isUnique(err error) bool {
	var pg interface{ SQLState() string }
	return errors.As(err, &pg) && pg.SQLState() == "23505"
}

// SeedNow adds a batch inline (the developer seeder): no job, same work.
func (s *Service) SeedNow(ctx context.Context, storeID uuid.UUID, kind string, o Options) (uuid.UUID, error) {
	id := ids.New()
	o.Industry = IndustryOf(o.Industry)
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		if b, err := liveBatch(ctx, tx); err != nil {
			return err
		} else if b != nil {
			return ErrPresent
		}
		_, err := tx.Exec(ctx, `INSERT INTO seed_batches (store_id, id, kind, industry) VALUES ($1, $2, $3, $4)`, storeID, id, kind, o.Industry)
		return err
	}); err != nil {
		return uuid.Nil, err
	}
	if err := s.seed(ctx, storeID, id, kind, o); err != nil {
		s.fail(ctx, storeID, id, err)
		return id, err
	}
	return id, nil
}
