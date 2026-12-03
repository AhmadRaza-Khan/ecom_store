package checkout

// App functions at checkout (specs-v2/43 §4). Checkout builds a read-only
// snapshot of the cart, the apps' functions answer, and checkout applies
// the answers:
//
//	cart.transform          the "functions" pricing stage, before discounts
//	cart.discounts          the same stage: candidates for the discount engine
//	delivery.customization  after rates are calculated
//	payment.customization   after payment methods are listed
//	cart.validation         after pricing: errors stop "Pay now"
//	fulfillment.constraints when stock is reserved (inventory's router)
//
// A function that fails or runs out of time is skipped (the merchant set
// it up to adjust checkout, not to stop it), except a validation function
// whose developer chose on_error = "block".

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/functions"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/pricing"
	"github.com/sooquna/sooquna/internal/shipping"
)

// Functions runs the store's app functions at a target (apps.Service).
type Functions interface {
	RunFunctions(ctx context.Context, tx db.TenantTx, target string, build func(functions.Need) (functions.Node, error)) ([]functions.Outcome, error)
}

// SetFunctions turns app functions on (nil: none run).
func (s *Service) SetFunctions(f Functions) { s.fns = f }

// ValidationError is a function's reason the buyer can't pay yet.
type ValidationError struct {
	Message string `json:"message"`
	Line    string `json:"line,omitempty"` // a line's key, or "" for the cart
	App     string `json:"app"`
}

// ---------- the snapshot ----------

type fnCart struct {
	lines    []PricedLine
	currency string
	locale   string
	codes    []string
	customer discounts.CustomerRef
	address  *address.Address
	note     string
	total    int64 // 0: the subtotal
}

type metaReq struct {
	owner string
	ids   []uuid.UUID
	keys  []string
}

// loadMeta reads metafields: owner id → "namespace.key" → {value, type}.
func loadMeta(ctx context.Context, tx db.TenantTx, r metaReq) (map[uuid.UUID]map[string]functions.Node, error) {
	out := map[uuid.UUID]map[string]functions.Node{}
	if len(r.ids) == 0 || len(r.keys) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT owner_id, namespace || '.' || key, type, value FROM metafields
		WHERE owner_type = $1 AND owner_id = ANY($2) AND namespace || '.' || key = ANY($3)`, r.owner, r.ids, r.keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var k, typ string
		var raw []byte
		if err := rows.Scan(&id, &k, &typ, &raw); err != nil {
			return nil, err
		}
		var v any
		_ = json.Unmarshal(raw, &v)
		if out[id] == nil {
			out[id] = map[string]functions.Node{}
		}
		out[id][k] = functions.Node{"value": v, "type": typ}
	}
	return out, rows.Err()
}

func strs(ctx context.Context, tx db.TenantTx, sql string, ids []uuid.UUID) (map[uuid.UUID][]any, error) {
	out := map[uuid.UUID][]any{}
	rows, err := tx.Query(ctx, sql, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var v string
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = append(out[id], v)
	}
	return out, rows.Err()
}

func merchNode(l PricedLine, product functions.Node) functions.Node {
	return functions.Node{"id": l.VariantID.String(), "sku": l.SKU, "title": l.VariantTitle, "requires_shipping": l.RequiresShipping,
		"weight_grams": l.WeightGrams, "product": product}
}

// productNodes makes a node per product of lines, with tags, collections
// and metafields when asked for.
func productNodes(ctx context.Context, tx db.TenantTx, need functions.Need, prefix string, lines []PricedLine) (map[uuid.UUID]functions.Node, error) {
	var ids []uuid.UUID
	for _, l := range lines {
		if !slices.Contains(ids, l.ProductID) {
			ids = append(ids, l.ProductID)
		}
		for _, c := range l.Components {
			if !slices.Contains(ids, c.ProductID) {
				ids = append(ids, c.ProductID)
			}
		}
	}
	var tags, cols map[uuid.UUID][]any
	var err error
	if need.Wants(prefix + ".tags") {
		if tags, err = strs(ctx, tx, `SELECT product_id, tag FROM product_tags WHERE product_id = ANY($1) ORDER BY tag`, ids); err != nil {
			return nil, err
		}
	}
	if need.Wants(prefix + ".collection_ids") {
		if cols, err = strs(ctx, tx, `SELECT product_id, collection_id::text FROM collection_products WHERE product_id = ANY($1)`, ids); err != nil {
			return nil, err
		}
	}
	meta, err := loadMeta(ctx, tx, metaReq{owner: "product", ids: ids, keys: need.Metafields[prefix]})
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]functions.Node{}
	add := func(id uuid.UUID, handle, title, vendor, typ string, gift bool) {
		if _, ok := out[id]; ok {
			return
		}
		t, c := tags[id], cols[id]
		if t == nil {
			t = []any{}
		}
		if c == nil {
			c = []any{}
		}
		n := functions.Node{"id": id.String(), "handle": handle, "title": title, "vendor": vendor, "product_type": typ, "is_gift_card": gift,
			"tags": t, "collection_ids": c}
		if m := meta[id]; m != nil {
			n["__metafields"] = m
		}
		out[id] = n
	}
	for _, l := range lines {
		add(l.ProductID, l.Handle, l.ProductTitle, l.Vendor, l.ProductType, l.GiftCard)
	}
	for _, l := range lines {
		for _, c := range l.Components {
			add(c.ProductID, "", c.ProductTitle, "", "", false)
		}
	}
	return out, nil
}

func addressNode(a *address.Address) functions.Node {
	if a == nil {
		return nil
	}
	return functions.Node{"country_code": a.CountryCode, "province_code": a.ProvinceCode, "city": a.City, "zip": a.Zip}
}

// snapshot builds what a target's functions can read.
func (s *Service) snapshot(ctx context.Context, tx db.TenantTx, need functions.Need, fc fnCart) (functions.Node, error) {
	sc := current(ctx)
	shop := functions.Node{"handle": sc.Handle, "currency": fc.currency, "country_code": sc.Country}
	if keys := need.Metafields["shop"]; len(keys) > 0 {
		m, err := loadMeta(ctx, tx, metaReq{owner: "shop", ids: []uuid.UUID{tx.StoreID()}, keys: keys})
		if err != nil {
			return nil, err
		}
		shop["__metafields"] = m[tx.StoreID()]
	}
	prods, err := productNodes(ctx, tx, need, "cart.lines.merchandise.product", fc.lines)
	if err != nil {
		return nil, err
	}
	lines := make([]functions.Node, 0, len(fc.lines))
	var subtotal, items int64
	for _, l := range fc.lines {
		comps := make([]functions.Node, 0, len(l.Components))
		for _, c := range l.Components {
			comps = append(comps, functions.Node{"quantity": c.Quantity, "merchandise": functions.Node{"id": c.VariantID.String(), "sku": c.SKU,
				"title": c.VariantTitle, "requires_shipping": c.RequiresShipping, "weight_grams": c.WeightGrams, "product": prods[c.ProductID]}})
		}
		props := map[string]any{}
		for k, v := range l.Properties {
			props[k] = v
		}
		sub := l.OriginalLinePrice - l.LineDiscount
		subtotal += sub
		items += l.Quantity
		lines = append(lines, functions.Node{"id": l.Key, "quantity": l.Quantity, "properties": props, "merchandise": merchNode(l, prods[l.ProductID]),
			"cost":       functions.Node{"unit_price": l.UnitPrice, "compare_at_price": l.CompareAtPrice, "subtotal": l.OriginalLinePrice, "total": sub - l.OrderDiscount},
			"components": comps})
	}
	total := fc.total
	if total == 0 {
		total = subtotal
	}
	codes := make([]any, 0, len(fc.codes))
	for _, c := range fc.codes {
		codes = append(codes, c)
	}
	buyer := functions.Node{"email": fc.customer.Email, "phone": fc.customer.Phone, "customer": nil}
	if fc.customer.ID != nil && need.Wants("cart.buyer.customer") {
		cust, err := customerNode(ctx, tx, need, *fc.customer.ID)
		if err != nil {
			return nil, err
		}
		buyer["customer"] = cust
	}
	cart := functions.Node{"lines": lines, "item_count": items, "currency": fc.currency, "discount_codes": codes, "note": fc.note,
		"cost": functions.Node{"subtotal": subtotal, "total": total}, "buyer": buyer, "delivery_address": addressNode(fc.address)}
	return functions.Node{"shop": shop, "locale": fc.locale, "cart": cart}, nil
}

func customerNode(ctx context.Context, tx db.TenantTx, need functions.Need, id uuid.UUID) (functions.Node, error) {
	var email, phone, first, last, emailState string
	var orders int32
	var spent int64
	err := tx.QueryRow(ctx, `SELECT coalesce(email::text, ''), coalesce(phone, ''), coalesce(first_name, ''), coalesce(last_name, ''), email_marketing_state,
		orders_count, total_spent FROM customers WHERE id = $1`, id).Scan(&email, &phone, &first, &last, &emailState, &orders, &spent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	tags, err := strs(ctx, tx, `SELECT customer_id, tag FROM customer_tags WHERE customer_id = ANY($1) ORDER BY tag`, []uuid.UUID{id})
	if err != nil {
		return nil, err
	}
	t := tags[id]
	if t == nil {
		t = []any{}
	}
	n := functions.Node{"id": id.String(), "email": email, "phone": phone, "first_name": first, "last_name": last, "tags": t,
		"number_of_orders": orders, "amount_spent": spent, "accepts_marketing": emailState == "subscribed"}
	if keys := need.Metafields["cart.buyer.customer"]; len(keys) > 0 {
		m, err := loadMeta(ctx, tx, metaReq{owner: "customer", ids: []uuid.UUID{id}, keys: keys})
		if err != nil {
			return nil, err
		}
		n["__metafields"] = m[id]
	}
	return n, nil
}

// run runs target with the cart snapshot plus extra top-level fields.
func (s *Service) runFunctions(ctx context.Context, tx db.TenantTx, target string, fc fnCart, extra functions.Node) ([]functions.Outcome, error) {
	if s.fns == nil {
		return nil, nil
	}
	return s.fns.RunFunctions(ctx, tx, target, func(need functions.Need) (functions.Node, error) {
		n, err := s.snapshot(ctx, tx, need, fc)
		if err != nil {
			return nil, err
		}
		for k, v := range extra {
			n[k] = v
		}
		return n, nil
	})
}

// ---------- pricing: cart.transform and cart.discounts ----------

// stageFunctions runs cart transforms, then discount functions, whose
// discounts the "discounts" stage weighs with the store's own.
func (s *Service) stageFunctions(ctx context.Context, r *PricingRun) error {
	if s.fns == nil || len(r.Out.Lines) == 0 {
		return nil
	}
	fc := fnCart{lines: r.Out.Lines, currency: r.Currency, codes: r.In.Codes, customer: r.In.Customer, locale: r.In.Locale, address: r.In.Address}
	outs, err := s.runFunctions(ctx, r.Tx, functions.TargetTransform, fc, nil)
	if err != nil {
		return err
	}
	for _, o := range outs {
		if a, ok := o.Answer.(functions.TransformAnswer); ok {
			if err := s.transform(ctx, r, a); err != nil {
				return err
			}
		}
	}
	fc.lines = r.Out.Lines
	outs, err = s.runFunctions(ctx, r.Tx, functions.TargetDiscounts, fc, nil)
	if err != nil {
		return err
	}
	for _, o := range outs {
		a, ok := o.Answer.(functions.DiscountsAnswer)
		if !ok {
			continue
		}
		for i, d := range a.Discounts {
			if pd, ok := functionDiscount(o.Function, i, d, r.Out.Lines); ok {
				r.FunctionDiscounts = append(r.FunctionDiscounts, pd)
			}
		}
	}
	return nil
}

// functionDiscount turns a function's discount into a candidate. Its ID is
// stable for the function and position, so the same answer prices the same.
func functionDiscount(f *functions.Function, i int, d functions.Discount, lines []PricedLine) (pricing.Discount, bool) {
	id := uuid.NewSHA1(f.AppID, []byte(f.Handle+"#"+strconv.Itoa(i)))
	pd := pricing.Discount{ID: id, Title: d.Title, Type: d.Class(), Requirement: pricing.Requirement{Type: "none"}}
	pd.CombinesWith = pricing.CombinesWith{Product: d.CombinesWith.Product, Order: d.CombinesWith.Order, Shipping: d.CombinesWith.Shipping}
	if d.Value.Percentage != nil {
		pd.Value = pricing.Value{Type: "percentage", Value: int64(math.Round(*d.Value.Percentage * 100))}
	} else {
		pd.Value = pricing.Value{Type: "fixed_amount", Value: *d.Value.FixedAmount}
	}
	switch pd.Type {
	case "order", "shipping":
		pd.AppliesTo = pricing.Selection{All: true}
	default:
		for _, t := range d.Targets {
			var vid uuid.UUID
			if t.Variant != "" {
				vid, _ = uuid.Parse(t.Variant)
			}
			for _, l := range lines {
				if l.Key == t.Line {
					vid = l.VariantID
				}
			}
			if vid != uuid.Nil && !slices.Contains(pd.AppliesTo.VariantIDs, vid) {
				pd.AppliesTo.VariantIDs = append(pd.AppliesTo.VariantIDs, vid)
			}
		}
		if len(pd.AppliesTo.VariantIDs) == 0 {
			return pd, false
		}
	}
	pd.AppliesTo.OncePerOrder = d.Value.OncePerOrder
	return pd, true
}

// transform applies a cart transform's operations.
func (s *Service) transform(ctx context.Context, r *PricingRun, a functions.TransformAnswer) error {
	find := func(key string) int {
		return slices.IndexFunc(r.Out.Lines, func(l PricedLine) bool { return l.Key == key })
	}
	for _, op := range a.Operations {
		if u := op.Update; u != nil {
			i := find(u.Line)
			if i < 0 {
				continue
			}
			if u.Title != "" {
				r.Out.Lines[i].ProductTitle, r.Out.Lines[i].VariantTitle = u.Title, ""
			}
			if u.Price != nil {
				setLinePrice(r, &r.Out.Lines[i], *u.Price.FixedUnitPrice)
			}
			continue
		}
		e := op.Expand
		i := find(e.Line)
		if i < 0 || len(r.Out.Lines[i].Components) > 0 {
			continue // a bundle already: its parts are set
		}
		var ids []uuid.UUID
		for _, it := range e.Items {
			if id, err := uuid.Parse(it.Variant); err == nil {
				ids = append(ids, id)
			}
		}
		cvs, err := s.catalog.CartVariants(ctx, r.Tx, ids)
		if err != nil {
			return err
		}
		l := &r.Out.Lines[i]
		var comps []BundleComponent
		var grams int64
		ship := false
		for _, it := range e.Items {
			id, _ := uuid.Parse(it.Variant)
			cv, ok := cvs[id]
			if !ok || !cv.Sellable {
				comps = nil
				break // an item that can't be sold: the line stays as it was
			}
			q := it.Quantity * l.Quantity
			comps = append(comps, BundleComponent{VariantID: cv.VariantID, ProductID: cv.ProductID, ProductTitle: cv.ProductTitle,
				VariantTitle: cv.VariantTitle, SKU: cv.SKU, Image: cv.Image, Quantity: q, UnitPrice: cv.Price, Weight: cv.Price * q,
				Taxable: cv.Taxable, TaxCode: cv.TaxCode, RequiresShipping: cv.RequiresShipping, WeightGrams: cv.WeightGrams, InventoryItemID: cv.InventoryItemID})
			grams += cv.WeightGrams * it.Quantity
			ship = ship || cv.RequiresShipping
		}
		if len(comps) == 0 {
			continue
		}
		l.Components = comps
		if grams > 0 {
			r.Out.TotalWeight += (grams - l.WeightGrams) * l.Quantity
			l.WeightGrams = grams
		}
		if ship && !l.RequiresShipping {
			l.RequiresShipping, r.Out.RequiresShipping = true, true
		}
		if e.Title != "" {
			l.ProductTitle, l.VariantTitle = e.Title, ""
		}
		if e.Price != nil {
			setLinePrice(r, l, *e.Price.FixedUnitPrice)
		}
	}
	return nil
}

// setLinePrice sets a line's unit price in the breakdown and in what the
// discount engine sees.
func setLinePrice(r *PricingRun, l *PricedLine, price int64) {
	r.Out.OriginalSubtotal += (price - l.UnitPrice) * l.Quantity
	l.UnitPrice, l.OriginalLinePrice, l.CompareAtPrice = price, price*l.Quantity, 0
	for i := range r.Cart.Lines {
		if r.Cart.Lines[i].Key == l.Key {
			r.Cart.Lines[i].UnitPrice, r.Cart.Lines[i].CompareAtPrice = price, 0
		}
	}
}

// ---------- delivery and payment customization ----------

// customize applies hide, rename and move operations to items with handles.
func customize[T any](items []T, handle func(*T) string, rename func(*T, string), ops []functions.CustomizeOp) []T {
	idx := func(h string) int { return slices.IndexFunc(items, func(x T) bool { return handle(&x) == h }) }
	for _, op := range ops {
		switch {
		case op.Hide != nil:
			if i := idx(op.Hide.Handle); i >= 0 {
				items = slices.Delete(items, i, i+1)
			}
		case op.Rename != nil:
			if i := idx(op.Rename.Handle); i >= 0 {
				rename(&items[i], op.Rename.Title)
			}
		case op.Move != nil:
			if i := idx(op.Move.Handle); i >= 0 {
				x := items[i]
				items = slices.Delete(items, i, i+1)
				to := min(op.Move.Index, len(items))
				items = slices.Insert(items, to, x)
			}
		}
	}
	return items
}

func (s *Service) customizeDelivery(ctx context.Context, tx db.TenantTx, fc fnCart, opts []shipping.Option) ([]shipping.Option, error) {
	if s.fns == nil || len(opts) == 0 {
		return opts, nil
	}
	list := make([]functions.Node, len(opts))
	for i, o := range opts {
		list[i] = functions.Node{"handle": o.Handle, "kind": string(o.Kind), "title": o.Title, "price": o.Price}
	}
	outs, err := s.runFunctions(ctx, tx, functions.TargetDelivery, fc, functions.Node{"delivery_options": list})
	if err != nil {
		return nil, err
	}
	for _, o := range outs {
		if a, ok := o.Answer.(functions.CustomizeAnswer); ok {
			opts = customize(opts, func(x *shipping.Option) string { return x.Handle }, func(x *shipping.Option, t string) { x.Title = t }, a.Operations)
		}
	}
	return opts, nil
}

func (s *Service) customizePayment(ctx context.Context, tx db.TenantTx, fc fnCart, ms []PaymentMethod) ([]PaymentMethod, error) {
	if s.fns == nil || len(ms) == 0 {
		return ms, nil
	}
	list := make([]functions.Node, len(ms))
	for i, m := range ms {
		list[i] = functions.Node{"handle": m.Handle, "kind": m.Kind, "title": m.Title}
	}
	outs, err := s.runFunctions(ctx, tx, functions.TargetPayment, fc, functions.Node{"payment_methods": list})
	if err != nil {
		return nil, err
	}
	for _, o := range outs {
		if a, ok := o.Answer.(functions.CustomizeAnswer); ok {
			ms = customize(ms, func(x *PaymentMethod) string { return x.Handle }, func(x *PaymentMethod, t string) { x.Title = t }, a.Operations)
		}
	}
	return ms, nil
}

// ---------- cart.validation ----------

// validationUnavailable: a validation function that must not be skipped failed.
const validationUnavailable = "This order can't be checked right now. Try again in a moment."

func (s *Service) validate(ctx context.Context, tx db.TenantTx, fc fnCart) ([]ValidationError, error) {
	outs, err := s.runFunctions(ctx, tx, functions.TargetValidation, fc, nil)
	if err != nil {
		return nil, err
	}
	var out []ValidationError
	for _, o := range outs {
		if o.Err != nil {
			if o.Function.FailClosed {
				out = append(out, ValidationError{Message: validationUnavailable, App: o.Function.App})
			}
			continue
		}
		a, _ := o.Answer.(functions.ValidationAnswer)
		for _, e := range a.Errors {
			line := ""
			if e.Target != "" && e.Target != "cart" {
				line = e.Target
			}
			out = append(out, ValidationError{Message: e.Message, Line: line, App: o.Function.App})
		}
	}
	return out, nil
}

// ---------- fulfillment.constraints ----------

// FulfillmentRouter narrows the locations online orders' lines ship from
// (inventory.Engine.SetRouter).
func (s *Service) FulfillmentRouter() inventory.Router {
	return func(ctx context.Context, tx db.TenantTx, lines []inventory.Line, dest inventory.Destination) (map[int][]uuid.UUID, error) {
		if s.fns == nil || len(lines) == 0 {
			return nil, nil
		}
		items := make([]uuid.UUID, len(lines))
		for i, l := range lines {
			items[i] = l.ItemID
		}
		outs, err := s.fns.RunFunctions(ctx, tx, functions.TargetFulfillment, func(need functions.Need) (functions.Node, error) {
			return s.fulfillmentSnapshot(ctx, tx, need, lines, items, dest)
		})
		if err != nil {
			return nil, err
		}
		allowed := map[int][]uuid.UUID{}
		for _, o := range outs {
			a, ok := o.Answer.(functions.FulfillmentAnswer)
			if !ok {
				continue
			}
			for _, c := range a.Constraints {
				var locs []uuid.UUID
				for _, l := range c.Locations {
					if id, err := uuid.Parse(l); err == nil {
						locs = append(locs, id)
					}
				}
				for _, ln := range c.Lines {
					i, err := strconv.Atoi(ln)
					if err != nil || i < 0 || i >= len(lines) || len(locs) == 0 {
						continue
					}
					if prev, ok := allowed[i]; ok { // several constraints: where they agree
						var both []uuid.UUID
						for _, x := range prev {
							if slices.Contains(locs, x) {
								both = append(both, x)
							}
						}
						allowed[i] = both
					} else {
						allowed[i] = locs
					}
				}
			}
		}
		return allowed, nil
	}
}

func (s *Service) fulfillmentSnapshot(ctx context.Context, tx db.TenantTx, need functions.Need, lines []inventory.Line, items []uuid.UUID,
	dest inventory.Destination) (functions.Node, error) {
	type variantRow struct {
		item, variant, product          uuid.UUID
		sku, title, handle, ptitle, vnd string
		ship                            bool
		grams                           int64
	}
	rows, err := tx.Query(ctx, `SELECT v.inventory_item_id, v.id, p.id, coalesce(v.sku, ''), v.title, p.handle, p.title, p.vendor, v.requires_shipping, v.weight_grams
		FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id WHERE v.inventory_item_id = ANY($1)`, items)
	if err != nil {
		return nil, err
	}
	byItem := map[uuid.UUID]variantRow{}
	for rows.Next() {
		var v variantRow
		if err := rows.Scan(&v.item, &v.variant, &v.product, &v.sku, &v.title, &v.handle, &v.ptitle, &v.vnd, &v.ship, &v.grams); err != nil {
			rows.Close()
			return nil, err
		}
		byItem[v.item] = v
	}
	rows.Close()
	type locRow struct {
		id                  uuid.UUID
		name, country, city string
	}
	lrows, err := tx.Query(ctx, `SELECT id, name, coalesce(address->>'country', ''), coalesce(address->>'city', '') FROM locations
		WHERE is_active AND fulfils_online_orders ORDER BY position, created_at`)
	if err != nil {
		return nil, err
	}
	locs, err := pgx.CollectRows(lrows, func(r pgx.CollectableRow) (locRow, error) {
		var l locRow
		return l, r.Scan(&l.id, &l.name, &l.country, &l.city)
	})
	if err != nil {
		return nil, err
	}
	avail := map[string]int64{}
	arows, err := tx.Query(ctx, `SELECT inventory_item_id, location_id, available FROM inventory_levels WHERE inventory_item_id = ANY($1)`, items)
	if err != nil {
		return nil, err
	}
	for arows.Next() {
		var it, loc uuid.UUID
		var n int64
		if err := arows.Scan(&it, &loc, &n); err != nil {
			arows.Close()
			return nil, err
		}
		avail[it.String()+loc.String()] = n
	}
	arows.Close()
	var pids []uuid.UUID
	for _, v := range byItem {
		pids = append(pids, v.product)
	}
	meta, err := loadMeta(ctx, tx, metaReq{owner: "product", ids: pids, keys: need.Metafields["fulfillment.lines.merchandise.product"]})
	if err != nil {
		return nil, err
	}
	allLocs := make([]functions.Node, len(locs))
	for i, l := range locs {
		allLocs[i] = functions.Node{"id": l.id.String(), "name": l.name, "country_code": l.country, "city": l.city, "available": nil}
	}
	out := make([]functions.Node, len(lines))
	for i, l := range lines {
		v := byItem[l.ItemID]
		prod := functions.Node{"id": v.product.String(), "handle": v.handle, "title": v.ptitle, "vendor": v.vnd, "product_type": "",
			"tags": []any{}, "collection_ids": []any{}, "is_gift_card": false}
		if m := meta[v.product]; m != nil {
			prod["__metafields"] = m
		}
		ll := make([]functions.Node, len(locs))
		for j, loc := range locs {
			ll[j] = functions.Node{"id": loc.id.String(), "name": loc.name, "country_code": loc.country, "city": loc.city,
				"available": avail[l.ItemID.String()+loc.id.String()]}
		}
		out[i] = functions.Node{"id": strconv.Itoa(i), "quantity": l.Qty, "locations": ll,
			"merchandise": functions.Node{"id": v.variant.String(), "sku": v.sku, "title": v.title, "requires_shipping": v.ship, "weight_grams": v.grams,
				"product": prod}}
	}
	sc := current(ctx)
	return functions.Node{
		"shop":   functions.Node{"handle": sc.Handle, "currency": sc.Currency, "country_code": sc.Country},
		"locale": "",
		"fulfillment": functions.Node{"lines": out, "delivery_address": functions.Node{"country_code": dest.CountryCode, "province_code": dest.ProvinceCode,
			"city": dest.City, "zip": dest.Zip}},
		"locations": allLocs,
	}, nil
}
