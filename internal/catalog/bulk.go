package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/shell"
)

// BulkInput applies one action to the selected products, or to every product
// matching Filter when IDs is empty ("select all N matching").
type BulkInput struct {
	// add_tags, remove_tags, set_status, publish, unpublish, delete,
	// add_to_collections, remove_from_collections (manual collections)
	Action        string      `json:"action"`
	IDs           []uuid.UUID `json:"ids"`
	Filter        *BulkFilter `json:"filter,omitempty"`
	Tags          []string    `json:"tags,omitempty"`
	Status        string      `json:"status,omitempty"`
	CollectionIDs []uuid.UUID `json:"collection_ids,omitempty"`
}

// BulkFilter mirrors the index query parameters.
type BulkFilter struct {
	Status       []string   `json:"status,omitempty"`
	Vendor       string     `json:"vendor,omitempty"`
	ProductType  string     `json:"product_type,omitempty"`
	Tag          string     `json:"tag,omitempty"`
	CollectionID *uuid.UUID `json:"collection_id,omitempty"`
	Query        string     `json:"q,omitempty"`
}

func (f *BulkFilter) toFilter() ProductFilter {
	if f == nil {
		return ProductFilter{}
	}
	return ProductFilter{Status: f.Status, Vendor: f.Vendor, ProductType: f.ProductType, Tag: f.Tag, CollectionID: f.CollectionID, Query: f.Query}
}

type BulkResult struct {
	Updated int        `json:"updated,omitempty"`
	JobID   *uuid.UUID `json:"job_id,omitempty"` // set when the action runs in the background
}

// BulkArgs runs a large bulk action (specs 07 §6).
type BulkArgs struct {
	jobs.Store
	JobID uuid.UUID   `json:"job_id"`
	Input BulkInput   `json:"input"`
	Actor audit.Actor `json:"actor"`
}

func (BulkArgs) Kind() string { return "catalog.bulk" }
func (BulkArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3}
}

func (in *BulkInput) validate() error {
	switch in.Action {
	case "add_tags", "remove_tags":
		tags, err := normalizeTags(in.Tags)
		if err != nil {
			return err
		}
		if len(tags) == 0 {
			return errs.Invalid("tags_required", "Enter at least one tag.")
		}
		in.Tags = tags
	case "set_status":
		switch in.Status {
		case "active", "draft", "archived", "unlisted":
		default:
			return errs.Invalid("invalid_status", "Status must be active, draft, archived or unlisted.")
		}
	case "add_to_collections", "remove_from_collections":
		if len(in.CollectionIDs) == 0 || len(in.CollectionIDs) > 50 {
			return errs.Invalid("collections_required", "Choose 1 to 50 collections.")
		}
	case "publish", "unpublish", "delete":
	default:
		return errs.Invalid("invalid_action", "Unknown bulk action.")
	}
	if len(in.IDs) == 0 && in.Filter == nil {
		return errs.Invalid("selection_required", "Select products or a filter.")
	}
	if len(in.IDs) > 10000 {
		return errs.Invalid("too_many", "Select at most 10,000 products, or use a filter.")
	}
	return nil
}

func (s *Service) Bulk(ctx context.Context, in BulkInput) (BulkResult, error) {
	perm := authz.ProductsEdit
	if in.Action == "delete" {
		perm = authz.ProductsDelete
	}
	if err := authz.Require(ctx, perm); err != nil {
		return BulkResult{}, err
	}
	if err := in.validate(); err != nil {
		return BulkResult{}, err
	}
	if len(in.IDs) > 0 && len(in.IDs) <= SyncBulkLimit {
		var n int
		err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
			var err error
			n, err = s.applyBulk(ctx, tx, q, in, in.IDs)
			return err
		})
		return BulkResult{Updated: n}, err
	}
	// Background: count the selection now for the progress bar.
	total := len(in.IDs)
	var jobID uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		if total == 0 {
			where, args := filterSQL(in.Filter.toFilter())
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM products p WHERE "+where, args...).Scan(&total); err != nil {
				return err
			}
		}
		var err error
		if jobID, err = shell.StartJob(ctx, tx, "products."+in.Action, total, in); err != nil {
			return err
		}
		if _, err = jobs.InsertForStore(ctx, s.jobs, tx, BulkArgs{Store: jobs.Store{ID: tx.StoreID()}, JobID: jobID, Input: in,
			Actor: audit.ActorFrom(ctx)}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "product.bulk_started", ResourceType: "bulk_job", ResourceID: jobID.String(),
			Metadata: map[string]any{"action": in.Action, "total": total, "filter": in.Filter != nil}})
	})
	return BulkResult{JobID: &jobID}, err
}

// applyBulk changes ids in tx and emits one event per product.
func (s *Service) applyBulk(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, in BulkInput, ids []uuid.UUID) (int, error) {
	var n int64
	var err error
	switch in.Action {
	case "add_tags":
		err = q.AddTags(ctx, catalogdb.AddTagsParams{StoreID: tx.StoreID(), Ids: ids, Tags: in.Tags})
		n = int64(len(ids))
		if err == nil {
			for _, id := range ids {
				_ = q.TouchProduct(ctx, id)
			}
		}
	case "remove_tags":
		err = q.RemoveTags(ctx, catalogdb.RemoveTagsParams{Ids: ids, Tags: in.Tags})
		n = int64(len(ids))
		if err == nil {
			for _, id := range ids {
				_ = q.TouchProduct(ctx, id)
			}
		}
	case "set_status":
		n, err = q.SetProductStatus(ctx, catalogdb.SetProductStatusParams{Status: catalogdb.ProductStatus(in.Status), Ids: ids})
		if err == nil && (in.Status == "draft" || in.Status == "archived") {
			err = s.setPublished(ctx, tx, q, ids, false)
		}
	case "publish", "unpublish":
		err = s.setPublished(ctx, tx, q, ids, in.Action == "publish")
		n = int64(len(ids))
	case "add_to_collections", "remove_from_collections":
		for _, cid := range in.CollectionIDs {
			if _, err := s.manualCollection(ctx, q, cid); err != nil {
				return 0, err
			}
			if in.Action == "add_to_collections" {
				err = q.AddCollectionProducts(ctx, catalogdb.AddCollectionProductsParams{StoreID: tx.StoreID(), CollectionID: cid, Ids: ids})
			} else {
				err = q.RemoveCollectionProducts(ctx, catalogdb.RemoveCollectionProductsParams{CollectionID: cid, Ids: ids})
			}
			if err == nil {
				err = q.RefreshCollectionCount(ctx, cid)
			}
			if err == nil {
				err = s.events.Emit(ctx, tx, "collection.updated", outbox.Resource{Type: resourceCollect, ID: cid.String()}, nil)
			}
			if err != nil {
				return 0, err
			}
		}
		n = int64(len(ids))
	case "delete":
		for _, id := range ids {
			if e := s.deleteOne(ctx, tx, q, id); e != nil && !errors.Is(e, ErrNotFound) {
				return 0, e
			} else if e == nil {
				n++
			}
		}
		return int(n), nil
	}
	if err != nil {
		return 0, err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "product.bulk_" + in.Action, ResourceType: resourceProduct, ResourceID: "bulk",
		Metadata: map[string]any{"count": len(ids), "tags": in.Tags, "status": in.Status, "collection_ids": in.CollectionIDs}}); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := s.events.Emit(ctx, tx, "product.updated", outbox.Resource{Type: resourceProduct, ID: id.String()}, nil); err != nil {
			return 0, err
		}
	}
	return int(n), nil
}

func (s *Service) setPublished(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, ids []uuid.UUID, publish bool) error {
	var at *time.Time
	if publish {
		now := time.Now().UTC()
		at = &now
	}
	// Drafts and archived products can't be published.
	if publish {
		var eligible []uuid.UUID
		rows, err := tx.Query(ctx, `SELECT id FROM products WHERE id = ANY($1) AND deleted_at IS NULL AND status IN ('active', 'unlisted')`, ids)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			eligible = append(eligible, id)
		}
		rows.Close()
		ids = eligible
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := q.SetProductPublished(ctx, catalogdb.SetProductPublishedParams{PublishedAt: at, Ids: ids}); err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.setChannel(ctx, tx, q, id, publish); err != nil {
			return err
		}
	}
	return nil
}

// BulkWorker processes a background bulk action in chunks with progress.
type BulkWorker struct {
	river.WorkerDefaults[BulkArgs]
	Catalog *Service
	Runner  shell.Runner
}

func (w *BulkWorker) Timeout(*river.Job[BulkArgs]) time.Duration { return 30 * time.Minute }

const bulkChunk = 100

func (w *BulkWorker) Work(ctx context.Context, job *river.Job[BulkArgs]) error {
	s, a := w.Catalog, job.Args
	ctx = audit.WithActor(ctx, a.Actor)
	if err := w.Runner.Begin(ctx, a.ID, a.JobID); err != nil {
		if errors.Is(err, shell.ErrCancelled) {
			return nil
		}
		return err
	}
	ids := a.Input.IDs
	if len(ids) == 0 {
		var err error
		if ids, err = s.matchingIDs(ctx, a.ID, a.Input.Filter.toFilter()); err != nil {
			return w.Runner.Finish(ctx, a.ID, a.JobID, nil, err)
		}
	}
	done, updated := 0, 0
	for start := 0; start < len(ids); start += bulkChunk {
		chunk := ids[start:min(start+bulkChunk, len(ids))]
		err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
			n, err := s.applyBulk(ctx, tx, catalogdb.New(tx), a.Input, chunk)
			updated += n
			return err
		})
		if err != nil {
			return w.Runner.Finish(ctx, a.ID, a.JobID, map[string]any{"updated": updated}, fmt.Errorf("after %d products: %w", done, err))
		}
		done += len(chunk)
		if err := w.Runner.Progress(ctx, a.ID, a.JobID, done); errors.Is(err, shell.ErrCancelled) {
			return nil
		} else if err != nil {
			return err
		}
	}
	return w.Runner.Finish(ctx, a.ID, a.JobID, map[string]any{"updated": updated}, nil)
}

// filterSQL builds the WHERE clause (over "p") for a bulk filter.
func filterSQL(f ProductFilter) (string, []any) {
	where, args := "p.deleted_at IS NULL", []any{}
	add := func(cond string, v any) { args = append(args, v); where += fmt.Sprintf(" AND "+cond, len(args)) }
	if len(f.Status) > 0 {
		add("p.status::text = ANY($%d::text[])", f.Status)
	}
	if f.Vendor != "" {
		add("p.vendor = $%d", f.Vendor)
	}
	if f.ProductType != "" {
		add("p.product_type = $%d", f.ProductType)
	}
	if f.Tag != "" {
		add("EXISTS (SELECT 1 FROM product_tags t WHERE t.store_id = p.store_id AND t.product_id = p.id AND lower(t.tag) = lower($%d))", f.Tag)
	}
	if f.CollectionID != nil {
		add("EXISTS (SELECT 1 FROM collection_products cp WHERE cp.store_id = p.store_id AND cp.product_id = p.id AND cp.collection_id = $%d)", *f.CollectionID)
	}
	if f.Query != "" {
		add("lower(p.title) LIKE $%d", "%"+escapeLike(strings.ToLower(f.Query))+"%")
	}
	if len(f.IDs) > 0 {
		add("p.id = ANY($%d::uuid[])", f.IDs)
	}
	if f.UpdatedMin != nil {
		add("p.updated_at >= $%d", *f.UpdatedMin)
	}
	return where, args
}

// CountProducts counts the products a list filter selects.
func (s *Service) CountProducts(ctx context.Context, f ProductFilter) (int64, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return 0, err
	}
	var n int64
	err := s.inStore(ctx, func(tx db.TenantTx, _ *catalogdb.Queries) error {
		where, args := filterSQL(f)
		return tx.QueryRow(ctx, "SELECT count(*) FROM products p WHERE "+where, args...).Scan(&n) // nosemgrep: sql-string-concat -- filterSQL: fixed conditions, $n values
	})
	return n, err
}

// matchingIDs lists the products a filter selects (worker side).
func (s *Service) matchingIDs(ctx context.Context, storeID uuid.UUID, f ProductFilter) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		where, args := filterSQL(f)
		rows, err := tx.Query(ctx, "SELECT p.id FROM products p WHERE "+where+" ORDER BY p.id", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}
