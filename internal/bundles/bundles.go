// Package bundles is specs-v2/51: products made of other products.
//
//   - A fixed bundle's variants are each made of components (a gift box =
//     1 × Oud 50ml + 2 × Bakhoor). A variant-selectable bundle is the same
//     thing with several bundle variants, each mapped to its own components.
//   - A mix-and-match box ("build your box") is filled by the buyer from a
//     collection or a list of variants, priced by how many go in (3 for
//     100.00, 6 for 180.00). The chosen items ride on the cart line as the
//     hidden property "_items".
//
// Bundles hold no stock: availability is the scarcest component's (SQL
// bundle_available), checkout holds the components' stock, and orders keep
// the bundle as a grouping line with one line per component carrying its
// share of the price (for tax, fulfilment, refunds and reports).
package bundles

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var ErrNotFound = errs.NotFound("product_not_found", "Product not found.")

// ItemsProperty is the cart line property holding a box's chosen variants
// (comma-separated ids; a variant repeats for each one of it).
const ItemsProperty = "_items"

type Service struct {
	tdb     *db.TenantDB
	catalog *catalog.Service
	events  outbox.Emitter
	log     *slog.Logger
}

func NewService(tdb *db.TenantDB, cat *catalog.Service, events outbox.Emitter, log *slog.Logger) *Service {
	return &Service{tdb: tdb, catalog: cat, events: events, log: log}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// ---------- the bundle (admin) ----------

type Component struct {
	VariantID    uuid.UUID `json:"variant_id"`
	ProductID    uuid.UUID `json:"product_id"`
	ProductTitle string    `json:"product_title"`
	VariantTitle string    `json:"variant_title"`
	SKU          string    `json:"sku"`
	Image        string    `json:"image,omitempty"`
	Price        string    `json:"price"`
	Quantity     int       `json:"quantity"`
	Available    *int      `json:"available"` // nil: not limited
}

type BundleVariant struct {
	VariantID  uuid.UUID   `json:"variant_id"`
	Title      string      `json:"title"`
	Price      string      `json:"price"`
	Value      string      `json:"value"`     // the components at their own prices
	Available  *int        `json:"available"` // how many bundles can be sold (nil: not limited)
	Components []Component `json:"components"`
}

type Size struct {
	Count int    `json:"count"`
	Price string `json:"price"`
}

type MixMatch struct {
	CollectionID    *uuid.UUID  `json:"collection_id"`
	CollectionTitle string      `json:"collection_title,omitempty"`
	VariantIDs      []uuid.UUID `json:"variant_ids"`
	Sizes           []Size      `json:"sizes"`
	AllowDuplicates bool        `json:"allow_duplicates"`
}

type Bundle struct {
	ProductID uuid.UUID       `json:"product_id"`
	Kind      string          `json:"kind"` // standard | bundle | mix_match
	Variants  []BundleVariant `json:"variants"`
	MixMatch  *MixMatch       `json:"mix_match"`
}

type size struct {
	Count int   `json:"count"`
	Price int64 `json:"price"`
}

func decimal(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return ""
	}
	return m.Decimal()
}

func (s *Service) Get(ctx context.Context, productID uuid.UUID) (Bundle, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return Bundle{}, err
	}
	var out Bundle
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.load(ctx, tx, productID)
		return err
	})
	return out, err
}

func (s *Service) load(ctx context.Context, tx db.TenantTx, productID uuid.UUID) (Bundle, error) {
	cur := current(ctx).Currency
	out := Bundle{ProductID: productID, Variants: []BundleVariant{}}
	err := tx.QueryRow(ctx, `SELECT kind FROM products WHERE id = $1 AND deleted_at IS NULL`, productID).Scan(&out.Kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT v.id, CASE WHEN v.title = 'Default Title' THEN '' ELSE v.title END, v.price, bundle_available(v.id)
		FROM variants v WHERE v.product_id = $1 ORDER BY v.position`, productID)
	if err != nil {
		return out, err
	}
	type vrow struct {
		id    uuid.UUID
		title string
		price int64
		avail *int
	}
	vs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (vrow, error) {
		var x vrow
		return x, r.Scan(&x.id, &x.title, &x.price, &x.avail)
	})
	if err != nil {
		return out, err
	}
	for _, v := range vs {
		bv := BundleVariant{VariantID: v.id, Title: v.title, Price: decimal(v.price, cur), Components: []Component{}}
		if out.Kind == "bundle" {
			bv.Available = v.avail
		}
		rows, err := tx.Query(ctx, `SELECT c.component_variant_id, c.quantity, bundle_component_available(c.component_variant_id)
			FROM bundle_components c WHERE c.bundle_variant_id = $1 ORDER BY c.position`, v.id)
		if err != nil {
			return out, err
		}
		type crow struct {
			id    uuid.UUID
			qty   int
			avail *int
		}
		cs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (crow, error) {
			var x crow
			return x, r.Scan(&x.id, &x.qty, &x.avail)
		})
		if err != nil {
			return out, err
		}
		var ids []uuid.UUID
		for _, c := range cs {
			ids = append(ids, c.id)
		}
		info, err := s.catalog.CartVariants(ctx, tx, ids)
		if err != nil {
			return out, err
		}
		var value int64
		for _, c := range cs {
			cv := info[c.id]
			value += cv.Price * int64(c.qty)
			bv.Components = append(bv.Components, Component{VariantID: c.id, ProductID: cv.ProductID, ProductTitle: cv.ProductTitle,
				VariantTitle: cv.VariantTitle, SKU: cv.SKU, Image: cv.Image, Price: decimal(cv.Price, cur), Quantity: c.qty, Available: c.avail})
		}
		bv.Value = decimal(value, cur)
		out.Variants = append(out.Variants, bv)
	}
	if out.Kind == "mix_match" {
		mm, err := loadMixMatch(ctx, tx, productID)
		if err != nil {
			return out, err
		}
		if mm != nil {
			m := MixMatch{CollectionID: mm.collection, VariantIDs: mm.variants, AllowDuplicates: mm.duplicates, Sizes: []Size{}}
			for _, z := range mm.sizes {
				m.Sizes = append(m.Sizes, Size{Count: z.Count, Price: decimal(z.Price, cur)})
			}
			if mm.collection != nil {
				_ = tx.QueryRow(ctx, `SELECT title FROM collections WHERE id = $1`, *mm.collection).Scan(&m.CollectionTitle)
			}
			out.MixMatch = &m
		}
	}
	return out, nil
}

type mixMatch struct {
	collection *uuid.UUID
	variants   []uuid.UUID
	sizes      []size
	duplicates bool
}

func loadMixMatch(ctx context.Context, tx db.TenantTx, productID uuid.UUID) (*mixMatch, error) {
	var m mixMatch
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT collection_id, variant_ids, sizes, allow_duplicates FROM mix_match_bundles WHERE product_id = $1`, productID).
		Scan(&m.collection, &m.variants, &raw, &m.duplicates)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(raw, &m.sizes)
	return &m, nil
}

type ComponentInput struct {
	VariantID uuid.UUID `json:"variant_id"`
	Quantity  int       `json:"quantity"`
}

type VariantInput struct {
	VariantID  uuid.UUID        `json:"variant_id"`
	Components []ComponentInput `json:"components"`
}

type MixMatchInput struct {
	CollectionID    *uuid.UUID  `json:"collection_id"`
	VariantIDs      []uuid.UUID `json:"variant_ids"`
	Sizes           []Size      `json:"sizes"`
	AllowDuplicates bool        `json:"allow_duplicates"`
}

type Input struct {
	Kind     string         `json:"kind"`
	Variants []VariantInput `json:"variants"`
	MixMatch *MixMatchInput `json:"mix_match"`
}

// Save makes the product a standard product, a bundle or a box.
func (s *Service) Save(ctx context.Context, productID uuid.UUID, in Input) (Bundle, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return Bundle{}, err
	}
	if !slices.Contains([]string{"standard", "bundle", "mix_match"}, in.Kind) {
		return Bundle{}, fieldErr("kind", "invalid", "Choose a standard product, a bundle or a mix-and-match box.")
	}
	cur := current(ctx).Currency
	var out Bundle
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var giftCard bool
		err := tx.QueryRow(ctx, `SELECT gift_card FROM products WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, productID).Scan(&giftCard)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if giftCard && in.Kind != "standard" {
			return fieldErr("kind", "invalid", "A gift card can't be a bundle.")
		}
		// A product other bundles are made of can't become one itself.
		if in.Kind != "standard" {
			var used bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bundle_components c JOIN variants v ON v.store_id = c.store_id AND v.id = c.component_variant_id
				WHERE v.product_id = $1)`, productID).Scan(&used); err != nil {
				return err
			}
			if used {
				return fieldErr("kind", "in_bundles", "This product is part of other bundles, so it can't be a bundle itself.")
			}
		}
		own := map[uuid.UUID]bool{}
		rows, err := tx.Query(ctx, `SELECT id FROM variants WHERE product_id = $1`, productID)
		if err != nil {
			return err
		}
		vids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, v := range vids {
			own[v] = true
		}
		if _, err := tx.Exec(ctx, `DELETE FROM bundle_components WHERE bundle_variant_id = ANY($1)`, vids); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM mix_match_bundles WHERE product_id = $1`, productID); err != nil {
			return err
		}
		switch in.Kind {
		case "bundle":
			if err := s.saveComponents(ctx, tx, own, in.Variants); err != nil {
				return err
			}
		case "mix_match":
			if err := s.saveMixMatch(ctx, tx, productID, in.MixMatch, cur); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE products SET kind = $2, updated_at = now() WHERE id = $1`, productID, in.Kind); err != nil {
			return err
		}
		// Bundles and boxes keep no stock of their own.
		if in.Kind != "standard" {
			if _, err := tx.Exec(ctx, `UPDATE inventory_items i SET tracked = false FROM variants v
				WHERE v.store_id = i.store_id AND v.inventory_item_id = i.id AND v.product_id = $1`, productID); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "product.bundle_updated", ResourceType: "product", ResourceID: productID.String(),
			Metadata: map[string]any{"kind": in.Kind}}); err != nil {
			return err
		}
		if err := s.events.Emit(ctx, tx, "product.updated", outbox.Resource{Type: "product", ID: productID.String()}, map[string]any{"reason": "bundle"}); err != nil {
			return err
		}
		out, err = s.load(ctx, tx, productID)
		return err
	})
	return out, err
}

func (s *Service) saveComponents(ctx context.Context, tx db.TenantTx, own map[uuid.UUID]bool, list []VariantInput) error {
	if len(list) == 0 {
		return fieldErr("variants", "required", "Add what goes in the bundle.")
	}
	seen := map[uuid.UUID]bool{}
	var all []uuid.UUID
	for _, v := range list {
		for _, c := range v.Components {
			all = append(all, c.VariantID)
		}
	}
	info, err := s.catalog.CartVariants(ctx, tx, all)
	if err != nil {
		return err
	}
	// Components can't be bundles themselves (one level).
	rows, err := tx.Query(ctx, `SELECT v.id FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		WHERE v.id = ANY($1) AND p.kind <> 'standard'`, all)
	if err != nil {
		return err
	}
	nested, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for i, v := range list {
		field := "variants[" + itoa(i) + "]"
		if !own[v.VariantID] || seen[v.VariantID] {
			return fieldErr(field+".variant_id", "invalid", "Choose one of this product's variants.")
		}
		seen[v.VariantID] = true
		if len(v.Components) == 0 || len(v.Components) > 20 {
			return fieldErr(field+".components", "invalid", "Add 1 to 20 items to each bundle option.")
		}
		dup := map[uuid.UUID]bool{}
		for j, c := range v.Components {
			cf := field + ".components[" + itoa(j) + "]"
			cv, ok := info[c.VariantID]
			switch {
			case !ok || own[c.VariantID]:
				return fieldErr(cf+".variant_id", "invalid", "Choose another product's variant.")
			case cv.GiftCard:
				return fieldErr(cf+".variant_id", "invalid", "Gift cards can't go in a bundle.")
			case slices.Contains(nested, c.VariantID):
				return fieldErr(cf+".variant_id", "invalid", "A bundle can't contain another bundle.")
			case dup[c.VariantID]:
				return fieldErr(cf+".variant_id", "duplicate", "Each item once: change its quantity instead.")
			case c.Quantity < 1 || c.Quantity > 100:
				return fieldErr(cf+".quantity", "invalid", "Use a quantity from 1 to 100.")
			}
			dup[c.VariantID] = true
			if _, err := tx.Exec(ctx, `INSERT INTO bundle_components (store_id, bundle_variant_id, component_variant_id, quantity, position)
				VALUES ($1, $2, $3, $4, $5)`, tx.StoreID(), v.VariantID, c.VariantID, c.Quantity, j); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) saveMixMatch(ctx context.Context, tx db.TenantTx, productID uuid.UUID, in *MixMatchInput, cur string) error {
	if in == nil {
		return fieldErr("mix_match", "required", "Set up the box.")
	}
	if in.CollectionID == nil && len(in.VariantIDs) == 0 {
		return fieldErr("mix_match.collection_id", "required", "Choose a collection or products customers pick from.")
	}
	if in.CollectionID != nil {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM collections WHERE id = $1)`, *in.CollectionID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return fieldErr("mix_match.collection_id", "unknown", "That collection doesn't exist.")
		}
	}
	if len(in.Sizes) == 0 || len(in.Sizes) > 10 {
		return fieldErr("mix_match.sizes", "invalid", "Add 1 to 10 box sizes.")
	}
	var sizes []size
	for i, z := range in.Sizes {
		f := "mix_match.sizes[" + itoa(i) + "]"
		m, err := money.Parse(strings.TrimSpace(z.Price), cur)
		if z.Count < 1 || z.Count > 50 {
			return fieldErr(f+".count", "invalid", "A box holds 1 to 50 items.")
		}
		if err != nil || m.Amount <= 0 {
			return fieldErr(f+".price", "invalid", "Enter the box's price.")
		}
		if slices.ContainsFunc(sizes, func(x size) bool { return x.Count == z.Count }) {
			return fieldErr(f+".count", "duplicate", "Each box size once.")
		}
		sizes = append(sizes, size{Count: z.Count, Price: m.Amount})
	}
	slices.SortFunc(sizes, func(a, b size) int { return a.Count - b.Count })
	raw, _ := json.Marshal(sizes)
	vids := in.VariantIDs
	if vids == nil {
		vids = []uuid.UUID{}
	}
	_, err := tx.Exec(ctx, `INSERT INTO mix_match_bundles (store_id, product_id, collection_id, variant_ids, sizes, allow_duplicates)
		VALUES ($1, $2, $3, $4, $5, $6)`, tx.StoreID(), productID, in.CollectionID, vids, raw, in.AllowDuplicates)
	return err
}

func itoa(n int) string { return strconv.Itoa(n) }
