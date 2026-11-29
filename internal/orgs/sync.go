package orgs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Product sync: one way, from a source store to target stores. Each field
// has an owner. The source owns what describes the product (title,
// description, vendor, type, category, tags, SEO, images, options and
// variants); the target owns what it sells it at and how (price,
// compare-at, cost, status and visibility, collections, stock,
// translations). A source-owned field the target edited since the last sync
// is a conflict: it's left as the target has it, and shown, until someone
// chooses (take the source's, or let the target own it).
//
// New products arrive in a target as drafts, priced from the source's
// prices at the org's exchange rates, for the store to review and publish.

// syncFields are the ownership keys; owner "source" or "target".
var defaultOwnership = map[string]string{
	"title": "source", "description": "source", "vendor": "source", "product_type": "source", "category": "source", "tags": "source",
	"seo": "source", "images": "source", "variants": "source", "price": "target",
}

// scalar fields compared for conflicts.
var scalarFields = []string{"title", "description", "vendor", "product_type", "category", "tags", "seo"}

type Link struct {
	ID              uuid.UUID         `json:"id"`
	SourceStoreID   uuid.UUID         `json:"source_store_id"`
	SourceProductID uuid.UUID         `json:"source_product_id"`
	TargetStoreID   uuid.UUID         `json:"target_store_id"`
	TargetProductID *uuid.UUID        `json:"target_product_id"`
	Title           string            `json:"title"`
	Ownership       map[string]string `json:"ownership"`
	Conflicts       []Conflict        `json:"conflicts"`
	Status          string            `json:"status"`
	Error           *string           `json:"error"`
	LastSyncedAt    *time.Time        `json:"last_synced_at"`
}

type Conflict struct {
	Field  string `json:"field"`
	Source string `json:"source"`
	Target string `json:"target"`
}

type SyncInput struct {
	SourceStoreID  uuid.UUID         `json:"source_store_id"`
	TargetStoreIDs []uuid.UUID       `json:"target_store_ids"`
	ProductIDs     []uuid.UUID       `json:"product_ids"`
	Ownership      map[string]string `json:"ownership"` // overrides of the defaults
}

func ownership(over map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range defaultOwnership {
		out[k] = v
	}
	for k, v := range over {
		if _, ok := defaultOwnership[k]; ok && (v == "source" || v == "target") {
			out[k] = v
		}
	}
	return out
}

// CreateSync links products of a source store to target stores. The actor
// must be able to view products in the source and edit them in every
// target.
func (s *Service) CreateSync(ctx context.Context, a Actor, orgID uuid.UUID, in SyncInput) ([]Link, error) {
	if _, err := s.require(ctx, a, orgID, builders...); err != nil {
		return nil, err
	}
	stores, err := s.orgStores(ctx, orgID)
	if err != nil {
		return nil, err
	}
	inOrg := func(id uuid.UUID) bool { return slices.ContainsFunc(stores, func(x Store) bool { return x.ID == id }) }
	if !inOrg(in.SourceStoreID) {
		return nil, fieldErr("source_store_id", "invalid", "Choose the source store.")
	}
	if len(in.TargetStoreIDs) == 0 || len(in.ProductIDs) == 0 || len(in.ProductIDs) > 500 {
		return nil, fieldErr("product_ids", "required", "Choose up to 500 products and at least one target store.")
	}
	for _, t := range in.TargetStoreIDs {
		if !inOrg(t) || t == in.SourceStoreID {
			return nil, fieldErr("target_store_ids", "invalid", "Choose other stores of the organization.")
		}
	}
	need := func(store uuid.UUID, p authz.Permission, field string) error {
		ok, err := s.inStore(ctx, a, store, func(ctx context.Context, _ authz.Effective) error {
			return authz.Require(ctx, p) // the actor's own permissions in that store
		})
		if err != nil || !ok {
			return fieldErr(field, "no_access", "You need product access in every store you sync.")
		}
		return nil
	}
	if err := need(in.SourceStoreID, authz.ProductsView, "source_store_id"); err != nil {
		return nil, err
	}
	for _, t := range in.TargetStoreIDs {
		if err := need(t, authz.ProductsEdit, "target_store_ids"); err != nil {
			return nil, err
		}
	}
	own, _ := json.Marshal(ownership(in.Ownership))
	for _, t := range in.TargetStoreIDs {
		for _, p := range in.ProductIDs {
			if _, err := s.pool.Exec(ctx, `INSERT INTO product_sync_links (org_id, id, source_store, source_product_id, target_store, field_ownership, created_by)
				VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (source_store, source_product_id, target_store)
				DO UPDATE SET field_ownership = $6, needs_sync = true, status = CASE WHEN product_sync_links.status = 'paused' THEN 'pending' ELSE product_sync_links.status END`,
				orgID, ids.New(), in.SourceStoreID, p, t, own, a.UserID); err != nil {
				return nil, err
			}
		}
	}
	src := in.SourceStoreID
	s.record(ctx, orgID, a, "org.product_sync_created", &src, map[string]any{"targets": in.TargetStoreIDs, "products": len(in.ProductIDs)})
	return s.Links(ctx, a, orgID)
}

func (s *Service) Links(ctx context.Context, a Actor, orgID uuid.UUID) ([]Link, error) {
	if _, err := s.require(ctx, a, orgID, viewers...); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id, source_store, source_product_id, target_store, target_product_id, coalesce(last_written ->> 'title', ''),
		field_ownership, conflicts, status, error, last_synced_at FROM product_sync_links WHERE org_id = $1 ORDER BY status = 'conflict' DESC, created_at
		LIMIT 2000`, orgID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Link, error) {
		var l Link
		var own, conf []byte
		err := r.Scan(&l.ID, &l.SourceStoreID, &l.SourceProductID, &l.TargetStoreID, &l.TargetProductID, &l.Title, &own, &conf, &l.Status, &l.Error,
			&l.LastSyncedAt)
		_ = json.Unmarshal(own, &l.Ownership)
		_ = json.Unmarshal(conf, &l.Conflicts)
		if l.Conflicts == nil {
			l.Conflicts = []Conflict{}
		}
		return l, err
	})
}

// Resolve settles a conflict: "source" takes the source's value at the next
// sync, "target" lets the target own the field from now on.
func (s *Service) Resolve(ctx context.Context, a Actor, orgID, linkID uuid.UUID, field, decision string) error {
	if _, err := s.require(ctx, a, orgID, builders...); err != nil {
		return err
	}
	if _, ok := defaultOwnership[field]; !ok || (decision != "source" && decision != "target") {
		return fieldErr("decision", "invalid", "Choose the source's value or the target's.")
	}
	var tag interface{ RowsAffected() int64 }
	var err error
	if decision == "source" {
		tag, err = s.pool.Exec(ctx, `UPDATE product_sync_links SET last_written = last_written - $3, needs_sync = true,
			conflicts = coalesce((SELECT jsonb_agg(c) FROM jsonb_array_elements(conflicts) c WHERE c ->> 'field' <> $3), '[]')
			WHERE org_id = $1 AND id = $2`, orgID, linkID, field)
	} else {
		tag, err = s.pool.Exec(ctx, `UPDATE product_sync_links SET field_ownership = field_ownership || jsonb_build_object($3::text, 'target'), needs_sync = true,
			conflicts = coalesce((SELECT jsonb_agg(c) FROM jsonb_array_elements(conflicts) c WHERE c ->> 'field' <> $3), '[]')
			WHERE org_id = $1 AND id = $2`, orgID, linkID, field)
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errs.NotFound("sync_link_not_found", "Sync not found.")
	}
	s.record(ctx, orgID, a, "org.product_sync_resolved", nil, map[string]any{"link_id": linkID, "field": field, "decision": decision})
	return nil
}

// RemoveSync stops syncing (the target's product stays as it is).
func (s *Service) RemoveSync(ctx context.Context, a Actor, orgID, linkID uuid.UUID) error {
	if _, err := s.require(ctx, a, orgID, builders...); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM product_sync_links WHERE org_id = $1 AND id = $2`, orgID, linkID); err != nil {
		return err
	}
	s.record(ctx, orgID, a, "org.product_sync_removed", nil, map[string]any{"link_id": linkID})
	return nil
}

// Subscribe marks links when their source product changes.
func (s *Service) Subscribe(bus *outbox.Bus) {
	bus.Subscribe("orgs.product_sync", "product.updated", func(ctx context.Context, _ db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not a product
		}
		_, err = s.pool.Exec(ctx, `UPDATE product_sync_links SET needs_sync = true WHERE source_store = $1 AND source_product_id = $2 AND NOT needs_sync`,
			e.StoreID, id)
		return err
	})
}

// ---------- the sync ----------

type linkRow struct {
	org, id, source, sourceProduct, target uuid.UUID
	targetProduct                          *uuid.UUID
	own                                    map[string]string
	last                                   map[string]string
}

// SyncDue syncs links waiting for it (all orgs).
func (s *Service) SyncDue(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, `SELECT org_id, id, source_store, source_product_id, target_store, target_product_id, field_ownership, last_written
		FROM product_sync_links WHERE needs_sync AND status <> 'paused' ORDER BY created_at LIMIT 200`)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (linkRow, error) {
		var l linkRow
		var own, last []byte
		err := r.Scan(&l.org, &l.id, &l.source, &l.sourceProduct, &l.target, &l.targetProduct, &own, &last)
		_ = json.Unmarshal(own, &l.own)
		_ = json.Unmarshal(last, &l.last)
		if l.last == nil {
			l.last = map[string]string{}
		}
		l.own = ownership(l.own)
		return l, err
	})
	if err != nil {
		return err
	}
	for _, l := range list {
		if err := s.syncLink(ctx, l); err != nil {
			msg := err.Error()
			var fe *errs.Error
			if errors.As(err, &fe) {
				msg = fe.Message
			}
			s.log.WarnContext(ctx, "orgs: product sync", slog.String("link", l.id.String()), slog.Any("error", err))
			_, _ = s.pool.Exec(ctx, `UPDATE product_sync_links SET status = 'error', error = $2, needs_sync = false WHERE id = $1`, l.id, msg)
		}
	}
	return nil
}

// systemIn acts in a store as the org's product sync.
func (s *Service) systemIn(ctx context.Context, storeID, orgID uuid.UUID) (context.Context, string, error) {
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, "", err
	}
	ctx = tenancy.NewContext(ctx, sc)
	ctx = authz.WithEffective(ctx, authz.Effective{StoreID: storeID, Kind: "system", ActorName: "Organization product sync",
		Permissions: []authz.Permission{authz.ProductsView, authz.ProductsEdit, authz.ProductsCostView}})
	ctx = audit.WithActor(ctx, audit.Actor{Type: "system", Name: "Organization product sync", ID: orgID.String()})
	return ctx, sc.Currency, nil
}

func scalar(p catalog.Product, field string) string {
	switch field {
	case "title":
		return p.Title
	case "description":
		return p.BodyHTML
	case "vendor":
		return p.Vendor
	case "product_type":
		return p.ProductType
	case "category":
		return deref(p.CategoryID)
	case "tags":
		t := slices.Clone(p.Tags)
		slices.Sort(t)
		return strings.Join(t, ",")
	case "seo":
		return p.SEOTitle + "\x1f" + p.SEODescription
	}
	return ""
}

func setScalar(in *catalog.ProductInput, src catalog.Product, field string) {
	switch field {
	case "title":
		in.Title = src.Title
	case "description":
		in.BodyHTML = src.BodyHTML
	case "vendor":
		in.Vendor = src.Vendor
	case "product_type":
		in.ProductType = src.ProductType
	case "category":
		in.CategoryID = src.CategoryID
	case "tags":
		in.Tags = slices.Clone(src.Tags)
	case "seo":
		in.SEOTitle, in.SEODescription = src.SEOTitle, src.SEODescription
	}
}

func mediaSig(p catalog.Product) string {
	var b strings.Builder
	for _, m := range p.Media {
		if m.AssetID != nil {
			b.WriteString(m.AssetID.String())
		}
		b.WriteString(m.Alt + ";")
	}
	return b.String()
}

// mediaOf: the source's images (by their CDN URL, fetched into the
// target's own files) and external videos.
func mediaOf(p catalog.Product) *[]catalog.ProductMediaInput {
	list := []catalog.ProductMediaInput{}
	for _, m := range p.Media {
		switch {
		case m.ExternalURL != nil:
			list = append(list, catalog.ProductMediaInput{ExternalURL: *m.ExternalURL, Alt: m.Alt})
		case m.Kind == "image" && m.URL != "":
			list = append(list, catalog.ProductMediaInput{URL: m.URL, Alt: m.Alt})
		}
	}
	return &list
}

// mediaPending: a source image is still being fetched or processed (no URL
// yet), so the photos are copied on a later run.
func mediaPending(p catalog.Product) bool {
	for _, m := range p.Media {
		if m.AssetID != nil && (m.Status == "uploading" || m.Status == "processing") {
			return true
		}
	}
	return false
}

// priceFor converts a source price into the target's currency (org rates).
func (s *Service) priceFor(ctx context.Context, orgID uuid.UUID, price, from, to string) string {
	if from == to {
		return price
	}
	st, err := s.orgRates(ctx, orgID)
	if err != nil {
		return price
	}
	rf, rt := rate(st, from), rate(st, to)
	m, perr := money.Parse(price, from)
	if rf == nil || rt == nil || perr != nil {
		return price
	}
	expFrom, _ := money.Currency(from).Exponent()
	expTo, _ := money.Currency(to).Exponent()
	v := new(big.Rat).SetInt64(m.Amount)
	v.Quo(v, pow10(expFrom))
	v.Mul(v, rf)
	v.Quo(v, rt)
	v.Mul(v, pow10(expTo))
	f, _ := v.Float64()
	return money.Money{Amount: int64(f + 0.5), Currency: money.Currency(to)}.Decimal()
}

func pow10(n int) *big.Rat {
	return new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil))
}

func (s *Service) orgRates(ctx context.Context, orgID uuid.UUID) (Settings, error) {
	st := Settings{FXRates: map[string]string{}}
	var cur *string
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT reporting_currency, fx_rates FROM organizations WHERE id = $1`, orgID).Scan(&cur, &raw)
	st.ReportingCurrency = deref(cur)
	_ = json.Unmarshal(raw, &st.FXRates)
	return st, err
}

func variantKey(v catalog.VariantView) string {
	if strings.TrimSpace(v.SKU) != "" {
		return "sku:" + v.SKU
	}
	return "opt:" + strings.Join(v.Options, "/")
}

func optionsOf(p catalog.Product) []catalog.OptionInput {
	out := make([]catalog.OptionInput, 0, len(p.Options))
	for _, o := range p.Options {
		out = append(out, catalog.OptionInput{Name: o.Name, Values: o.Values})
	}
	return out
}

func (s *Service) syncLink(ctx context.Context, l linkRow) error {
	sctx, srcCurrency, err := s.systemIn(ctx, l.source, l.org)
	if err != nil {
		return err
	}
	src, err := s.catalog.Get(sctx, l.sourceProduct)
	if errors.Is(err, catalog.ErrNotFound) {
		return errs.NotFound("source_gone", "The source product was deleted.")
	}
	if err != nil {
		return err
	}
	tctx, tgtCurrency, err := s.systemIn(ctx, l.target, l.org)
	if err != nil {
		return err
	}
	written := map[string]string{"title": src.Title}
	pending := mediaPending(src)
	var conflicts []Conflict
	var tgt catalog.Product
	exists := false
	if l.targetProduct != nil {
		tgt, err = s.catalog.Get(tctx, *l.targetProduct)
		if err == nil {
			exists = true
		} else if !errors.Is(err, catalog.ErrNotFound) {
			return err
		}
	}
	if !exists {
		in := catalog.ProductInput{Title: src.Title, Handle: src.Handle, BodyHTML: src.BodyHTML, Status: "draft", ProductType: src.ProductType,
			Vendor: src.Vendor, CategoryID: src.CategoryID, SEOTitle: src.SEOTitle, SEODescription: src.SEODescription, Tags: slices.Clone(src.Tags),
			Options: optionsOf(src)}
		if !pending {
			in.Media = mediaOf(src)
		}
		f := false
		in.Published = &f
		for _, v := range src.Variants {
			tracked := v.InventoryTracked == nil || *v.InventoryTracked
			in.Variants = append(in.Variants, catalog.VariantInput{Options: v.Options, SKU: v.SKU, Barcode: v.Barcode,
				Price: s.priceFor(ctx, l.org, v.Price, srcCurrency, tgtCurrency), Weight: v.Weight, WeightUnit: v.WeightUnit,
				InventoryPolicy: v.InventoryPolicy, InventoryTracked: &tracked, HSCode: v.HSCode, CountryOfOrigin: v.CountryOfOrigin})
		}
		created, err := s.catalog.Create(tctx, in)
		if err != nil {
			return err
		}
		l.targetProduct = &created.ID
		for _, f := range scalarFields {
			written[f] = scalar(src, f)
		}
		if !pending {
			written["media"] = mediaSig(src)
		}
	} else {
		// Start from the target as it is: every target-owned field stays.
		in := catalog.ProductInput{Title: tgt.Title, Handle: tgt.Handle, BodyHTML: tgt.BodyHTML, Status: tgt.Status, ProductType: tgt.ProductType,
			Vendor: tgt.Vendor, CategoryID: tgt.CategoryID, TemplateSuffix: tgt.TemplateSuffix, SEOTitle: tgt.SEOTitle, SEODescription: tgt.SEODescription,
			GiftCard: tgt.GiftCard, Tags: tgt.Tags, Options: optionsOf(tgt), Version: tgt.Version, PublishAt: tgt.PublishAt}
		pub := tgt.Published
		in.Published = &pub
		for _, f := range scalarFields {
			if l.own[f] != "source" {
				continue
			}
			sv, tv := scalar(src, f), scalar(tgt, f)
			last, seen := l.last[f]
			switch {
			case sv == tv:
				written[f] = sv
			case seen && tv != last:
				// Edited in the target since we wrote it: keep it, and say so.
				conflicts = append(conflicts, Conflict{Field: f, Source: clip(sv, 300), Target: clip(tv, 300)})
				written[f] = last
			default:
				setScalar(&in, src, f)
				written[f] = sv
			}
		}
		if l.own["images"] == "source" {
			if sig := mediaSig(src); sig != l.last["media"] && !pending {
				in.Media = mediaOf(src)
				written["media"] = sig
			} else {
				written["media"] = l.last["media"]
			}
		}
		// Variants: the source's list (matched by SKU, else options); each
		// existing variant keeps the target's price, compare-at and cost.
		byKey := map[string]catalog.VariantView{}
		for _, v := range tgt.Variants {
			byKey[variantKey(v)] = v
		}
		if l.own["variants"] == "source" {
			in.Options = optionsOf(src)
			for _, v := range src.Variants {
				vi := catalog.VariantInput{Options: v.Options, SKU: v.SKU, Barcode: v.Barcode, Weight: v.Weight, WeightUnit: v.WeightUnit,
					InventoryPolicy: v.InventoryPolicy, HSCode: v.HSCode, CountryOfOrigin: v.CountryOfOrigin}
				if t, ok := byKey[variantKey(v)]; ok {
					id := t.ID
					vi.ID, vi.Price, vi.CompareAtPrice, vi.Cost, vi.InventoryPolicy = &id, t.Price, t.CompareAtPrice, t.Cost, t.InventoryPolicy
					vi.Taxable, vi.RequiresShipping, vi.TaxCode = &t.Taxable, &t.RequiresShipping, t.TaxCode
				} else {
					vi.Price = s.priceFor(ctx, l.org, v.Price, srcCurrency, tgtCurrency)
				}
				if l.own["price"] == "source" {
					vi.Price = s.priceFor(ctx, l.org, v.Price, srcCurrency, tgtCurrency)
					vi.CompareAtPrice = nil
					if v.CompareAtPrice != nil {
						c := s.priceFor(ctx, l.org, *v.CompareAtPrice, srcCurrency, tgtCurrency)
						vi.CompareAtPrice = &c
					}
				}
				in.Variants = append(in.Variants, vi)
			}
		} else {
			for _, t := range tgt.Variants {
				id := t.ID
				in.Variants = append(in.Variants, catalog.VariantInput{ID: &id, Options: t.Options, SKU: t.SKU, Barcode: t.Barcode, Price: t.Price,
					CompareAtPrice: t.CompareAtPrice, Cost: t.Cost, Weight: t.Weight, WeightUnit: t.WeightUnit, InventoryPolicy: t.InventoryPolicy,
					Taxable: &t.Taxable, RequiresShipping: &t.RequiresShipping, TaxCode: t.TaxCode, HSCode: t.HSCode, CountryOfOrigin: t.CountryOfOrigin})
			}
		}
		if _, err := s.catalog.Update(tctx, tgt.ID, in); err != nil {
			return err
		}
	}
	status := "synced"
	if len(conflicts) > 0 {
		status = "conflict"
	} else {
		conflicts = []Conflict{}
	}
	conf, _ := json.Marshal(conflicts)
	last, _ := json.Marshal(written)
	_, err = s.pool.Exec(ctx, `UPDATE product_sync_links SET target_product_id = $2, status = $3, conflicts = $4, last_written = $5, error = NULL,
		needs_sync = $6, last_synced_at = now() WHERE id = $1`, l.id, l.targetProduct, status, conf, last, pending && l.own["images"] == "source")
	return err
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ---------- the job ----------

type SyncArgs struct{}

func (SyncArgs) Kind() string { return "orgs.product_sync" }

type SyncWorker struct {
	river.WorkerDefaults[SyncArgs]
	Orgs *Service
	Pool *pgxpool.Pool
}

func (w *SyncWorker) Timeout(*river.Job[SyncArgs]) time.Duration { return 10 * time.Minute }

func (w *SyncWorker) Work(ctx context.Context, _ *river.Job[SyncArgs]) error {
	return w.Orgs.SyncDue(ctx)
}

// SyncJob runs every minute.
func SyncJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return SyncArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}
