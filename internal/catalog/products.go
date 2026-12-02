package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

// ---------- input ----------

type OptionValueInput struct {
	Value         string     `json:"value"`
	SwatchColor   *string    `json:"swatch_color,omitempty"`
	SwatchAssetID *uuid.UUID `json:"swatch_asset_id,omitempty"`
}

type OptionInput struct {
	Name   string             `json:"name"`
	Values []OptionValueInput `json:"values"`
}

type VariantInput struct {
	ID               *uuid.UUID `json:"id,omitempty"`
	Options          []string   `json:"options"` // one value per product option, in order
	SKU              string     `json:"sku"`
	Barcode          string     `json:"barcode"`
	Price            string     `json:"price"`
	CompareAtPrice   *string    `json:"compare_at_price"`
	Cost             *string    `json:"cost"`
	Taxable          *bool      `json:"taxable"`
	TaxCode          string     `json:"tax_code"`
	RequiresShipping *bool      `json:"requires_shipping"`
	Weight           float64    `json:"weight"`
	WeightUnit       string     `json:"weight_unit"`
	InventoryPolicy  string     `json:"inventory_policy"`
	ImageMediaID     *uuid.UUID `json:"image_media_id"`
	// Metafields are set with the variant (null deletes one).
	Metafields []MetafieldInput `json:"metafields,omitempty"`
	// ImagePosition picks the variant's image by its place in the product's
	// media list (1 = first), so one request can add images and use them.
	ImagePosition   *int    `json:"image_position,omitempty"`
	HSCode          string  `json:"hs_code"`
	CountryOfOrigin *string `json:"country_of_origin"`
	// New variants only (Sooquna's inventoryItem.tracked and
	// inventoryQuantities on productCreate); existing variants change stock
	// through the inventory API.
	InventoryTracked    *bool               `json:"inventory_tracked,omitempty"`
	InventoryQuantities []InventoryQuantity `json:"inventory_quantities,omitempty"`
}

// InventoryQuantity is a starting "available" quantity at one location.
type InventoryQuantity struct {
	LocationID uuid.UUID `json:"location_id"`
	Available  int       `json:"available"`
}

type ProductInput struct {
	Title          string     `json:"title"`
	Handle         string     `json:"handle"`
	BodyHTML       string     `json:"body_html"`
	Status         string     `json:"status"`
	ProductType    string     `json:"product_type"`
	Vendor         string     `json:"vendor"`
	CategoryID     *string    `json:"category_id"`
	TemplateSuffix string     `json:"template_suffix"`
	SEOTitle       string     `json:"seo_title"`
	SEODescription string     `json:"seo_description"`
	Published      *bool      `json:"published"` // online store channel
	PublishAt      *time.Time `json:"publish_at"`
	// UnpublishAt hides the product from the online store then
	// (specs-v2/57). Left out, it stays as it is; null clears it.
	UnpublishAt   OptionalTime   `json:"unpublish_at"`
	GiftCard      bool           `json:"gift_card"`
	Tags          []string       `json:"tags"`
	Options       []OptionInput  `json:"options"`
	Variants      []VariantInput `json:"variants"`
	CollectionIDs *[]uuid.UUID   `json:"collection_ids"` // manual collections; nil = unchanged
	// Metafields are set with the product: listed ones are added or changed
	// (null deletes one); others stay.
	Metafields []MetafieldInput `json:"metafields,omitempty"`
	// Media is the product's images and videos, in order; nil = unchanged.
	Media   *[]ProductMediaInput `json:"media,omitempty"`
	Version int32                `json:"version"`
}

// ---------- view ----------

type OptionView struct {
	ID       uuid.UUID          `json:"id"`
	Name     string             `json:"name"`
	Position int16              `json:"position"`
	Values   []OptionValueInput `json:"values"`
}

type VariantView struct {
	ID               uuid.UUID  `json:"id"`
	Title            string     `json:"title"`
	Options          []string   `json:"options"`
	SKU              string     `json:"sku"`
	Barcode          string     `json:"barcode"`
	Price            string     `json:"price"`
	CompareAtPrice   *string    `json:"compare_at_price"`
	Cost             *string    `json:"cost,omitempty"` // only with products.cost_view
	Taxable          bool       `json:"taxable"`
	TaxCode          string     `json:"tax_code"`
	RequiresShipping bool       `json:"requires_shipping"`
	Weight           float64    `json:"weight"`
	WeightUnit       string     `json:"weight_unit"`
	WeightGrams      int32      `json:"weight_grams"`
	InventoryItemID  *uuid.UUID `json:"inventory_item_id"`
	InventoryTracked *bool      `json:"inventory_tracked,omitempty"`
	InventoryPolicy  string     `json:"inventory_policy"`
	ImageMediaID     *uuid.UUID `json:"image_media_id"`
	Position         int32      `json:"position"`
	HSCode           string     `json:"hs_code"`
	CountryOfOrigin  *string    `json:"country_of_origin"`
	Version          int32      `json:"version"`
}

type MediaView struct {
	ID          uuid.UUID  `json:"id"`
	Kind        string     `json:"kind"`
	AssetID     *uuid.UUID `json:"asset_id,omitempty"`
	ExternalURL *string    `json:"external_url,omitempty"`
	Alt         string     `json:"alt"`
	Position    int32      `json:"position"`
	URL         string     `json:"url,omitempty"`     // original / poster
	Preview     string     `json:"preview,omitempty"` // small rendition for lists
	Status      string     `json:"status,omitempty"`  // processing | ready | failed
	Model       *ModelView `json:"model,omitempty"`   // 3D models (specs-v2/68)
}

type CollectionRef struct {
	ID     uuid.UUID `json:"id"`
	Title  string    `json:"title"`
	Handle string    `json:"handle"`
	Kind   string    `json:"kind"`
}

type Product struct {
	ID             uuid.UUID       `json:"id"`
	Title          string          `json:"title"`
	Handle         string          `json:"handle"`
	BodyHTML       string          `json:"body_html"`
	Status         string          `json:"status"`
	ProductType    string          `json:"product_type"`
	Vendor         string          `json:"vendor"`
	CategoryID     *string         `json:"category_id"`
	TemplateSuffix string          `json:"template_suffix"`
	SEOTitle       string          `json:"seo_title"`
	SEODescription string          `json:"seo_description"`
	Published      bool            `json:"published"`
	PublishedAt    *time.Time      `json:"published_at"`
	PublishAt      *time.Time      `json:"publish_at"`
	UnpublishAt    *time.Time      `json:"unpublish_at"`
	GiftCard       bool            `json:"gift_card"`
	Tags           []string        `json:"tags"`
	Options        []OptionView    `json:"options"`
	Variants       []VariantView   `json:"variants"`
	Media          []MediaView     `json:"media"`
	Collections    []CollectionRef `json:"collections"`
	Channels       []string        `json:"channels"`
	Currency       string          `json:"currency"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	Version        int32           `json:"version"`
	// CombinedListingRole: parent or child of a combined listing family
	// (specs-v2/64; the family is at /products/{id}/combined-listing).
	CombinedListingRole *string `json:"combined_listing_role"`
}

// ---------- validation ----------

type normalized struct {
	in       ProductInput
	status   catalogdb.ProductStatus
	options  []OptionInput
	variants []catalogdb.Variant // without ids/positions resolved for updates
	inputIDs []*uuid.UUID
	tags     []string
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

func normalizeTags(tags []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range tags {
		t = clean(t, 255)
		if t == "" || seen[strings.ToLower(t)] {
			continue
		}
		seen[strings.ToLower(t)] = true
		out = append(out, t)
	}
	if len(out) > MaxTags {
		return nil, fieldErr("tags", "too_many", fmt.Sprintf("A product can have at most %d tags.", MaxTags))
	}
	slices.Sort(out)
	return out, nil
}

func (s *Service) normalize(ctx context.Context, in ProductInput, existingCost map[uuid.UUID]*int64) (normalized, error) {
	currency := current(ctx).Currency
	n := normalized{in: in}
	in.Title = clean(in.Title, 255)
	if in.Title == "" {
		return n, fieldErr("title", "required", "Enter a title.")
	}
	in.Handle = strings.ToLower(strings.TrimSpace(in.Handle))
	if in.Handle == "" {
		in.Handle = store.Slugify(in.Title)
		if in.Handle == "" {
			in.Handle = "product"
		}
	}
	if !handleRe.MatchString(in.Handle) || len(in.Handle) > 255 {
		return n, fieldErr("handle", "invalid", "Use lowercase letters, numbers and hyphens.")
	}
	if len(in.BodyHTML) > MaxBodyHTML {
		return n, fieldErr("body_html", "too_long", "The description is too long.")
	}
	in.BodyHTML = SanitizeHTML(in.BodyHTML)
	switch in.Status {
	case "":
		n.status = catalogdb.ProductStatusDraft
	case "active", "draft", "archived", "unlisted":
		n.status = catalogdb.ProductStatus(in.Status)
	default:
		return n, fieldErr("status", "invalid", "Status must be active, draft, archived or unlisted.")
	}
	in.ProductType, in.Vendor = clean(in.ProductType, 255), clean(in.Vendor, 255)
	in.SEOTitle, in.SEODescription = clean(in.SEOTitle, maxSEOTitle), clean(in.SEODescription, maxSEODescription)
	in.TemplateSuffix = strings.TrimSpace(in.TemplateSuffix)
	if in.TemplateSuffix != "" && !regexp1.MatchString(in.TemplateSuffix) {
		return n, fieldErr("template_suffix", "invalid", "Template names use lowercase letters, numbers, - and _.")
	}
	if in.CategoryID != nil && *in.CategoryID == "" {
		in.CategoryID = nil
	}
	var err error
	if n.tags, err = normalizeTags(in.Tags); err != nil {
		return n, err
	}

	// Options.
	if len(in.Options) > MaxOptions {
		return n, fieldErr("options", "too_many", fmt.Sprintf("A product can have at most %d options.", MaxOptions))
	}
	names := map[string]bool{}
	for i := range in.Options {
		o := &in.Options[i]
		o.Name = clean(o.Name, 255)
		if o.Name == "" {
			return n, fieldErr(fmt.Sprintf("options[%d].name", i), "required", "Enter an option name.")
		}
		if names[strings.ToLower(o.Name)] {
			return n, fieldErr(fmt.Sprintf("options[%d].name", i), "duplicate", "Option names must be different.")
		}
		names[strings.ToLower(o.Name)] = true
		if len(o.Values) == 0 || len(o.Values) > MaxOptionValues {
			return n, fieldErr(fmt.Sprintf("options[%d].values", i), "count", "Each option needs 1 to 255 values.")
		}
		seen := map[string]bool{}
		for j := range o.Values {
			v := &o.Values[j]
			v.Value = clean(v.Value, 255)
			if v.Value == "" || seen[strings.ToLower(v.Value)] {
				return n, fieldErr(fmt.Sprintf("options[%d].values[%d]", i, j), "invalid", "Option values must be filled in and different.")
			}
			seen[strings.ToLower(v.Value)] = true
			if v.SwatchColor != nil && !colorRe.MatchString(*v.SwatchColor) {
				return n, fieldErr(fmt.Sprintf("options[%d].values[%d].swatch_color", i, j), "invalid", "Colours look like #1a2b3c.")
			}
		}
	}
	n.options = in.Options

	// Variants.
	if len(in.Variants) == 0 {
		if len(in.Options) > 0 {
			return n, fieldErr("variants", "required", "Add at least one variant.")
		}
		in.Variants = []VariantInput{{Price: "0"}}
	}
	if len(in.Options) == 0 && len(in.Variants) > 1 {
		return n, fieldErr("variants", "too_many", "Add options to create more than one variant.")
	}
	if len(in.Variants) > MaxVariants {
		return n, fieldErr("variants", "too_many", fmt.Sprintf("A product can have at most %d variants.", MaxVariants))
	}
	combos := map[string]bool{}
	for i, vi := range in.Variants {
		f := func(name string) string { return fmt.Sprintf("variants[%d].%s", i, name) }
		v := catalogdb.Variant{Position: int32(i + 1)} //nolint:gosec // bounded by MaxVariants
		if len(in.Options) == 0 {
			v.Title = DefaultTitle
		} else {
			if len(vi.Options) != len(in.Options) {
				return n, fieldErr(f("options"), "mismatch", "Each variant needs one value per option.")
			}
			vals := make([]string, len(vi.Options))
			for k, val := range vi.Options {
				val = strings.TrimSpace(val)
				if !slices.ContainsFunc(in.Options[k].Values, func(o OptionValueInput) bool { return o.Value == val }) {
					return n, fieldErr(f("options"), "unknown_value", fmt.Sprintf("%q is not a value of %s.", val, in.Options[k].Name))
				}
				vals[k] = val
			}
			key := strings.ToLower(strings.Join(vals, "\x00"))
			if combos[key] {
				return n, fieldErr(f("options"), "duplicate", "Two variants have the same options.")
			}
			combos[key] = true
			v.Title = strings.Join(vals, " / ")
			v.Option1 = &vals[0]
			if len(vals) > 1 {
				v.Option2 = &vals[1]
			}
			if len(vals) > 2 {
				v.Option3 = &vals[2]
			}
		}
		if v.Price, err = parsePrice(f("price"), cmpOr(vi.Price, "0"), currency); err != nil {
			return n, err
		}
		if v.CompareAtPrice, err = parseOptPrice(f("compare_at_price"), vi.CompareAtPrice, currency); err != nil {
			return n, err
		}
		if canSeeCost(ctx) {
			if v.Cost, err = parseOptPrice(f("cost"), vi.Cost, currency); err != nil {
				return n, err
			}
		} else if vi.ID != nil {
			v.Cost = existingCost[*vi.ID] // can't see it, can't change it
		}
		v.Sku, v.Barcode = clean(vi.SKU, 255), clean(vi.Barcode, 255)
		v.Taxable, v.RequiresShipping = true, !in.GiftCard
		if vi.Taxable != nil {
			v.Taxable = *vi.Taxable
		}
		if vi.RequiresShipping != nil {
			v.RequiresShipping = *vi.RequiresShipping
		}
		v.TaxCode, v.HsCode = clean(vi.TaxCode, 64), clean(vi.HSCode, 16)
		v.WeightUnit = cmpOr(vi.WeightUnit, "kg")
		if v.WeightGrams, err = toGrams(vi.Weight, v.WeightUnit); err != nil {
			return n, fieldErr(f("weight"), "invalid", "Enter a valid weight.")
		}
		switch vi.InventoryPolicy {
		case "", "deny":
			v.InventoryPolicy = catalogdb.InventoryPolicyDeny
		case "continue":
			v.InventoryPolicy = catalogdb.InventoryPolicyContinue
		default:
			return n, fieldErr(f("inventory_policy"), "invalid", "Inventory policy must be deny or continue.")
		}
		if vi.CountryOfOrigin != nil && *vi.CountryOfOrigin != "" {
			c := strings.ToUpper(*vi.CountryOfOrigin)
			if len(c) != 2 {
				return n, fieldErr(f("country_of_origin"), "invalid", "Use a 2-letter country code.")
			}
			v.CountryOfOrigin = &c
		}
		v.ImageMediaID = vi.ImageMediaID
		for k, iq := range vi.InventoryQuantities {
			if iq.Available < 0 || iq.Available > 1_000_000_000 || iq.LocationID == uuid.Nil {
				return n, fieldErr(fmt.Sprintf("variants[%d].inventory_quantities[%d]", i, k), "invalid", "Enter a quantity of 0 or more for a location.")
			}
		}
		n.variants = append(n.variants, v)
		n.inputIDs = append(n.inputIDs, vi.ID)
	}
	n.in = in
	return n, nil
}

var (
	regexp1 = regexpMust(`^[a-z0-9_-]{1,64}$`)
	colorRe = regexpMust(`^#[0-9a-fA-F]{6}$`)
)

func cmpOr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func optionsSnapshot(opts []OptionInput) []byte {
	type snap struct {
		Name   string   `json:"name"`
		Values []string `json:"values"`
	}
	out := make([]snap, len(opts))
	for i, o := range opts {
		out[i].Name = o.Name
		for _, v := range o.Values {
			out[i].Values = append(out[i].Values, v.Value)
		}
	}
	raw, _ := json.Marshal(out)
	return raw
}

// ---------- create / update ----------

// Create adds a product with its options and variants atomically.
func (s *Service) Create(ctx context.Context, in ProductInput) (Product, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return Product{}, err
	}
	n, err := s.normalize(ctx, in, nil)
	if err != nil {
		return Product{}, err
	}
	id := ids.New()
	err = s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		handle, err := uniqueHandle(ctx, q, n.in.Handle, id, in.Handle != "")
		if err != nil {
			return err
		}
		published := publishedAt(nil, n.in.Published, n.status)
		p, err := q.InsertProduct(ctx, catalogdb.InsertProductParams{StoreID: tx.StoreID(), ID: id, Title: n.in.Title, Handle: handle,
			BodyHtml: n.in.BodyHTML, Status: n.status, ProductType: n.in.ProductType, Vendor: n.in.Vendor, CategoryID: n.in.CategoryID,
			TemplateSuffix: n.in.TemplateSuffix, SeoTitle: n.in.SEOTitle, SeoDescription: n.in.SEODescription, PublishedAt: published,
			PublishAt: n.in.PublishAt, GiftCard: n.in.GiftCard, Options: optionsSnapshot(n.options)})
		if err != nil {
			return categoryErr(err)
		}
		if err := s.writeChildren(ctx, tx, q, p, n, nil); err != nil {
			return err
		}
		if err := setUnpublishAt(ctx, tx, p.ID, n.in.PublishAt, n.in.UnpublishAt); err != nil {
			return err
		}
		if err := s.writeMetafields(ctx, tx, q, "product", p.ID, n.in.Metafields, "metafields"); err != nil {
			return err
		}
		if err := s.setChannel(ctx, tx, q, p.ID, published != nil); err != nil {
			return err
		}
		if n.in.CollectionIDs != nil {
			if err := s.setManualCollections(ctx, tx, q, p.ID, *n.in.CollectionIDs); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "product.created", ResourceType: resourceProduct, ResourceID: id.String(),
			Metadata: map[string]any{"title": p.Title, "variants": len(n.variants)}}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "product.created", outbox.Resource{Type: resourceProduct, ID: id.String()}, nil)
	})
	if err != nil {
		return Product{}, err
	}
	return s.Get(ctx, id)
}

// Update replaces the product's editable state. Variants keep their ids (and
// inventory) when the input carries them; variants missing from the input
// are deleted. All or nothing (specs 08 §11).
func (s *Service) Update(ctx context.Context, id uuid.UUID, in ProductInput) (Product, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return Product{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		cur, err := q.GetProductForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrVersionConflict
		}
		existing, err := q.ProductVariants(ctx, id)
		if err != nil {
			return err
		}
		costs := map[uuid.UUID]*int64{}
		for _, v := range existing {
			costs[v.ID] = v.Cost
		}
		n, err := s.normalize(ctx, in, costs)
		if err != nil {
			return err
		}
		handle, err := uniqueHandle(ctx, q, n.in.Handle, id, true)
		if err != nil {
			return err
		}
		published := publishedAt(cur.PublishedAt, n.in.Published, n.status)
		p, err := q.UpdateProduct(ctx, catalogdb.UpdateProductParams{ID: id, Title: n.in.Title, Handle: handle, BodyHtml: n.in.BodyHTML,
			Status: n.status, ProductType: n.in.ProductType, Vendor: n.in.Vendor, CategoryID: n.in.CategoryID,
			TemplateSuffix: n.in.TemplateSuffix, SeoTitle: n.in.SEOTitle, SeoDescription: n.in.SEODescription, PublishedAt: published,
			PublishAt: n.in.PublishAt, GiftCard: n.in.GiftCard, Options: optionsSnapshot(n.options), Version: in.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrVersionConflict
		}
		if err != nil {
			return categoryErr(err)
		}
		if err := s.writeChildren(ctx, tx, q, p, n, existing); err != nil {
			return err
		}
		if err := setUnpublishAt(ctx, tx, p.ID, n.in.PublishAt, n.in.UnpublishAt); err != nil {
			return err
		}
		if err := s.writeMetafields(ctx, tx, q, "product", p.ID, n.in.Metafields, "metafields"); err != nil {
			return err
		}
		if err := s.setChannel(ctx, tx, q, p.ID, published != nil); err != nil {
			return err
		}
		if n.in.CollectionIDs != nil {
			if err := s.setManualCollections(ctx, tx, q, p.ID, *n.in.CollectionIDs); err != nil {
				return err
			}
		}
		changes := audit.Diff(productAuditView(cur), productAuditView(p))
		meta := map[string]any{"variants": len(n.variants)}
		if cur.Handle != p.Handle {
			meta["previous_handle"] = cur.Handle
			if err := s.handleMoved(ctx, tx, storelinks.ProductPath(""), cur.Handle, p.Handle); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "product.updated", ResourceType: resourceProduct, ResourceID: id.String(),
			Changes: changes, Metadata: meta}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "product.updated", outbox.Resource{Type: resourceProduct, ID: id.String()},
			map[string]any{"previous_handle": cur.Handle})
	})
	if err != nil {
		return Product{}, err
	}
	return s.Get(ctx, id)
}

// productAuditView: the audited fields (not the options snapshot or bodies).
func productAuditView(p catalogdb.Product) map[string]any {
	return map[string]any{"title": p.Title, "handle": p.Handle, "status": p.Status, "product_type": p.ProductType,
		"vendor": p.Vendor, "category_id": p.CategoryID, "template_suffix": p.TemplateSuffix, "seo_title": p.SeoTitle,
		"seo_description": p.SeoDescription, "published": p.PublishedAt != nil, "publish_at": p.PublishAt, "gift_card": p.GiftCard,
		"description_changed": len(p.BodyHtml)}
}

func categoryErr(err error) error {
	var pg interface{ SQLState() string }
	if errors.As(err, &pg) && pg.SQLState() == "23503" {
		return fieldErr("category_id", "unknown", "Unknown product category.")
	}
	if isUnique(err, "products_handle_idx") {
		return fieldErr("handle", "taken", "Another product already uses this handle.")
	}
	return err
}

// publishedAt decides online-store visibility: drafts and archived products
// are never published; otherwise keep the first publication time.
func publishedAt(cur *time.Time, want *bool, status catalogdb.ProductStatus) *time.Time {
	if status == catalogdb.ProductStatusDraft || status == catalogdb.ProductStatusArchived {
		return nil
	}
	pub := cur != nil
	if want != nil {
		pub = *want
	} else if cur == nil {
		pub = true // new active product: published by default (Sooquna behaviour)
	}
	if !pub {
		return nil
	}
	if cur != nil {
		return cur
	}
	now := time.Now().UTC()
	return &now
}

func uniqueHandle(ctx context.Context, q *catalogdb.Queries, base string, self uuid.UUID, explicit bool) (string, error) {
	h := base
	for i := 1; i < 50; i++ {
		taken, err := q.HandleTaken(ctx, catalogdb.HandleTakenParams{Handle: h, ID: self})
		if err != nil {
			return "", err
		}
		if !taken {
			return h, nil
		}
		if explicit {
			return "", fieldErr("handle", "taken", "Another product already uses this handle.")
		}
		h = fmt.Sprintf("%s-%d", strings.TrimRight(base[:min(len(base), 240)], "-"), i+1)
	}
	return base + "-" + ids.New().String()[:8], nil
}

// writeChildren replaces tags and options, and reconciles variants.
func (s *Service) writeChildren(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, p catalogdb.Product, n normalized, existing []catalogdb.Variant) error {
	sid := tx.StoreID()
	if err := q.ReplaceTags(ctx, catalogdb.ReplaceTagsParams{StoreID: sid, ProductID: p.ID, Tags: n.tags}); err != nil {
		return err
	}
	if err := q.DeleteOptions(ctx, p.ID); err != nil {
		return err
	}
	for i, o := range n.options {
		oid := ids.New()
		if err := q.InsertOption(ctx, catalogdb.InsertOptionParams{StoreID: sid, ID: oid, ProductID: p.ID, Position: int16(i + 1), Name: o.Name}); err != nil { //nolint:gosec // <= 3
			return err
		}
		for j, v := range o.Values {
			if err := q.InsertOptionValue(ctx, catalogdb.InsertOptionValueParams{StoreID: sid, ID: ids.New(), OptionID: oid,
				Position: int32(j + 1), Value: v.Value, SwatchColor: v.SwatchColor, SwatchAssetID: v.SwatchAssetID}); err != nil { //nolint:gosec // bounded
				return err
			}
		}
	}

	// The media list first, so variants can point at what it adds.
	var order []uuid.UUID
	if n.in.Media != nil {
		var err error
		if order, err = s.syncMedia(ctx, tx, q, p.ID, *n.in.Media); err != nil {
			return err
		}
	} else if existing != nil {
		ms, err := q.ProductMedia(ctx, p.ID)
		if err != nil {
			return err
		}
		for _, m := range ms {
			order = append(order, m.ID)
		}
	}
	// Media referenced by variants must belong to this product.
	mediaIDs := map[uuid.UUID]bool{}
	for _, id := range order {
		mediaIDs[id] = true
	}
	for i := range n.variants {
		if i >= len(n.in.Variants) || n.in.Variants[i].ImagePosition == nil {
			continue
		}
		pos := *n.in.Variants[i].ImagePosition
		if pos < 1 || pos > len(order) {
			return fieldErr(fmt.Sprintf("variants[%d].image_position", i), "invalid",
				fmt.Sprintf("Use a position in the product's media list (1 to %d).", len(order)))
		}
		n.variants[i].ImageMediaID = &order[pos-1]
	}
	byID := map[uuid.UUID]catalogdb.Variant{}
	for _, v := range existing {
		byID[v.ID] = v
	}
	// Variants leaving the product: inventory writes their stock off in the
	// ledger first (deleting the variant cascades to its inventory item).
	kept := map[uuid.UUID]bool{}
	for _, id := range n.inputIDs {
		if id != nil {
			kept[*id] = true
		}
	}
	var leaving []uuid.UUID
	for _, v := range existing {
		if !kept[v.ID] && v.InventoryItemID != nil {
			leaving = append(leaving, *v.InventoryItemID)
		}
	}
	if h := s.inventoryHooks(); h != nil && len(leaving) > 0 {
		if err := h.VariantsDeleted(ctx, tx, leaving); err != nil {
			return err
		}
	}
	if len(existing) > 0 {
		if err := q.ClearVariantOptions(ctx, p.ID); err != nil {
			return err
		}
	}
	keep := []uuid.UUID{}
	var created []VariantRef
	for i, v := range n.variants {
		if v.ImageMediaID != nil && !mediaIDs[*v.ImageMediaID] {
			v.ImageMediaID = nil
		}
		if id := n.inputIDs[i]; id != nil {
			if _, ok := byID[*id]; !ok {
				return fieldErr(fmt.Sprintf("variants[%d].id", i), "unknown", "This variant doesn't belong to the product.")
			}
			_, err := q.UpdateVariant(ctx, catalogdb.UpdateVariantParams{ID: *id, ProductID: p.ID, Title: v.Title, Option1: v.Option1,
				Option2: v.Option2, Option3: v.Option3, Sku: v.Sku, Barcode: v.Barcode, Price: v.Price, CompareAtPrice: v.CompareAtPrice,
				Cost: v.Cost, Taxable: v.Taxable, TaxCode: v.TaxCode, RequiresShipping: v.RequiresShipping, WeightGrams: v.WeightGrams,
				WeightUnit: v.WeightUnit, InventoryPolicy: v.InventoryPolicy, ImageMediaID: v.ImageMediaID, Position: v.Position,
				HsCode: v.HsCode, CountryOfOrigin: v.CountryOfOrigin})
			if err != nil {
				return err
			}
			if err := s.variantMetafields(ctx, tx, q, n, i, *id); err != nil {
				return err
			}
			keep = append(keep, *id)
			continue
		}
		vid := ids.New()
		_, err := q.InsertVariant(ctx, catalogdb.InsertVariantParams{StoreID: sid, ID: vid, ProductID: p.ID, Title: v.Title,
			Option1: v.Option1, Option2: v.Option2, Option3: v.Option3, Sku: v.Sku, Barcode: v.Barcode, Price: v.Price,
			CompareAtPrice: v.CompareAtPrice, Cost: v.Cost, Taxable: v.Taxable, TaxCode: v.TaxCode, RequiresShipping: v.RequiresShipping,
			WeightGrams: v.WeightGrams, WeightUnit: v.WeightUnit, InventoryPolicy: v.InventoryPolicy, ImageMediaID: v.ImageMediaID,
			Position: v.Position, HsCode: v.HsCode, CountryOfOrigin: v.CountryOfOrigin})
		if err != nil {
			return err
		}
		if err := s.variantMetafields(ctx, tx, q, n, i, vid); err != nil {
			return err
		}
		keep = append(keep, vid)
		ref := VariantRef{VariantID: vid, ProductID: p.ID, SKU: v.Sku, Tracked: !n.in.GiftCard}
		if i < len(n.in.Variants) {
			if t := n.in.Variants[i].InventoryTracked; t != nil {
				ref.Tracked = *t
			}
			if ref.Tracked {
				ref.Quantities = n.in.Variants[i].InventoryQuantities
			}
		}
		created = append(created, ref)
	}
	if _, err := q.DeleteVariantsExcept(ctx, catalogdb.DeleteVariantsExceptParams{ProductID: p.ID, Keep: keep}); err != nil {
		return err
	}
	if h := s.inventoryHooks(); h != nil && len(created) > 0 {
		if err := h.VariantsCreated(ctx, tx, created); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) setChannel(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, id uuid.UUID, published bool) error {
	if published {
		return q.SetPublication(ctx, catalogdb.SetPublicationParams{StoreID: tx.StoreID(), ResourceType: resourceProduct, ResourceID: id, Channel: channelOnline})
	}
	return q.RemovePublication(ctx, catalogdb.RemovePublicationParams{ResourceType: resourceProduct, ResourceID: id, Channel: channelOnline})
}

// ---------- read ----------

func (s *Service) Get(ctx context.Context, id uuid.UUID) (Product, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return Product{}, err
	}
	var out Product
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		p, err := q.GetProduct(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out, err = s.load(ctx, tx, q, p)
		return err
	})
	return out, err
}

func (s *Service) load(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, p catalogdb.Product) (Product, error) {
	currency := current(ctx).Currency
	out := Product{ID: p.ID, Title: p.Title, Handle: p.Handle, BodyHTML: p.BodyHtml, Status: string(p.Status), ProductType: p.ProductType,
		Vendor: p.Vendor, CategoryID: p.CategoryID, TemplateSuffix: p.TemplateSuffix, SEOTitle: p.SeoTitle, SEODescription: p.SeoDescription,
		Published: p.PublishedAt != nil, PublishedAt: p.PublishedAt, PublishAt: p.PublishAt, UnpublishAt: p.UnpublishAt, GiftCard: p.GiftCard, Currency: currency,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, Version: p.Version, CombinedListingRole: p.CombinedListingRole,
		Tags: []string{}, Options: []OptionView{}, Variants: []VariantView{}, Media: []MediaView{}, Collections: []CollectionRef{}, Channels: []string{}}
	var err error
	if out.Tags, err = q.ProductTags(ctx, p.ID); err != nil {
		return out, err
	}
	opts, err := q.ProductOptions(ctx, p.ID)
	if err != nil {
		return out, err
	}
	vals, err := q.ProductOptionValues(ctx, p.ID)
	if err != nil {
		return out, err
	}
	for _, o := range opts {
		ov := OptionView{ID: o.ID, Name: o.Name, Position: o.Position, Values: []OptionValueInput{}}
		for _, v := range vals {
			if v.OptionID == o.ID {
				ov.Values = append(ov.Values, OptionValueInput{Value: v.Value, SwatchColor: v.SwatchColor, SwatchAssetID: v.SwatchAssetID})
			}
		}
		out.Options = append(out.Options, ov)
	}
	vs, err := q.ProductVariants(ctx, p.ID)
	if err != nil {
		return out, err
	}
	cost := canSeeCost(ctx)
	tracked := map[uuid.UUID]bool{}
	if rows, err := tx.Query(ctx, `SELECT id, tracked FROM inventory_items WHERE variant_id = ANY(SELECT id FROM variants WHERE product_id = $1)`, p.ID); err == nil {
		for rows.Next() {
			var id uuid.UUID
			var t bool
			if rows.Scan(&id, &t) == nil {
				tracked[id] = t
			}
		}
		rows.Close()
	}
	for _, v := range vs {
		vv := variantView(v, currency, cost)
		if v.InventoryItemID != nil {
			if t, ok := tracked[*v.InventoryItemID]; ok {
				vv.InventoryTracked = &t
			}
		}
		out.Variants = append(out.Variants, vv)
	}
	if out.Media, err = s.mediaViews(ctx, tx, q, p.ID); err != nil {
		return out, err
	}
	cols, err := q.CollectionsOfProduct(ctx, p.ID)
	if err != nil {
		return out, err
	}
	for _, c := range cols {
		out.Collections = append(out.Collections, CollectionRef{ID: c.ID, Title: c.Title, Handle: c.Handle, Kind: string(c.Kind)})
	}
	if out.Channels, err = q.PublicationsOf(ctx, catalogdb.PublicationsOfParams{ResourceType: resourceProduct, ResourceID: p.ID}); err != nil {
		return out, err
	}
	return out, nil
}

func variantView(v catalogdb.Variant, currency string, cost bool) VariantView {
	opts := []string{}
	for _, o := range []*string{v.Option1, v.Option2, v.Option3} {
		if o != nil {
			opts = append(opts, *o)
		}
	}
	vv := VariantView{ID: v.ID, Title: v.Title, Options: opts, SKU: v.Sku, Barcode: v.Barcode, Price: formatPrice(v.Price, currency),
		CompareAtPrice: formatOptPrice(v.CompareAtPrice, currency), Taxable: v.Taxable, TaxCode: v.TaxCode,
		RequiresShipping: v.RequiresShipping, Weight: fromGrams(v.WeightGrams, v.WeightUnit), WeightUnit: v.WeightUnit,
		WeightGrams: v.WeightGrams, InventoryItemID: v.InventoryItemID, InventoryPolicy: string(v.InventoryPolicy),
		ImageMediaID: v.ImageMediaID, Position: v.Position, HSCode: v.HsCode, CountryOfOrigin: v.CountryOfOrigin, Version: v.Version}
	if cost {
		vv.Cost = formatOptPrice(v.Cost, currency)
	}
	return vv
}

// ---------- delete / duplicate ----------

// Delete soft-deletes (orders keep their line snapshots, specs 08 §1).
func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.ProductsDelete); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		return s.deleteOne(ctx, tx, q, id)
	})
}

func (s *Service) deleteOne(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, id uuid.UUID) error {
	p, err := q.SoftDeleteProduct(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := q.DeletePublicationsOf(ctx, catalogdb.DeletePublicationsOfParams{ResourceType: resourceProduct, ResourceID: id}); err != nil {
		return err
	}
	cols, err := q.CollectionsOfProduct(ctx, id)
	if err != nil {
		return err
	}
	for _, c := range cols {
		if err := q.RefreshCollectionCount(ctx, c.ID); err != nil {
			return err
		}
	}
	// The product is gone for good: its media rows go too (they'd keep its
	// files from being purged), and the files nothing else uses with them.
	if _, err := tx.Exec(ctx, `DELETE FROM product_media WHERE product_id = $1`, id); err != nil {
		return err
	}
	if err := media.SetReferences(ctx, tx, resourceProduct, id.String(), nil); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "product.deleted", ResourceType: resourceProduct, ResourceID: id.String(),
		Metadata: map[string]any{"title": p.Title}}); err != nil {
		return err
	}
	return s.events.Emit(ctx, tx, "product.deleted", outbox.Resource{Type: resourceProduct, ID: id.String()}, nil)
}

type DuplicateInput struct {
	Title         string `json:"title"`
	IncludeMedia  bool   `json:"include_media"`
	CopyInventory bool   `json:"copy_inventory"` // module 09
	Status        string `json:"status"`
}

// Duplicate copies a product as a new draft (variants get new ids; SKUs are
// kept, barcodes cleared since they identify one physical item).
func (s *Service) Duplicate(ctx context.Context, id uuid.UUID, in DuplicateInput) (Product, error) {
	src, err := s.Get(ctx, id)
	if err != nil {
		return Product{}, err
	}
	pin := ProductInput{Title: cmpOr(in.Title, "Copy of "+src.Title), BodyHTML: src.BodyHTML, Status: cmpOr(in.Status, "draft"),
		ProductType: src.ProductType, Vendor: src.Vendor, CategoryID: src.CategoryID, TemplateSuffix: src.TemplateSuffix,
		SEOTitle: src.SEOTitle, SEODescription: src.SEODescription, GiftCard: src.GiftCard, Tags: src.Tags}
	for _, o := range src.Options {
		pin.Options = append(pin.Options, OptionInput{Name: o.Name, Values: o.Values})
	}
	for _, v := range src.Variants {
		tx, rs := v.Taxable, v.RequiresShipping
		pin.Variants = append(pin.Variants, VariantInput{Options: v.Options, SKU: v.SKU, Price: v.Price, CompareAtPrice: v.CompareAtPrice,
			Cost: v.Cost, Taxable: &tx, TaxCode: v.TaxCode, RequiresShipping: &rs, Weight: v.Weight, WeightUnit: v.WeightUnit,
			InventoryPolicy: v.InventoryPolicy, HSCode: v.HSCode, CountryOfOrigin: v.CountryOfOrigin})
	}
	manual := []uuid.UUID{}
	for _, c := range src.Collections {
		if c.Kind == "manual" {
			manual = append(manual, c.ID)
		}
	}
	pin.CollectionIDs = &manual
	dup, err := s.Create(ctx, pin)
	if err != nil || !in.IncludeMedia {
		return dup, err
	}
	for _, m := range src.Media {
		if m.AssetID != nil {
			in := MediaInput{AssetID: m.AssetID, Alt: m.Alt}
			if m.Model != nil {
				in.USDZAssetID = m.Model.USDZAssetID
			}
			if _, err := s.AttachMedia(ctx, dup.ID, in); err != nil {
				return dup, err
			}
		} else if m.ExternalURL != nil {
			if _, err := s.AttachMedia(ctx, dup.ID, MediaInput{ExternalURL: *m.ExternalURL, Alt: m.Alt}); err != nil {
				return dup, err
			}
		}
	}
	return s.Get(ctx, dup.ID)
}

// variantMetafields sets the metafields given with variant i.
func (s *Service) variantMetafields(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, n normalized, i int, id uuid.UUID) error {
	if i >= len(n.in.Variants) {
		return nil
	}
	return s.writeMetafields(ctx, tx, q, "variant", id, n.in.Variants[i].Metafields, fmt.Sprintf("variants[%d].metafields", i))
}
