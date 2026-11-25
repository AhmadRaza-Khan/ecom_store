package catalog

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/storelinks"
)

var ErrCollectionNotFound = errs.NotFound("collection_not_found", "Collection not found.")

type CollectionInput struct {
	Kind           string      `json:"kind"` // manual | smart (create only)
	Title          string      `json:"title"`
	Handle         string      `json:"handle"`
	BodyHTML       string      `json:"body_html"`
	ImageAssetID   *uuid.UUID  `json:"image_asset_id"`
	SortOrder      string      `json:"sort_order"`
	Rules          []Rule      `json:"rules"`
	Disjunctive    bool        `json:"disjunctive"`
	TemplateSuffix string      `json:"template_suffix"`
	SEOTitle       string      `json:"seo_title"`
	SEODescription string      `json:"seo_description"`
	Published      *bool       `json:"published"`
	ProductIDs     []uuid.UUID `json:"product_ids"` // manual, create only
	Version        int32       `json:"version"`
	// ImageURL fetches the image from a URL (in the background) and sets
	// image_asset_id; the two are alternatives.
	ImageURL   string           `json:"image_url,omitempty"`
	Metafields []MetafieldInput `json:"metafields,omitempty"`
}

// imageFromURL sets in.ImageAssetID from in.ImageURL, inside the transaction.
func (s *Service) imageFromURL(ctx context.Context, tx db.TenantTx, in *CollectionInput) error {
	u := strings.TrimSpace(in.ImageURL)
	if u == "" {
		return nil
	}
	if in.ImageAssetID != nil {
		return fieldErr("image_url", "invalid", "Give image_url or image_asset_id, not both.")
	}
	a, err := s.media.ImportURLTx(ctx, tx, u, "library")
	if err != nil {
		return fieldErr("image_url", "invalid", errs.As(err).Message)
	}
	in.ImageAssetID = &a.ID
	return nil
}

type Collection struct {
	ID             uuid.UUID  `json:"id"`
	Kind           string     `json:"kind"`
	Title          string     `json:"title"`
	Handle         string     `json:"handle"`
	BodyHTML       string     `json:"body_html"`
	ImageAssetID   *uuid.UUID `json:"image_asset_id"`
	ImageURL       string     `json:"image_url,omitempty"`
	SortOrder      string     `json:"sort_order"`
	Rules          []Rule     `json:"rules"`
	Disjunctive    bool       `json:"disjunctive"`
	TemplateSuffix string     `json:"template_suffix"`
	SEOTitle       string     `json:"seo_title"`
	SEODescription string     `json:"seo_description"`
	Published      bool       `json:"published"`
	PublishedAt    *time.Time `json:"published_at"`
	ProductsCount  int32      `json:"products_count"`
	UpdatedAt      time.Time  `json:"updated_at"`
	Version        int32      `json:"version"`
}

var sortOrders = map[string]bool{"manual": true, "best_selling": true, "title_asc": true, "title_desc": true, "price_asc": true,
	"price_desc": true, "created_desc": true, "created_asc": true}

func collectionView(c catalogdb.Collection) Collection {
	out := Collection{ID: c.ID, Kind: string(c.Kind), Title: c.Title, Handle: c.Handle, BodyHTML: c.BodyHtml, ImageAssetID: c.ImageAssetID,
		SortOrder: string(c.SortOrder), Rules: []Rule{}, Disjunctive: c.Disjunctive, TemplateSuffix: c.TemplateSuffix,
		SEOTitle: c.SeoTitle, SEODescription: c.SeoDescription, Published: c.PublishedAt != nil, PublishedAt: c.PublishedAt,
		ProductsCount: c.ProductsCount, UpdatedAt: c.UpdatedAt, Version: c.Version}
	_ = json.Unmarshal(c.Rules, &out.Rules)
	return out
}

func (s *Service) normalizeCollection(ctx context.Context, in *CollectionInput, kind catalogdb.CollectionKind) error {
	in.Title = clean(in.Title, 255)
	if in.Title == "" {
		return fieldErr("title", "required", "Enter a title.")
	}
	in.Handle = strings.ToLower(strings.TrimSpace(in.Handle))
	if in.Handle == "" {
		in.Handle = cmpOr(store.Slugify(in.Title), "collection")
	}
	if !handleRe.MatchString(in.Handle) {
		return fieldErr("handle", "invalid", "Use lowercase letters, numbers and hyphens.")
	}
	if len(in.BodyHTML) > MaxBodyHTML {
		return fieldErr("body_html", "too_long", "The description is too long.")
	}
	in.BodyHTML = SanitizeHTML(in.BodyHTML)
	in.SEOTitle, in.SEODescription = clean(in.SEOTitle, maxSEOTitle), clean(in.SEODescription, maxSEODescription)
	if in.TemplateSuffix != "" && !regexp1.MatchString(in.TemplateSuffix) {
		return fieldErr("template_suffix", "invalid", "Template names use lowercase letters, numbers, - and _.")
	}
	if in.SortOrder == "" {
		in.SortOrder = map[catalogdb.CollectionKind]string{catalogdb.CollectionKindManual: "manual", catalogdb.CollectionKindSmart: "created_desc"}[kind]
	}
	if !sortOrders[in.SortOrder] {
		return fieldErr("sort_order", "invalid", "Unknown sort order.")
	}
	if kind == catalogdb.CollectionKindSmart {
		if _, _, err := CompileRules(in.Rules, in.Disjunctive, current(ctx).Currency, nil); err != nil {
			return fieldErr("rules", "invalid", capitalize(err.Error())+".")
		}
	} else if len(in.Rules) > 0 {
		return fieldErr("rules", "manual", "Manual collections have no conditions.")
	}
	return nil
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func collectionPublished(cur *time.Time, want *bool) *time.Time {
	if want == nil {
		return cur
	}
	if !*want {
		return nil
	}
	if cur != nil {
		return cur
	}
	now := time.Now().UTC()
	return &now
}

func (s *Service) CreateCollection(ctx context.Context, in CollectionInput) (Collection, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return Collection{}, err
	}
	kind := catalogdb.CollectionKind(cmpOr(in.Kind, "manual"))
	if kind != catalogdb.CollectionKindManual && kind != catalogdb.CollectionKindSmart {
		return Collection{}, fieldErr("kind", "invalid", "Kind must be manual or smart.")
	}
	if err := s.normalizeCollection(ctx, &in, kind); err != nil {
		return Collection{}, err
	}
	if in.Published == nil {
		t := true
		in.Published = &t
	}
	id := ids.New()
	var out Collection
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		handle, err := uniqueCollectionHandle(ctx, q, in.Handle, id)
		if err != nil {
			return err
		}
		if err := s.imageFromURL(ctx, tx, &in); err != nil {
			return err
		}
		rules, _ := json.Marshal(nonNilRules(in.Rules))
		c, err := q.InsertCollection(ctx, catalogdb.InsertCollectionParams{StoreID: tx.StoreID(), ID: id, Kind: kind, Title: in.Title,
			Handle: handle, BodyHtml: in.BodyHTML, ImageAssetID: in.ImageAssetID, SortOrder: catalogdb.CollectionSort(in.SortOrder),
			Rules: rules, Disjunctive: in.Disjunctive, TemplateSuffix: in.TemplateSuffix, SeoTitle: in.SEOTitle,
			SeoDescription: in.SEODescription, PublishedAt: collectionPublished(nil, in.Published)})
		if err != nil {
			return err
		}
		if kind == catalogdb.CollectionKindSmart {
			if err := s.recomputeCollection(ctx, tx, c); err != nil {
				return err
			}
		} else if len(in.ProductIDs) > 0 {
			if err := q.AddCollectionProducts(ctx, catalogdb.AddCollectionProductsParams{StoreID: tx.StoreID(), CollectionID: id, Ids: in.ProductIDs}); err != nil {
				return errs.Invalid("unknown_product", "One of the products doesn't exist.")
			}
		}
		if err := s.afterCollectionChange(ctx, tx, q, c, "collection.created", nil); err != nil {
			return err
		}
		if err := s.writeMetafields(ctx, tx, q, "collection", id, in.Metafields, "metafields"); err != nil {
			return err
		}
		c, err = q.GetCollection(ctx, id)
		out = collectionView(c)
		return err
	})
	return out, err
}

func nonNilRules(r []Rule) []Rule {
	if r == nil {
		return []Rule{}
	}
	return r
}

func (s *Service) UpdateCollection(ctx context.Context, id uuid.UUID, in CollectionInput) (Collection, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return Collection{}, err
	}
	var out Collection
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		cur, err := q.GetCollectionForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCollectionNotFound
		}
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return errs.Conflict("version_conflict", "This collection was changed by someone else. Reload to see their changes.")
		}
		if err := s.normalizeCollection(ctx, &in, cur.Kind); err != nil {
			return err
		}
		handle, err := uniqueCollectionHandle(ctx, q, in.Handle, id)
		if err != nil {
			return err
		}
		if err := s.imageFromURL(ctx, tx, &in); err != nil {
			return err
		}
		rules, _ := json.Marshal(nonNilRules(in.Rules))
		c, err := q.UpdateCollection(ctx, catalogdb.UpdateCollectionParams{ID: id, Title: in.Title, Handle: handle, BodyHtml: in.BodyHTML,
			ImageAssetID: in.ImageAssetID, SortOrder: catalogdb.CollectionSort(in.SortOrder), Rules: rules, Disjunctive: in.Disjunctive,
			TemplateSuffix: in.TemplateSuffix, SeoTitle: in.SEOTitle, SeoDescription: in.SEODescription,
			PublishedAt: collectionPublished(cur.PublishedAt, in.Published), Version: in.Version})
		if err != nil {
			return err
		}
		if err := s.handleMoved(ctx, tx, storelinks.CollectionPath(""), cur.Handle, c.Handle); err != nil {
			return err
		}
		if c.Kind == catalogdb.CollectionKindSmart && (string(cur.Rules) != string(c.Rules) || cur.Disjunctive != c.Disjunctive) {
			if err := s.recomputeCollection(ctx, tx, c); err != nil {
				return err
			}
		}
		if err := s.afterCollectionChange(ctx, tx, q, c, "collection.updated", audit.Diff(collectionView(cur), collectionView(c))); err != nil {
			return err
		}
		if err := s.writeMetafields(ctx, tx, q, "collection", id, in.Metafields, "metafields"); err != nil {
			return err
		}
		c, err = q.GetCollection(ctx, id)
		out = collectionView(c)
		return err
	})
	return out, err
}

func (s *Service) afterCollectionChange(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, c catalogdb.Collection, action string, changes map[string]audit.Change) error {
	if err := q.RefreshCollectionCount(ctx, c.ID); err != nil {
		return err
	}
	refs := map[string][]uuid.UUID{}
	if c.ImageAssetID != nil {
		refs["image"] = []uuid.UUID{*c.ImageAssetID}
	}
	if err := media.SetReferences(ctx, tx, resourceCollect, c.ID.String(), refs); err != nil {
		return err
	}
	pub := catalogdb.SetPublicationParams{StoreID: tx.StoreID(), ResourceType: resourceCollect, ResourceID: c.ID, Channel: channelOnline}
	if c.PublishedAt != nil {
		if err := q.SetPublication(ctx, pub); err != nil {
			return err
		}
	} else if err := q.RemovePublication(ctx, catalogdb.RemovePublicationParams{ResourceType: resourceCollect, ResourceID: c.ID, Channel: channelOnline}); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: resourceCollect, ResourceID: c.ID.String(), Changes: changes,
		Metadata: map[string]any{"title": c.Title, "kind": c.Kind}}); err != nil {
		return err
	}
	return s.events.Emit(ctx, tx, action, outbox.Resource{Type: resourceCollect, ID: c.ID.String()}, nil)
}

func uniqueCollectionHandle(ctx context.Context, q *catalogdb.Queries, base string, self uuid.UUID) (string, error) {
	h := base
	for i := 2; i < 50; i++ {
		taken, err := q.CollectionHandleTaken(ctx, catalogdb.CollectionHandleTakenParams{Handle: h, ID: self})
		if err != nil || !taken {
			return h, err
		}
		h = fmt.Sprintf("%s-%d", base[:min(len(base), 240)], i)
	}
	return base + "-" + ids.New().String()[:8], nil
}

func (s *Service) GetCollection(ctx context.Context, id uuid.UUID) (Collection, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return Collection{}, err
	}
	var out Collection
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		c, err := q.GetCollection(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCollectionNotFound
		}
		if err != nil {
			return err
		}
		out = collectionView(c)
		if c.ImageAssetID != nil {
			if a, err := s.media.Views(ctx, tx, []uuid.UUID{*c.ImageAssetID}); err == nil {
				out.ImageURL = preview(a[*c.ImageAssetID])
			}
		}
		return nil
	})
	return out, err
}

type CollectionFilter struct {
	Query string
	Kind  string
	Limit int
	After string
}

func (s *Service) ListCollections(ctx context.Context, f CollectionFilter) ([]Collection, PageInfo, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return nil, PageInfo{}, err
	}
	limit := clampLimit(f.Limit)
	p := catalogdb.ListCollectionsParams{Lim: int32(limit + 1)} //nolint:gosec // clamped
	if q := strings.TrimSpace(f.Query); q != "" {
		e := escapeLike(q)
		p.Q = &e
	}
	if f.Kind == "manual" || f.Kind == "smart" {
		k := catalogdb.CollectionKind(f.Kind)
		p.Kind = &k
	}
	if f.After != "" {
		t, id, err := decodeTimeCursor(f.After)
		if err != nil {
			return nil, PageInfo{}, err
		}
		p.AfterUpdated, p.AfterID = &t, &id
	}
	var out []Collection
	var info PageInfo
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		rows, err := q.ListCollections(ctx, p)
		if err != nil {
			return err
		}
		if len(rows) > limit {
			rows = rows[:limit]
			info.HasNextPage = true
		}
		out = make([]Collection, len(rows))
		for i, c := range rows {
			out[i] = collectionView(c)
		}
		if info.HasNextPage {
			last := rows[len(rows)-1]
			info.EndCursor = encodeTimeCursor(last.UpdatedAt, last.ID)
		}
		return nil
	})
	return out, info, err
}

func (s *Service) DeleteCollection(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		c, err := q.DeleteCollection(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCollectionNotFound
		}
		if err != nil {
			return err
		}
		if err := q.DeletePublicationsOf(ctx, catalogdb.DeletePublicationsOfParams{ResourceType: resourceCollect, ResourceID: id}); err != nil {
			return err
		}
		if err := media.SetReferences(ctx, tx, resourceCollect, id.String(), nil); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "collection.deleted", ResourceType: resourceCollect, ResourceID: id.String(),
			Metadata: map[string]any{"title": c.Title}}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "collection.deleted", outbox.Resource{Type: resourceCollect, ID: id.String()}, nil)
	})
}

// ---------- manual membership ----------

func (s *Service) manualCollection(ctx context.Context, q *catalogdb.Queries, id uuid.UUID) (catalogdb.Collection, error) {
	c, err := q.GetCollectionForUpdate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrCollectionNotFound
	}
	if err == nil && c.Kind != catalogdb.CollectionKindManual {
		return c, errs.Invalid("smart_collection", "Products join smart collections through their conditions.")
	}
	return c, err
}

func (s *Service) AddToCollection(ctx context.Context, id uuid.UUID, productIDs []uuid.UUID) error {
	return s.changeMembership(ctx, id, productIDs, true)
}

func (s *Service) RemoveFromCollection(ctx context.Context, id uuid.UUID, productIDs []uuid.UUID) error {
	return s.changeMembership(ctx, id, productIDs, false)
}

func (s *Service) changeMembership(ctx context.Context, id uuid.UUID, productIDs []uuid.UUID, add bool) error {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return err
	}
	if len(productIDs) == 0 || len(productIDs) > 250 {
		return errs.Invalid("invalid_products", "Choose 1 to 250 products.")
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		c, err := s.manualCollection(ctx, q, id)
		if err != nil {
			return err
		}
		action := "collection.products_removed"
		if add {
			action = "collection.products_added"
			if err := q.AddCollectionProducts(ctx, catalogdb.AddCollectionProductsParams{StoreID: tx.StoreID(), CollectionID: id, Ids: productIDs}); err != nil {
				return errs.Invalid("unknown_product", "One of the products doesn't exist.")
			}
		} else if err := q.RemoveCollectionProducts(ctx, catalogdb.RemoveCollectionProductsParams{CollectionID: id, Ids: productIDs}); err != nil {
			return err
		}
		if err := q.RefreshCollectionCount(ctx, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: resourceCollect, ResourceID: id.String(),
			Metadata: map[string]any{"title": c.Title, "count": len(productIDs)}}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "collection.updated", outbox.Resource{Type: resourceCollect, ID: id.String()}, nil)
	})
}

// ReorderCollection sets manual positions (ids in the desired order; others keep theirs after).
func (s *Service) ReorderCollection(ctx context.Context, id uuid.UUID, order []uuid.UUID) error {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		c, err := s.manualCollection(ctx, q, id)
		if err != nil {
			return err
		}
		for i, pid := range order {
			if err := q.SetCollectionProductPosition(ctx, catalogdb.SetCollectionProductPositionParams{CollectionID: id, ProductID: pid, Position: int32(i + 1)}); err != nil { //nolint:gosec // bounded by request
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "collection.reordered", ResourceType: resourceCollect, ResourceID: id.String(),
			Metadata: map[string]any{"title": c.Title}}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "collection.updated", outbox.Resource{Type: resourceCollect, ID: id.String()}, nil)
	})
}

// setManualCollections makes the product a member of exactly these manual collections.
func (s *Service) setManualCollections(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, productID uuid.UUID, want []uuid.UUID) error {
	cur, err := q.CollectionsOfProduct(ctx, productID)
	if err != nil {
		return err
	}
	wantSet := map[uuid.UUID]bool{}
	for _, id := range want {
		wantSet[id] = true
	}
	have := map[uuid.UUID]bool{}
	for _, c := range cur {
		if c.Kind != catalogdb.CollectionKindManual {
			continue
		}
		have[c.ID] = true
		if !wantSet[c.ID] {
			if err := q.RemoveCollectionProducts(ctx, catalogdb.RemoveCollectionProductsParams{CollectionID: c.ID, Ids: []uuid.UUID{productID}}); err != nil {
				return err
			}
			if err := q.RefreshCollectionCount(ctx, c.ID); err != nil {
				return err
			}
		}
	}
	for id := range wantSet {
		if have[id] {
			continue
		}
		c, err := q.GetCollection(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && c.Kind != catalogdb.CollectionKindManual) {
			return fieldErr("collection_ids", "invalid", "Choose existing manual collections.")
		}
		if err != nil {
			return err
		}
		if err := q.AddCollectionProducts(ctx, catalogdb.AddCollectionProductsParams{StoreID: tx.StoreID(), CollectionID: id, Ids: []uuid.UUID{productID}}); err != nil {
			return err
		}
		if err := q.RefreshCollectionCount(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// ---------- collection products ----------

type CollectionProduct struct {
	ID       uuid.UUID `json:"id"`
	Title    string    `json:"title"`
	Handle   string    `json:"handle"`
	Status   string    `json:"status"`
	Position int32     `json:"position"`
}

func (s *Service) CollectionProducts(ctx context.Context, id uuid.UUID, limit, offset int) ([]CollectionProduct, bool, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return nil, false, err
	}
	limit = clampLimit(limit)
	var out []CollectionProduct
	more := false
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		if _, err := q.GetCollection(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return ErrCollectionNotFound
		}
		rows, err := q.CollectionProductsPage(ctx, catalogdb.CollectionProductsPageParams{CollectionID: id, Lim: int32(limit + 1), Off: int32(max(offset, 0))}) //nolint:gosec // clamped
		if err != nil {
			return err
		}
		if len(rows) > limit {
			rows, more = rows[:limit], true
		}
		out = make([]CollectionProduct, len(rows))
		for i, r := range rows {
			out[i] = CollectionProduct{ID: r.ID, Title: r.Title, Handle: r.Handle, Status: string(r.Status), Position: r.Position}
		}
		return nil
	})
	return out, more, err
}

// ---------- smart membership ----------

// recomputeCollection rebuilds a smart collection's membership set-based.
func (s *Service) recomputeCollection(ctx context.Context, tx db.TenantTx, c catalogdb.Collection) error {
	var rules []Rule
	_ = json.Unmarshal(c.Rules, &rules) // written by us; bad JSON compiles to "no rules" below
	if len(rules) == 0 {
		return nil
	}
	where, args, err := CompileRules(rules, c.Disjunctive, current(ctx).Currency, []any{c.ID})
	if err != nil {
		s.log.WarnContext(ctx, "invalid smart collection rules", "collection_id", c.ID, "error", err)
		return nil //nolint:nilerr // stored rules were valid when saved; log and skip rather than retry forever
	}
	del := `DELETE FROM collection_products cp WHERE cp.collection_id = $1 AND NOT EXISTS (
		SELECT 1 FROM products p WHERE p.store_id = cp.store_id AND p.id = cp.product_id AND p.deleted_at IS NULL AND ` + where + `)`
	if _, err := tx.Exec(ctx, del, args...); err != nil {
		return fmt.Errorf("smart collection delete: %w", err)
	}
	ins := `INSERT INTO collection_products (store_id, collection_id, product_id, position)
		SELECT p.store_id, $1, p.id, 0 FROM products p WHERE p.deleted_at IS NULL AND ` + where + ` ON CONFLICT DO NOTHING`
	if _, err := tx.Exec(ctx, ins, args...); err != nil {
		return fmt.Errorf("smart collection insert: %w", err)
	}
	return catalogdb.New(tx).RefreshCollectionCount(ctx, c.ID)
}

// recomputeProduct re-evaluates one product against every smart collection.
func (s *Service) recomputeProduct(ctx context.Context, tx db.TenantTx, productID uuid.UUID, currency string) error {
	q := catalogdb.New(tx)
	cols, err := q.SmartCollections(ctx)
	if err != nil {
		return err
	}
	for _, c := range cols {
		var rules []Rule
		if json.Unmarshal(c.Rules, &rules) != nil || len(rules) == 0 {
			continue
		}
		where, args, err := CompileRules(rules, c.Disjunctive, currency, []any{productID})
		if err != nil {
			continue
		}
		var match bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products p WHERE p.id = $1 AND p.deleted_at IS NULL AND `+where+`)`, args...).Scan(&match); err != nil {
			return err
		}
		if match {
			err = q.AddCollectionProducts(ctx, catalogdb.AddCollectionProductsParams{StoreID: tx.StoreID(), CollectionID: c.ID, Ids: []uuid.UUID{productID}})
		} else {
			err = q.RemoveCollectionProducts(ctx, catalogdb.RemoveCollectionProductsParams{CollectionID: c.ID, Ids: []uuid.UUID{productID}})
		}
		if err != nil {
			return err
		}
		if err := q.RefreshCollectionCount(ctx, c.ID); err != nil {
			return err
		}
	}
	return nil
}

// ---------- cursors ----------

type PageInfo struct {
	HasNextPage bool   `json:"has_next_page"`
	EndCursor   string `json:"end_cursor,omitempty"`
}

func clampLimit(n int) int {
	if n <= 0 {
		return 50
	}
	return min(n, 250)
}

var errBadCursor = errs.Invalid("invalid_cursor", "The page cursor is invalid.")

func encodeTimeCursor(t time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(t.UTC().Format(time.RFC3339Nano) + "|" + id.String()))
}

func decodeTimeCursor(c string) (time.Time, uuid.UUID, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, uuid.Nil, errBadCursor
	}
	ts, idStr, ok := strings.Cut(string(raw), "|")
	t, err1 := time.Parse(time.RFC3339Nano, ts)
	id, err2 := uuid.Parse(idStr)
	if !ok || err1 != nil || err2 != nil {
		return time.Time{}, uuid.Nil, errBadCursor
	}
	return t, id, nil
}

// CountCollections counts the collections a list filter selects.
func (s *Service) CountCollections(ctx context.Context, f CollectionFilter) (int64, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return 0, err
	}
	var n int64
	err := s.inStore(ctx, func(tx db.TenantTx, _ *catalogdb.Queries) error {
		var kind *string
		if f.Kind == "manual" || f.Kind == "smart" {
			kind = &f.Kind
		}
		q := ""
		if t := strings.TrimSpace(f.Query); t != "" {
			q = "%" + escapeLike(strings.ToLower(t)) + "%"
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM collections c
			WHERE ($1::text IS NULL OR c.kind::text = $1) AND ($2 = '' OR lower(c.title) LIKE $2)`, kind, q).Scan(&n)
	})
	return n, err
}
