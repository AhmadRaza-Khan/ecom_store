package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/meili"
)

// Indexer keeps Meilisearch in step with the database (specs 25 §5).
type Indexer struct {
	m      *meili.Client
	prefix string
	tdb    *db.TenantDB
	jobs   *jobs.Client
	log    *slog.Logger
	// embedder: SEARCH_EMBEDDER ("" none).
	embedder string
}

func (ix *Indexer) idx(name string) string { return ix.prefix + name }

// settings per index: what's searched (in ranking order), filtered, sorted.
func indexSettings() map[string]meili.Settings {
	// "sort" first: a chosen sort (price, newest) orders strictly, as on
	// Sooquna; without one it's a no-op and relevance decides.
	rank := []string{"sort", "words", "typo", "proximity", "attribute", "exactness"}
	return map[string]meili.Settings{
		IdxProducts: {
			SearchableAttributes: []string{"t", "tags_n", "vendor_n", "type_n", "sku", "barcode", "desc", "kw"},
			FilterableAttributes: []string{"store_id", "published", "collection_ids", "vendor", "product_type", "tags", "category", "available",
				"price_min", "price_max", "opts", "mfs", "rv", "product_id", "family_id"},
			SortableAttributes: []string{"price_min", "price_max", "created_at", "published_at", "best_selling", "title"},
			// In-stock first and merchant boosts after relevance (§2).
			RankingRules: append(append([]string{}, rank...), "avail:desc", "boost:desc"),
		},
		IdxAdmProducts: {
			SearchableAttributes: []string{"t", "sku", "barcode", "vendor_n", "type_n", "tags_n"},
			FilterableAttributes: []string{"store_id", "status", "rv", "product_id"},
			SortableAttributes:   []string{"created_at", "title"},
			RankingRules:         rank,
		},
		IdxContent: {
			SearchableAttributes: []string{"t", "body", "kw"},
			FilterableAttributes: []string{"store_id", "kind", "rv"},
			RankingRules:         rank,
		},
		IdxOrders: {
			SearchableAttributes: []string{"name", "num", "customer", "email", "phone", "tracking", "sku"},
			FilterableAttributes: []string{"store_id", "location_ids", "rv"},
			SortableAttributes:   []string{"created_at"},
			RankingRules:         append(append([]string{}, rank...), "created_at:desc"),
		},
		IdxCustomers: {
			SearchableAttributes: []string{"n", "email", "phone"},
			FilterableAttributes: []string{"store_id", "rv"},
			RankingRules:         rank,
		},
	}
}

// Setup creates the indexes and applies their settings (worker start,
// `sooqunactl search setup`). Idempotent.
func (ix *Indexer) Setup(ctx context.Context) error {
	if ix.m == nil {
		return nil
	}
	for name, s := range indexSettings() {
		s.Pagination = &struct {
			MaxTotalHits int `json:"maxTotalHits"`
		}{MaxTotalHits: 5000}
		s.Faceting = &struct {
			MaxValuesPerFacet int `json:"maxValuesPerFacet"`
		}{MaxValuesPerFacet: 200}
		if err := ix.m.EnsureIndex(ctx, ix.idx(name), "id", s); err != nil {
			return fmt.Errorf("index %s: %w", name, err)
		}
	}
	// The storefront products' embedder (smart search). Applied without
	// waiting: Meilisearch embeds the documents in the background.
	if e := embedderFor(ix.embedder); e != nil {
		if _, err := ix.m.UpdateSettings(ctx, ix.idx(IdxProducts), meili.Settings{Embedders: map[string]meili.Embedder{"default": *e}}); err != nil {
			return fmt.Errorf("embedder: %w", err)
		}
	}
	return nil
}

// Products upserts (or removes) products; tx is the store's.
func (ix *Indexer) Products(ctx context.Context, tx db.TenantTx, ids []uuid.UUID, rv int64) (meili.Task, error) {
	syn, err := loadSynonyms(ctx, tx)
	if err != nil {
		return meili.Task{}, err
	}
	docs, gone, err := ix.buildProducts(ctx, tx, ids, syn, rv)
	if err != nil {
		return meili.Task{}, err
	}
	var last meili.Task
	if len(gone) > 0 {
		dead := make([]string, len(gone))
		for i, id := range gone {
			dead[i] = docID(tx.StoreID(), id)
		}
		for _, idx := range []string{IdxProducts, IdxAdmProducts} {
			if last, err = ix.m.DeleteDocuments(ctx, ix.idx(idx), dead); err != nil {
				return last, err
			}
		}
	}
	if len(docs) == 0 {
		return last, nil
	}
	// The storefront index holds only what's on sale online.
	var sf []productDoc
	var hidden []string
	for _, d := range docs {
		if d.Published {
			sf = append(sf, d)
		} else {
			hidden = append(hidden, d.ID)
		}
	}
	if len(hidden) > 0 {
		if _, err := ix.m.DeleteDocuments(ctx, ix.idx(IdxProducts), hidden); err != nil {
			return last, err
		}
	}
	if len(sf) > 0 {
		if _, err := ix.m.AddDocuments(ctx, ix.idx(IdxProducts), sf); err != nil {
			return last, err
		}
	}
	return ix.m.AddDocuments(ctx, ix.idx(IdxAdmProducts), docs)
}

func (ix *Indexer) Content(ctx context.Context, tx db.TenantTx, kind string, id uuid.UUID, rv int64) (meili.Task, error) {
	syn, err := loadSynonyms(ctx, tx)
	if err != nil {
		return meili.Task{}, err
	}
	d, err := ix.buildContent(ctx, tx, kind, id, syn, rv)
	if err != nil {
		return meili.Task{}, err
	}
	if d == nil {
		return ix.m.DeleteDocuments(ctx, ix.idx(IdxContent), []string{tx.StoreID().String() + "_" + kind + "_" + id.String()})
	}
	return ix.m.AddDocuments(ctx, ix.idx(IdxContent), []*contentDoc{d})
}

func (ix *Indexer) Order(ctx context.Context, tx db.TenantTx, id uuid.UUID, rv int64) (meili.Task, error) {
	d, err := ix.buildOrder(ctx, tx, id, rv)
	if err != nil {
		return meili.Task{}, err
	}
	if d == nil {
		return ix.m.DeleteDocuments(ctx, ix.idx(IdxOrders), []string{docID(tx.StoreID(), id)})
	}
	return ix.m.AddDocuments(ctx, ix.idx(IdxOrders), []*orderDoc{d})
}

func (ix *Indexer) Customer(ctx context.Context, tx db.TenantTx, id uuid.UUID, rv int64) (meili.Task, error) {
	d, err := ix.buildCustomer(ctx, tx, id, rv)
	if err != nil {
		return meili.Task{}, err
	}
	if d == nil {
		return ix.m.DeleteDocuments(ctx, ix.idx(IdxCustomers), []string{docID(tx.StoreID(), id)})
	}
	return ix.m.AddDocuments(ctx, ix.idx(IdxCustomers), []*customerDoc{d})
}

// ---------- full reindex ----------

const batch = 500

// ReindexStore rebuilds every document of a store with no gap: documents
// are written with a new reindex version, then the store's documents with
// any other version (deleted or unpublished meanwhile) are removed.
func (ix *Indexer) ReindexStore(ctx context.Context, storeID uuid.UUID) (int, error) {
	if ix.m == nil {
		return 0, nil
	}
	rv := time.Now().UnixNano()
	n := 0
	var last meili.Task
	err := ix.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		type src struct {
			sql string
			fn  func(ids []uuid.UUID) (meili.Task, error)
		}
		sources := []src{
			{`SELECT id FROM products WHERE deleted_at IS NULL ORDER BY id`, func(ids []uuid.UUID) (meili.Task, error) { return ix.Products(ctx, tx, ids, rv) }},
			{`SELECT id FROM orders ORDER BY id`, func(ids []uuid.UUID) (meili.Task, error) {
				var docs []*orderDoc
				for _, id := range ids {
					d, err := ix.buildOrder(ctx, tx, id, rv)
					if err != nil {
						return meili.Task{}, err
					}
					if d != nil {
						docs = append(docs, d)
					}
				}
				if len(docs) == 0 {
					return meili.Task{}, nil
				}
				return ix.m.AddDocuments(ctx, ix.idx(IdxOrders), docs)
			}},
			{`SELECT id FROM customers WHERE deleted_at IS NULL ORDER BY id`, func(ids []uuid.UUID) (meili.Task, error) {
				var docs []*customerDoc
				for _, id := range ids {
					d, err := ix.buildCustomer(ctx, tx, id, rv)
					if err != nil {
						return meili.Task{}, err
					}
					if d != nil {
						docs = append(docs, d)
					}
				}
				if len(docs) == 0 {
					return meili.Task{}, nil
				}
				return ix.m.AddDocuments(ctx, ix.idx(IdxCustomers), docs)
			}},
		}
		for _, s := range sources {
			rows, err := tx.Query(ctx, s.sql)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil {
				return err
			}
			for i := 0; i < len(ids); i += batch {
				t, err := s.fn(ids[i:min(i+batch, len(ids))])
				if err != nil {
					return err
				}
				if t.ID() != 0 {
					last = t
				}
			}
			n += len(ids)
		}
		syn, err := loadSynonyms(ctx, tx)
		if err != nil {
			return err
		}
		var docs []*contentDoc
		for _, k := range []struct{ kind, sql string }{{"collection", `SELECT id FROM collections`}, {"page", `SELECT id FROM pages WHERE deleted_at IS NULL`},
			{"article", `SELECT id FROM articles`}} {
			rows, err := tx.Query(ctx, k.sql)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil {
				return err
			}
			for _, id := range ids {
				d, err := ix.buildContent(ctx, tx, k.kind, id, syn, rv)
				if err != nil {
					return err
				}
				if d != nil {
					docs = append(docs, d)
				}
			}
		}
		if len(docs) > 0 {
			t, err := ix.m.AddDocuments(ctx, ix.idx(IdxContent), docs)
			if err != nil {
				return err
			}
			last = t
		}
		n += len(docs)
		return nil
	})
	if err != nil {
		return n, err
	}
	if last.ID() != 0 {
		if err := ix.m.Wait(ctx, last, 10*time.Minute); err != nil {
			return n, err
		}
	}
	// Anything older than this rebuild is gone from the database (newer
	// writes, from jobs that ran meanwhile, are kept).
	stale := fmt.Sprintf("store_id = %s AND rv < %d", meili.Quote(storeID.String()), rv)
	for name := range indexSettings() {
		t, err := ix.m.DeleteByFilter(ctx, ix.idx(name), stale)
		if err != nil {
			return n, err
		}
		last = t
	}
	return n, ix.m.Wait(ctx, last, 10*time.Minute)
}

// DropStore removes a store's documents (store closed / erased).
func (ix *Indexer) DropStore(ctx context.Context, storeID uuid.UUID) error {
	for name := range indexSettings() {
		if _, err := ix.m.DeleteByFilter(ctx, ix.idx(name), "store_id = "+meili.Quote(storeID.String())); err != nil {
			return err
		}
	}
	return nil
}

// ---------- jobs ----------

// IndexArgs indexes one entity a couple of seconds after it changed
// (debounce, §5). Indexing is idempotent, so duplicates only cost a
// rewrite; River's unique jobs would also block re-queuing while one runs,
// losing a change made mid-indexing.
type IndexArgs struct {
	jobs.Store
	Entity string    `json:"entity"` // product | collection | collection_products | page | article | blog | order | customer | inventory_item | store
	ID     uuid.UUID `json:"id"`
}

func (IndexArgs) Kind() string { return "search.index" }

func (IndexArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 10, Queue: river.QueueDefault}
}

// Enqueue schedules indexing in the caller's transaction.
func (ix *Indexer) Enqueue(ctx context.Context, tx db.TenantTx, kind string, id uuid.UUID) error {
	_, err := jobs.InsertForStore(ctx, ix.jobs, tx, IndexArgs{Store: jobs.Store{ID: tx.StoreID()}, Entity: kind, ID: id},
		&river.InsertOpts{ScheduledAt: time.Now().Add(2 * time.Second)})
	return err
}

// Subscribe maps domain events to indexing jobs (worker).
func (ix *Indexer) Subscribe(bus *outbox.Bus) {
	if ix.m == nil {
		return
	}
	route := map[string]string{"product": "product", "collection": "collection", "page": "page", "article": "article", "blog": "blog",
		"order": "order", "customer": "customer", "inventory_level": "inventory_item", "inventory_item": "inventory_item"}
	for prefix, kind := range route {
		bus.Subscribe("search.index."+prefix, prefix+".*", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
			id, err := uuid.Parse(e.Resource.ID)
			if err != nil {
				return nil //nolint:nilerr // events without an entity id (bulk) are reindexed by the store job
			}
			if kind == "collection" {
				if err := ix.Enqueue(ctx, tx, "collection_products", id); err != nil {
					return err
				}
			}
			return ix.Enqueue(ctx, tx, kind, id)
		})
	}
	// Synonym changes re-expand every document of the store.
	bus.Subscribe("search.index.synonyms", "search.synonyms_updated", func(ctx context.Context, tx db.TenantTx, _ outbox.Event) error {
		_, err := jobs.InsertForStore(ctx, ix.jobs, tx, ReindexArgs{Store: jobs.Store{ID: tx.StoreID()}}, nil)
		return err
	})
}

// Work indexes one entity (registered with jobs.AddStoreWorker).
func (ix *Indexer) Work(ctx context.Context, tx db.TenantTx, job *river.Job[IndexArgs]) error {
	a := job.Args
	rv := time.Now().UnixNano()
	var err error
	switch a.Entity {
	case "product":
		_, err = ix.Products(ctx, tx, []uuid.UUID{a.ID}, rv)
	case "collection", "page", "article":
		_, err = ix.Content(ctx, tx, a.Entity, a.ID, rv)
	case "collection_products":
		rows, qerr := tx.Query(ctx, `SELECT product_id FROM collection_products WHERE collection_id = $1`, a.ID)
		if qerr != nil {
			return qerr
		}
		ids, cerr := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if cerr != nil {
			return cerr
		}
		for i := 0; i < len(ids) && err == nil; i += batch {
			_, err = ix.Products(ctx, tx, ids[i:min(i+batch, len(ids))], rv)
		}
	case "blog": // its posts' URLs include the blog handle
		rows, qerr := tx.Query(ctx, `SELECT id FROM articles WHERE blog_id = $1`, a.ID)
		if qerr != nil {
			return qerr
		}
		ids, cerr := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if cerr != nil {
			return cerr
		}
		for _, id := range ids {
			if _, err = ix.Content(ctx, tx, "article", id, rv); err != nil {
				break
			}
		}
	case "order":
		_, err = ix.Order(ctx, tx, a.ID, rv)
	case "customer":
		_, err = ix.Customer(ctx, tx, a.ID, rv)
	case "inventory_item": // availability of the product it belongs to
		var pid uuid.UUID
		qerr := tx.QueryRow(ctx, `SELECT v.product_id FROM inventory_items i JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
			WHERE i.id = $1`, a.ID).Scan(&pid)
		if errors.Is(qerr, pgx.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return qerr
		}
		_, err = ix.Products(ctx, tx, []uuid.UUID{pid}, rv)
	}
	return err
}

// ReindexArgs rebuilds a store's documents (admin "Rebuild index",
// synonym changes, sooqunactl).
type ReindexArgs struct {
	jobs.Store
}

func (ReindexArgs) Kind() string { return "search.reindex" }

func (ReindexArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 5}
}

type ReindexWorker struct {
	river.WorkerDefaults[ReindexArgs]
	Index *Indexer
}

func (w *ReindexWorker) Timeout(*river.Job[ReindexArgs]) time.Duration { return time.Hour }

func (w *ReindexWorker) Work(ctx context.Context, job *river.Job[ReindexArgs]) error {
	n, err := w.Index.ReindexStore(ctx, job.Args.StoreID())
	w.Index.log.InfoContext(ctx, "search reindex", "store_id", job.Args.StoreID(), "documents", n, "error", err)
	return err
}

// DriftArgs: the nightly check that sampled documents match the database
// (§5); stores that drifted are reindexed.
type DriftArgs struct{}

func (DriftArgs) Kind() string { return "search.drift_check" }

func DriftJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return DriftArgs{}, nil }, &river.PeriodicJobOpts{})
}

type DriftWorker struct {
	river.WorkerDefaults[DriftArgs]
	Index *Indexer
	Pool  *pgxpool.Pool // sooquna_platform: lists stores
}

func (w *DriftWorker) Timeout(*river.Job[DriftArgs]) time.Duration { return time.Hour }

func (w *DriftWorker) Work(ctx context.Context, _ *river.Job[DriftArgs]) error {
	if w.Index.m == nil {
		return nil
	}
	rows, err := w.Pool.Query(ctx, `SELECT id FROM stores WHERE status NOT IN ('closed', 'provisioning')`)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, sid := range stores {
		drifted, err := w.Index.Drifted(ctx, sid, 50)
		if err != nil {
			w.Index.log.WarnContext(ctx, "search drift check", "store_id", sid, "error", err)
			continue
		}
		if drifted {
			if err := w.Index.tdb.WithStore(ctx, sid, func(tx db.TenantTx) error {
				_, err := jobs.InsertForStore(ctx, w.Index.jobs, tx, ReindexArgs{Store: jobs.Store{ID: sid}}, nil)
				return err
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// Drifted compares a sample of the store's products with their documents.
func (ix *Indexer) Drifted(ctx context.Context, storeID uuid.UUID, sample int) (bool, error) {
	type row struct {
		ID      uuid.UUID
		Updated int64
	}
	var want []row
	err := ix.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id, extract(epoch FROM updated_at)::bigint FROM products WHERE deleted_at IS NULL
			ORDER BY random() LIMIT $1`, sample)
		if err != nil {
			return err
		}
		want, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
			var x row
			return x, r.Scan(&x.ID, &x.Updated)
		})
		return err
	})
	if err != nil || len(want) == 0 {
		return false, err
	}
	ids := make([]string, len(want))
	for i, w := range want {
		ids[i] = meili.Quote(w.ID.String())
	}
	var got []struct {
		ProductID string `json:"product_id"`
		UpdatedAt int64  `json:"updated_at"`
	}
	filter := fmt.Sprintf("store_id = %s AND product_id IN [%s]", meili.Quote(storeID.String()), joinComma(ids))
	if err := ix.m.GetDocuments(ctx, ix.idx(IdxAdmProducts), filter, []string{"product_id", "updated_at"}, sample, &got); err != nil {
		return false, err
	}
	have := map[string]int64{}
	for _, g := range got {
		have[g.ProductID] = g.UpdatedAt
	}
	for _, w := range want {
		if have[w.ID.String()] != w.Updated {
			return true, nil
		}
	}
	return false, nil
}

func joinComma(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += ", "
		}
		out += x
	}
	return out
}

// Workers registers the search jobs (worker).
func (s *Service) Workers(workers *river.Workers, platform *pgxpool.Pool) {
	jobs.AddStoreWorker(workers, s.tdb, func(ctx context.Context, tx db.TenantTx, job *river.Job[IndexArgs]) error {
		if !s.Enabled() {
			return nil
		}
		return s.ix.Work(ctx, tx, job)
	})
	river.AddWorker(workers, &ReindexWorker{Index: s.ix})
	river.AddWorker(workers, &DriftWorker{Index: s.ix, Pool: platform})
}

// embedderFor is the products' embedder for a SEARCH_EMBEDDER value.
func embedderFor(kind string) *meili.Embedder {
	if kind == "huggingface" {
		// Multilingual (Arabic and English share one space), small enough for CPU.
		return &meili.Embedder{Source: "huggingFace", Model: "sentence-transformers/paraphrase-multilingual-MiniLM-L12-v2",
			DocumentTemplate: "{{doc.t}}. {{doc.product_type}} {{doc.vendor}}. {{doc.tags | join: \", \"}}. {{doc.desc | truncatewords: 40}}"}
	}
	return nil
}
