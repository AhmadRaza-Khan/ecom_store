package bundles

import (
	"context"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// Stock is what the stage asks about a box's items.
type Stock interface {
	AvailabilityOf(ctx context.Context, tx db.TenantTx, variantIDs []uuid.UUID) (map[uuid.UUID]inventory.Availability, error)
}

// Stage is the "bundles" pricing stage (after "lines", before "discounts"):
// a bundle line gets its components; a box line gets its price from its
// size and its components from the chosen items, or is reported and
// dropped when the choice isn't valid.
func (s *Service) Stage(stock Stock) checkout.PricingStage {
	return checkout.PricingStageFunc("bundles", func(ctx context.Context, r *checkout.PricingRun) error {
		return s.apply(ctx, r, stock)
	})
}

func (s *Service) apply(ctx context.Context, r *checkout.PricingRun, stock Stock) error {
	out := &r.Out
	if len(out.Lines) == 0 {
		return nil
	}
	var vids []uuid.UUID
	for _, l := range out.Lines {
		vids = append(vids, l.VariantID)
	}
	type info struct {
		kind    string
		product uuid.UUID
		grams   int64
	}
	kinds := map[uuid.UUID]info{}
	rows, err := r.Tx.Query(ctx, `SELECT v.id, p.kind, p.id, v.weight_grams FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		WHERE v.id = ANY($1) AND p.kind <> 'standard'`, vids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		var x info
		if err := rows.Scan(&id, &x.kind, &x.product, &x.grams); err != nil {
			rows.Close()
			return err
		}
		kinds[id] = x
	}
	rows.Close()
	if len(kinds) == 0 {
		return nil
	}
	keep := out.Lines[:0]
	for _, l := range out.Lines {
		k, ok := kinds[l.VariantID]
		if !ok {
			keep = append(keep, l)
			continue
		}
		var comps []part
		switch k.kind {
		case "bundle":
			comps, err = fixedParts(ctx, r.Tx, l.VariantID)
		case "mix_match":
			var price int64
			var problem string
			comps, price, problem, err = s.boxParts(ctx, r.Tx, k.product, l, stock)
			if err == nil && problem != "" {
				out.Problems = append(out.Problems, checkout.Problem{Code: problem, VariantID: l.VariantID, Key: l.Key, Title: l.ProductTitle})
				dropCartLine(r, l.Key, l)
				continue
			}
			if err == nil {
				setPrice(r, &l, price)
			}
		}
		if err != nil {
			return err
		}
		if len(comps) == 0 {
			out.Problems = append(out.Problems, checkout.Problem{Code: "unavailable", VariantID: l.VariantID, Key: l.Key, Title: l.ProductTitle})
			dropCartLine(r, l.Key, l)
			continue
		}
		var ids []uuid.UUID
		for _, c := range comps {
			ids = append(ids, c.variant)
		}
		cvs, err := s.catalog.CartVariants(ctx, r.Tx, ids)
		if err != nil {
			return err
		}
		var grams int64
		ship := false
		l.Components = nil
		for _, c := range comps {
			cv, ok := cvs[c.variant]
			if !ok {
				continue
			}
			q := c.qty * l.Quantity
			l.Components = append(l.Components, componentOf(cv, q))
			grams += cv.WeightGrams * c.qty
			ship = ship || cv.RequiresShipping
		}
		// Weight is the components' unless the bundle sets its own (14).
		if k.grams == 0 && grams > 0 {
			out.TotalWeight += (grams - l.WeightGrams) * l.Quantity
			l.WeightGrams = grams
		}
		if ship && !l.RequiresShipping {
			l.RequiresShipping, out.RequiresShipping = true, true
		}
		keep = append(keep, l)
	}
	out.Lines = keep
	return nil
}

type part struct {
	variant uuid.UUID
	qty     int64 // per bundle
}

func componentOf(cv catalog.CartVariant, q int64) checkout.BundleComponent {
	item := cv.InventoryItemID
	return checkout.BundleComponent{VariantID: cv.VariantID, ProductID: cv.ProductID, ProductTitle: cv.ProductTitle, VariantTitle: cv.VariantTitle,
		SKU: cv.SKU, Image: cv.Image, Quantity: q, UnitPrice: cv.Price, Weight: cv.Price * q, Taxable: cv.Taxable, TaxCode: cv.TaxCode,
		RequiresShipping: cv.RequiresShipping, WeightGrams: cv.WeightGrams, InventoryItemID: item}
}

func fixedParts(ctx context.Context, tx db.TenantTx, variant uuid.UUID) ([]part, error) {
	rows, err := tx.Query(ctx, `SELECT component_variant_id, quantity FROM bundle_components WHERE bundle_variant_id = $1 ORDER BY position`, variant)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (part, error) {
		var p part
		return p, r.Scan(&p.variant, &p.qty)
	})
}

// boxParts reads a box line's chosen items and checks them: the count is
// one of the box sizes, every item is eligible, duplicates only if allowed,
// and there's stock for all of them. It gives the price for that size.
func (s *Service) boxParts(ctx context.Context, tx db.TenantTx, product uuid.UUID, l checkout.PricedLine, stock Stock) ([]part, int64, string, error) {
	mm, err := loadMixMatch(ctx, tx, product)
	if err != nil || mm == nil {
		return nil, 0, "unavailable", err
	}
	var chosen []uuid.UUID
	for _, raw := range strings.Split(l.Properties[ItemsProperty], ",") {
		if id, err := uuid.Parse(strings.TrimSpace(raw)); err == nil {
			chosen = append(chosen, id)
		}
	}
	var price int64 = -1
	for _, z := range mm.sizes {
		if z.Count == len(chosen) {
			price = z.Price
		}
	}
	if price < 0 {
		return nil, 0, "invalid_box", nil
	}
	counts := map[uuid.UUID]int64{}
	var order []uuid.UUID
	for _, id := range chosen {
		if _, ok := counts[id]; !ok {
			order = append(order, id)
		}
		counts[id]++
	}
	if !mm.duplicates && len(order) != len(chosen) {
		return nil, 0, "invalid_box", nil
	}
	// Eligible: in the list, or a sellable variant of a product in the collection.
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
		WHERE v.id = ANY($1) AND p.deleted_at IS NULL AND p.status = 'active' AND p.kind = 'standard' AND NOT p.gift_card
		  AND (v.id = ANY($2) OR ($3::uuid IS NOT NULL AND EXISTS (SELECT 1 FROM collection_products cp WHERE cp.product_id = p.id AND cp.collection_id = $3)))`,
		order, mm.variants, mm.collection).Scan(&n); err != nil {
		return nil, 0, "", err
	}
	if n != len(order) {
		return nil, 0, "invalid_box", nil
	}
	av, err := stock.AvailabilityOf(ctx, tx, order)
	if err != nil {
		return nil, 0, "", err
	}
	var parts []part
	for _, id := range order {
		if a, ok := av[id]; ok && a.Limited && int64(a.Available) < counts[id]*l.Quantity {
			return nil, 0, "insufficient_stock", nil
		}
		parts = append(parts, part{variant: id, qty: counts[id]})
	}
	return parts, price, "", nil
}

// setPrice sets a box line's unit price (the line, the totals so far and
// what the discount engine sees).
func setPrice(r *checkout.PricingRun, l *checkout.PricedLine, price int64) {
	delta := (price - l.UnitPrice) * l.Quantity
	l.UnitPrice, l.OriginalLinePrice, l.CompareAtPrice = price, price*l.Quantity, 0
	r.Out.OriginalSubtotal += delta
	for i := range r.Cart.Lines {
		if r.Cart.Lines[i].Key == l.Key {
			r.Cart.Lines[i].UnitPrice, r.Cart.Lines[i].CompareAtPrice = price, 0
		}
	}
}

// dropCartLine takes a line that can't be sold out of the run.
func dropCartLine(r *checkout.PricingRun, key string, l checkout.PricedLine) {
	for i := range r.Cart.Lines {
		if r.Cart.Lines[i].Key == key {
			r.Cart.Lines = append(r.Cart.Lines[:i], r.Cart.Lines[i+1:]...)
			break
		}
	}
	r.Out.ItemCount -= l.Quantity
	r.Out.TotalWeight -= l.WeightGrams * l.Quantity
	r.Out.OriginalSubtotal -= l.UnitPrice * l.Quantity
}

// ---------- admin routes ----------

func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/products/{id}/bundle", authz.Decl{Permission: authz.ProductsView}, s.httpGet)
	rt.Put("/products/{id}/bundle", authz.Decl{Permission: authz.ProductsEdit}, s.httpSave)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, ErrNotFound)
		return
	}
	out, err := s.Get(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpSave(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, ErrNotFound)
		return
	}
	var in Input
	if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.Save(r.Context(), id, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
