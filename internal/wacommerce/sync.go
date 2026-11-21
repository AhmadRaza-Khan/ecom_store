package wacommerce

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/sooquna/sooquna/internal/marketing"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// batchSize: requests per items_batch call (Meta allows up to 5,000).
const batchSize = 1000

// SyncArgs syncs one store's catalog.
type SyncArgs struct {
	jobs.Store
}

func (SyncArgs) Kind() string { return "wacommerce.sync" }

// One sync per store at a time (River needs "running" in the set): a
// change made while one runs is caught by the next, within the hour.
func (SyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 5, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled, rivertype.JobStateRetryable}}}
}

type SyncWorker struct {
	river.WorkerDefaults[SyncArgs]
	WACommerce *Service
}

func (w *SyncWorker) Work(ctx context.Context, j *river.Job[SyncArgs]) error {
	return w.WACommerce.Sync(ctx, j.Args.ID)
}

// metaItem is one catalog item in Meta's batch API (PRODUCT_ITEM).
func metaItem(it marketing.FeedItem) map[string]any {
	avail := map[string]string{"in_stock": "in stock", "out_of_stock": "out of stock", "backorder": "available for order", "preorder": "preorder"}[it.Availability]
	if avail == "" {
		avail = "in stock"
	}
	d := map[string]any{"id": it.ID, "title": it.Title, "description": it.Description, "availability": avail, "condition": "new",
		"price": it.Price, "link": it.Link, "image_link": it.Image, "brand": it.Brand, "item_group_id": it.GroupID}
	if it.SalePrice != "" {
		d["sale_price"] = it.SalePrice
	}
	if len(it.Images) > 0 {
		d["additional_image_link"] = strings.Join(it.Images, ",")
	}
	for k, v := range map[string]string{"gtin": it.GTIN, "mpn": it.MPN, "color": it.Color, "size": it.Size, "google_product_category": it.Category} {
		if v != "" {
			d[k] = v
		}
	}
	return d
}

// Sync sends Meta what changed since the last sync: new and changed items,
// and deletes for items no longer for sale.
func (s *Service) Sync(ctx context.Context, storeID uuid.UUID) error {
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return err
	}
	ctx = tenancy.NewContext(ctx, sc)
	var st Settings
	var requests []map[string]any
	upserts := map[string][]byte{}
	total := 0
	skip := false
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		if st, err = loadSettings(ctx, tx); errors.Is(err, ErrNoCatalog) {
			skip = true
			return nil
		} else if err != nil {
			return err
		}
		if on, err := s.on(ctx, tx); err != nil || !on {
			skip = err == nil
			return err
		}
		items, err := s.items.CatalogItems(ctx, tx, st.Locale)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT retailer_id, hash FROM whatsapp_catalog_items`)
		if err != nil {
			return err
		}
		have := map[string][]byte{}
		for rows.Next() {
			var id string
			var h []byte
			if err := rows.Scan(&id, &h); err != nil {
				rows.Close()
				return err
			}
			have[id] = h
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		total = len(items)
		seen := map[string]bool{}
		for _, it := range items {
			if it.Price == "" || it.Image == "" { // Meta refuses items without these
				total--
				continue
			}
			seen[it.ID] = true
			d := metaItem(it)
			raw, _ := json.Marshal(d)
			h := sha256.Sum256(raw)
			if old, ok := have[it.ID]; ok && string(old) == string(h[:]) {
				continue
			}
			upserts[it.ID] = h[:]
			requests = append(requests, map[string]any{"method": "UPDATE", "data": d})
		}
		for id := range have {
			if !seen[id] {
				requests = append(requests, map[string]any{"method": "DELETE", "data": map[string]any{"id": id}})
			}
		}
		return nil
	})
	if err != nil || skip {
		return err
	}
	for i := 0; i < len(requests); i += batchSize {
		part := requests[i:min(i+batchSize, len(requests))]
		body := map[string]any{"item_type": "PRODUCT_ITEM", "allow_upsert": true, "requests": part}
		var res struct {
			Handles []string `json:"handles"`
		}
		if err := s.wa.WhatsAppGraph(ctx, storeID, http.MethodPost, "/"+st.CatalogID+"/items_batch", body, &res); err != nil {
			s.failed(ctx, storeID, err)
			if errors.Is(err, notify.ErrWhatsAppPermanent) {
				return nil // the merchant fixes it; retrying won't help
			}
			return err
		}
		// What this batch sent is now in the catalog.
		if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
			for _, r := range part {
				id := r["data"].(map[string]any)["id"].(string)
				if r["method"] == "DELETE" {
					if _, err := tx.Exec(ctx, `DELETE FROM whatsapp_catalog_items WHERE retailer_id = $1`, id); err != nil {
						return err
					}
					continue
				}
				if _, err := tx.Exec(ctx, `INSERT INTO whatsapp_catalog_items (store_id, retailer_id, hash) VALUES ($1, $2, $3)
					ON CONFLICT (store_id, retailer_id) DO UPDATE SET hash = $3, synced_at = now()`, storeID, id, upserts[id]); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE whatsapp_catalogs SET status = 'synced', last_error = '', items = $1, last_synced_at = now()`, total)
		return err
	})
}

func (s *Service) failed(ctx context.Context, storeID uuid.UUID, cause error) {
	msg := lastLine(cause)
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE whatsapp_catalogs SET status = 'error', last_error = $1`, msg)
		return err
	}); err != nil {
		s.log.WarnContext(ctx, "whatsapp catalog status", "error", err)
	}
}

// ---------- hourly ----------

// SweepArgs queues the hourly sync of every connected catalog.
type SweepArgs struct{}

func (SweepArgs) Kind() string { return "wacommerce.sweep" }

func SweepJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil }, nil)
}

type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Pool       *pgxpool.Pool // platform role: across stores
	WACommerce *Service
}

func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT store_id FROM whatsapp_catalogs WHERE last_synced_at IS NULL OR last_synced_at < now() - interval '50 minutes'`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := w.WACommerce.jobs.Insert(ctx, SyncArgs{Store: jobs.Store{ID: id}}, nil); err != nil {
			return err
		}
	}
	return nil
}
