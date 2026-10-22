package catalog

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// One variant at a time (price and stock sync, adding a size): each call is
// a read-modify-write of the product through Update, so every product rule
// (option combinations, inventory, version) applies unchanged.

var ErrVariantNotFound = errs.NotFound("variant_not_found", "Variant not found.")

// VariantWithProduct is a variant with the product it belongs to.
type VariantWithProduct struct {
	VariantView
	ProductID uuid.UUID `json:"product_id"`
}

// VariantPatch changes one variant: fields left out stay as they are.
type VariantPatch struct {
	SKU              *string          `json:"sku"`
	Barcode          *string          `json:"barcode"`
	Price            *string          `json:"price"`
	CompareAtPrice   *string          `json:"compare_at_price"` // "" clears it
	Cost             *string          `json:"cost"`
	Taxable          *bool            `json:"taxable"`
	TaxCode          *string          `json:"tax_code"`
	RequiresShipping *bool            `json:"requires_shipping"`
	Weight           *float64         `json:"weight"`
	WeightUnit       *string          `json:"weight_unit"`
	InventoryPolicy  *string          `json:"inventory_policy"`
	ImageMediaID     *uuid.UUID       `json:"image_media_id"`
	HSCode           *string          `json:"hs_code"`
	CountryOfOrigin  *string          `json:"country_of_origin"`
	Metafields       []MetafieldInput `json:"metafields,omitempty"`
	// Version, when sent, must be the variant's current one (409 otherwise).
	Version int32 `json:"version,omitempty"`
}

// productOf finds the product a variant belongs to.
func (s *Service) productOf(ctx context.Context, variantID uuid.UUID) (uuid.UUID, error) {
	var pid uuid.UUID
	err := s.inStore(ctx, func(_ db.TenantTx, q *catalogdb.Queries) error {
		v, err := q.GetVariant(ctx, variantID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrVariantNotFound
		}
		pid = v.ProductID
		return err
	})
	return pid, err
}

// GetVariant returns one variant.
func (s *Service) GetVariant(ctx context.Context, id uuid.UUID) (VariantWithProduct, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return VariantWithProduct{}, err
	}
	pid, err := s.productOf(ctx, id)
	if err != nil {
		return VariantWithProduct{}, err
	}
	p, err := s.Get(ctx, pid)
	if err != nil {
		return VariantWithProduct{}, err
	}
	for _, v := range p.Variants {
		if v.ID == id {
			return VariantWithProduct{VariantView: v, ProductID: pid}, nil
		}
	}
	return VariantWithProduct{}, ErrVariantNotFound
}

// UpdateVariant changes one variant's fields.
func (s *Service) UpdateVariant(ctx context.Context, id uuid.UUID, patch VariantPatch) (VariantWithProduct, error) {
	pid, err := s.productOf(ctx, id)
	if err != nil {
		return VariantWithProduct{}, err
	}
	err = s.editProduct(ctx, pid, func(in *ProductInput, p Product) error {
		i := slices.IndexFunc(p.Variants, func(v VariantView) bool { return v.ID == id })
		if i < 0 {
			return ErrVariantNotFound
		}
		if patch.Version != 0 && patch.Version != p.Variants[i].Version {
			return errs.Conflict("version_conflict", "This variant was changed by someone else. Read it again.")
		}
		v := &in.Variants[i]
		set(&v.SKU, patch.SKU)
		set(&v.Barcode, patch.Barcode)
		set(&v.Price, patch.Price)
		if patch.CompareAtPrice != nil {
			v.CompareAtPrice = patch.CompareAtPrice
			if *patch.CompareAtPrice == "" {
				v.CompareAtPrice = nil
			}
		}
		if patch.Cost != nil {
			v.Cost = patch.Cost
		}
		if patch.Taxable != nil {
			v.Taxable = patch.Taxable
		}
		set(&v.TaxCode, patch.TaxCode)
		if patch.RequiresShipping != nil {
			v.RequiresShipping = patch.RequiresShipping
		}
		set(&v.Weight, patch.Weight)
		set(&v.WeightUnit, patch.WeightUnit)
		set(&v.InventoryPolicy, patch.InventoryPolicy)
		if patch.ImageMediaID != nil {
			v.ImageMediaID = patch.ImageMediaID
		}
		set(&v.HSCode, patch.HSCode)
		if patch.CountryOfOrigin != nil {
			v.CountryOfOrigin = patch.CountryOfOrigin
		}
		v.Metafields = patch.Metafields
		return nil
	})
	if err != nil {
		return VariantWithProduct{}, err
	}
	return s.GetVariant(ctx, id)
}

// AddVariant adds a variant to a product. Option values the product doesn't
// have yet are added to its options.
func (s *Service) AddVariant(ctx context.Context, productID uuid.UUID, v VariantInput) (VariantWithProduct, error) {
	if v.ID != nil {
		return VariantWithProduct{}, fieldErr("id", "invalid", "A new variant has no id.")
	}
	var before []uuid.UUID
	err := s.editProduct(ctx, productID, func(in *ProductInput, p Product) error {
		for _, x := range p.Variants {
			before = append(before, x.ID)
		}
		if len(v.Options) != len(in.Options) {
			return fieldErr("options", "invalid", "Give one value for each of the product's options, in order.")
		}
		for i, val := range v.Options {
			o := &in.Options[i]
			if !slices.ContainsFunc(o.Values, func(x OptionValueInput) bool { return x.Value == val }) {
				o.Values = append(o.Values, OptionValueInput{Value: val})
			}
		}
		in.Variants = append(in.Variants, v)
		return nil
	})
	if err != nil {
		return VariantWithProduct{}, err
	}
	p, err := s.Get(ctx, productID)
	if err != nil {
		return VariantWithProduct{}, err
	}
	for _, x := range p.Variants {
		if !slices.Contains(before, x.ID) {
			return VariantWithProduct{VariantView: x, ProductID: productID}, nil
		}
	}
	return VariantWithProduct{}, ErrVariantNotFound
}

// DeleteVariant removes a variant; a product keeps at least one.
func (s *Service) DeleteVariant(ctx context.Context, productID, id uuid.UUID) error {
	return s.editProduct(ctx, productID, func(in *ProductInput, p Product) error {
		i := slices.IndexFunc(p.Variants, func(v VariantView) bool { return v.ID == id })
		if i < 0 {
			return ErrVariantNotFound
		}
		if len(in.Variants) == 1 {
			return errs.Invalid("last_variant", "A product needs at least one variant: delete the product instead.")
		}
		in.Variants = slices.Delete(in.Variants, i, i+1)
		return nil
	})
}

// editProduct reads the product, lets change edit its full input, and saves
// it. A concurrent edit between the read and the save is retried.
func (s *Service) editProduct(ctx context.Context, id uuid.UUID, change func(in *ProductInput, p Product) error) error {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		p, err := s.Get(ctx, id)
		if err != nil {
			return err
		}
		in := inputOf(p)
		if err := change(&in, p); err != nil {
			return err
		}
		_, err = s.Update(ctx, id, in)
		if errors.Is(err, ErrVersionConflict) && attempt < 2 {
			continue
		}
		return err
	}
}

// inputOf is the update input that leaves a product as it is.
func inputOf(p Product) ProductInput {
	pub := p.Published
	in := ProductInput{Title: p.Title, Handle: p.Handle, BodyHTML: p.BodyHTML, Status: p.Status, ProductType: p.ProductType,
		Vendor: p.Vendor, CategoryID: p.CategoryID, TemplateSuffix: p.TemplateSuffix, SEOTitle: p.SEOTitle,
		SEODescription: p.SEODescription, Published: &pub, PublishAt: p.PublishAt, GiftCard: p.GiftCard,
		Tags: p.Tags, Version: p.Version}
	for _, o := range p.Options {
		in.Options = append(in.Options, OptionInput{Name: o.Name, Values: o.Values})
	}
	for _, v := range p.Variants {
		id, taxable, ship := v.ID, v.Taxable, v.RequiresShipping
		in.Variants = append(in.Variants, VariantInput{ID: &id, Options: v.Options, SKU: v.SKU, Barcode: v.Barcode, Price: v.Price,
			CompareAtPrice: v.CompareAtPrice, Cost: v.Cost, Taxable: &taxable, TaxCode: v.TaxCode, RequiresShipping: &ship,
			Weight: v.Weight, WeightUnit: v.WeightUnit, InventoryPolicy: v.InventoryPolicy, ImageMediaID: v.ImageMediaID,
			HSCode: v.HSCode, CountryOfOrigin: v.CountryOfOrigin})
	}
	return in
}

func set[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}
