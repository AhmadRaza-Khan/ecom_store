package admin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/vikstrous/dataloadgen"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Loaders batch every database read a request makes: each relation is one
// query per batch of objects (a page of orders and their lines and
// customers is three queries), whatever the query asks.
type loaders struct {
	product      *dataloadgen.Loader[uuid.UUID, *Product]
	variant      *dataloadgen.Loader[uuid.UUID, *ProductVariant]
	variantsOf   *dataloadgen.Loader[uuid.UUID, []*ProductVariant]
	optionsOf    *dataloadgen.Loader[uuid.UUID, []*ProductOption]
	mediaOf      *dataloadgen.Loader[uuid.UUID, []*Media]
	media        *dataloadgen.Loader[uuid.UUID, *Media]
	item         *dataloadgen.Loader[uuid.UUID, *InventoryItem]
	levelsOf     *dataloadgen.Loader[uuid.UUID, []*InventoryLevel]
	collection   *dataloadgen.Loader[uuid.UUID, *Collection]
	collsOf      *dataloadgen.Loader[uuid.UUID, []*Collection]
	customer     *dataloadgen.Loader[uuid.UUID, *Customer]
	addressesOf  *dataloadgen.Loader[uuid.UUID, []*address]
	order        *dataloadgen.Loader[uuid.UUID, *Order]
	linesOf      *dataloadgen.Loader[uuid.UUID, []*LineItem]
	location     *dataloadgen.Loader[uuid.UUID, *Location]
	metafieldsOf *dataloadgen.Loader[owner, []*Metafield]
	// paged relations, made on first use
	lazyMu     sync.Mutex
	collPages  *dataloadgen.Loader[childPage, pageResult[*Product]]
	custOrders *dataloadgen.Loader[childPage, pageResult[*Order]]
}

type owner struct {
	kind string // product, collection, customer, order
	id   uuid.UUID
}

type address struct {
	MailingAddress
	isDefault bool
}

type loadersKey struct{}

const wait = 2 * time.Millisecond

func (r *Resolver) newLoaders() *loaders {
	o := []dataloadgen.Option{dataloadgen.WithWait(wait), dataloadgen.WithBatchCapacity(500)}
	return &loaders{
		product:      dataloadgen.NewMappedLoader(r.loadProducts, o...),
		variant:      dataloadgen.NewMappedLoader(r.loadVariants, o...),
		variantsOf:   dataloadgen.NewMappedLoader(r.loadVariantsOf, o...),
		optionsOf:    dataloadgen.NewMappedLoader(r.loadOptionsOf, o...),
		mediaOf:      dataloadgen.NewMappedLoader(r.loadMediaOf, o...),
		media:        dataloadgen.NewMappedLoader(r.loadMedia, o...),
		item:         dataloadgen.NewMappedLoader(r.loadItems, o...),
		levelsOf:     dataloadgen.NewMappedLoader(r.loadLevelsOf, o...),
		collection:   dataloadgen.NewMappedLoader(r.loadCollections, o...),
		collsOf:      dataloadgen.NewMappedLoader(r.loadCollectionsOf, o...),
		customer:     dataloadgen.NewMappedLoader(r.loadCustomers, o...),
		addressesOf:  dataloadgen.NewMappedLoader(r.loadAddressesOf, o...),
		order:        dataloadgen.NewMappedLoader(r.loadOrders, o...),
		linesOf:      dataloadgen.NewMappedLoader(r.loadLinesOf, o...),
		location:     dataloadgen.NewMappedLoader(r.loadLocations, o...),
		metafieldsOf: dataloadgen.NewMappedLoader(r.loadMetafieldsOf, o...),
	}
}

// WithLoaders gives a request its loaders (they cache for the request).
func (r *Resolver) WithLoaders(ctx context.Context) context.Context {
	return context.WithValue(ctx, loadersKey{}, r.newLoaders())
}

func ld(ctx context.Context) *loaders {
	if l, ok := ctx.Value(loadersKey{}).(*loaders); ok {
		return l
	}
	panic("admin graphql: no loaders in the context")
}

// one loads a key; a missing one is nil.
func one[K comparable, V any](ctx context.Context, l *dataloadgen.Loader[K, V], k K) (V, error) {
	v, err := l.Load(ctx, k)
	if errors.Is(err, dataloadgen.ErrNotFound) {
		var zero V
		return zero, nil
	}
	return v, err
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (r *Resolver) read(ctx context.Context, perm authz.Permission, fn func(tx db.TenantTx) error) error {
	if perm != "" {
		if err := authz.Require(ctx, perm); err != nil {
			return err
		}
	}
	return r.TDB.WithStore(ctx, current(ctx).ID, fn)
}

func dec(minor int64, currency string) string {
	return money.Money{Amount: minor, Currency: money.Currency(currency)}.Decimal()
}

func moneyV2(minor int64, currency string) *MoneyV2 {
	return &MoneyV2{Amount: dec(minor, currency), CurrencyCode: currency}
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ---------- products ----------

const productCols = `p.id, p.title, p.handle, p.body_html, p.vendor, p.product_type, p.status::text, p.published_at, p.created_at, p.updated_at,
	p.seo_title, p.seo_description,
	coalesce((SELECT array_agg(t.tag ORDER BY t.tag) FROM product_tags t WHERE t.store_id = p.store_id AND t.product_id = p.id), '{}')`

func scanProduct(row pgx.CollectableRow) (*Product, error) {
	var p Product
	err := row.Scan(&p.UUID, &p.Title, &p.Handle, &p.DescriptionHTML, &p.Vendor, &p.ProductType, &p.status, &p.PublishedAt, &p.CreatedAt,
		&p.UpdatedAt, &p.seoTitle, &p.seoDescription, &p.Tags)
	return &p, err
}

func (r *Resolver) loadProducts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*Product, error) {
	out := map[uuid.UUID]*Product{}
	err := r.read(ctx, authz.ProductsView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+productCols+` FROM products p WHERE p.id = ANY($1) AND p.deleted_at IS NULL`, ids)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, scanProduct)
		for _, p := range list {
			out[p.UUID] = p
		}
		return err
	})
	return out, err
}

const variantCols = `v.id, v.product_id, v.title, v.sku, v.barcode, v.price, v.compare_at_price, v.position, v.taxable, v.inventory_policy::text,
	v.inventory_item_id, v.image_media_id, v.created_at, v.updated_at, v.option1, v.option2, v.option3`

func scanVariant(currency string) func(row pgx.CollectableRow) (*ProductVariant, error) {
	return func(row pgx.CollectableRow) (*ProductVariant, error) {
		var v ProductVariant
		var price int64
		var compare *int64
		var o1, o2, o3 *string
		err := row.Scan(&v.UUID, &v.productID, &v.Title, &v.Sku, &v.Barcode, &price, &compare, &v.Position, &v.Taxable, &v.policy, &v.itemID,
			&v.imageMediaID, &v.CreatedAt, &v.UpdatedAt, &o1, &o2, &o3)
		v.currency = currency
		v.Price = dec(price, currency)
		if compare != nil {
			c := dec(*compare, currency)
			v.CompareAtPrice = &c
		}
		for _, o := range []*string{o1, o2, o3} {
			if o != nil {
				v.options = append(v.options, *o)
			}
		}
		return &v, err
	}
}

func (r *Resolver) loadVariants(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*ProductVariant, error) {
	out := map[uuid.UUID]*ProductVariant{}
	err := r.read(ctx, authz.ProductsView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+variantCols+` FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
			WHERE v.id = ANY($1) AND p.deleted_at IS NULL`, ids)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, scanVariant(current(ctx).Currency))
		for _, v := range list {
			out[v.UUID] = v
		}
		return err
	})
	return out, err
}

func (r *Resolver) loadVariantsOf(ctx context.Context, products []uuid.UUID) (map[uuid.UUID][]*ProductVariant, error) {
	out := map[uuid.UUID][]*ProductVariant{}
	err := r.read(ctx, authz.ProductsView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+variantCols+` FROM variants v WHERE v.product_id = ANY($1) ORDER BY v.product_id, v.position, v.id`, products)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, scanVariant(current(ctx).Currency))
		for _, v := range list {
			out[v.productID] = append(out[v.productID], v)
		}
		return err
	})
	for _, id := range products {
		if out[id] == nil {
			out[id] = []*ProductVariant{}
		}
	}
	return out, err
}

func (r *Resolver) loadOptionsOf(ctx context.Context, products []uuid.UUID) (map[uuid.UUID][]*ProductOption, error) {
	out := map[uuid.UUID][]*ProductOption{}
	err := r.read(ctx, authz.ProductsView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT o.product_id, o.id, o.name, o.position,
			coalesce((SELECT array_agg(v.value ORDER BY v.position) FROM product_option_values v WHERE v.store_id = o.store_id AND v.option_id = o.id), '{}')
			FROM product_options o WHERE o.product_id = ANY($1) ORDER BY o.product_id, o.position`, products)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pid, id uuid.UUID
			var o ProductOption
			if err := rows.Scan(&pid, &id, &o.Name, &o.Position, &o.Values); err != nil {
				return err
			}
			o.ID = gid("ProductOption", id)
			out[pid] = append(out[pid], &o)
		}
		return rows.Err()
	})
	for _, id := range products {
		if out[id] == nil {
			out[id] = []*ProductOption{}
		}
	}
	return out, err
}

type mediaRow struct {
	id, product uuid.UUID
	kind        string
	asset       *uuid.UUID
	external    *string
	alt         string
}

func (r *Resolver) mediaObjects(ctx context.Context, tx db.TenantTx, rows []mediaRow) ([]*Media, error) {
	var assetIDs []uuid.UUID
	for _, m := range rows {
		if m.asset != nil {
			assetIDs = append(assetIDs, *m.asset)
		}
	}
	assets, err := r.Media.Views(ctx, tx, assetIDs)
	if err != nil {
		return nil, err
	}
	out := make([]*Media, 0, len(rows))
	for _, m := range rows {
		md := &Media{ID: gid("Media", m.id), Alt: m.alt, Status: "ready", MediaContentType: map[string]MediaContentType{"image": MediaContentTypeImage,
			"video": MediaContentTypeVideo, "model3d": MediaContentTypeModel3d, "external_video": MediaContentTypeExternalVideo}[m.kind]}
		if m.external != nil {
			md.URL = m.external
		}
		if m.asset != nil {
			a, ok := assets[*m.asset]
			if !ok {
				md.Status = "missing"
			} else {
				md.Status = a.Status
				if a.URL != "" {
					md.URL = &a.URL
				}
				md.Preview = previewImage(a, m.alt)
			}
		}
		out = append(out, md)
	}
	return out, nil
}

// previewImage is a media's picture: an image itself, a video's frame or a
// model's render (the largest WebP rendition, else the original image).
func previewImage(a media.Asset, alt string) *Image {
	best := media.VariantView{}
	for _, v := range a.Variants {
		if (v.Format == "webp" || v.Format == "poster") && v.Width > best.Width {
			best = v
		}
	}
	img := &Image{AltText: strPtr(alt)}
	switch {
	case a.Kind == "image" && a.URL != "":
		img.URL = a.URL
		if a.Width != nil && a.Height != nil {
			w, h := int(*a.Width), int(*a.Height)
			img.Width, img.Height = &w, &h
		}
	case best.URL != "":
		img.URL = best.URL
		w := best.Width
		img.Width = &w
		if best.Height > 0 {
			h := best.Height
			img.Height = &h
		}
	default:
		return nil
	}
	return img
}

func (r *Resolver) loadMediaRows(ctx context.Context, tx db.TenantTx, where string, arg any) ([]mediaRow, error) {
	// nosemgrep: sql-string-concat -- where is one of two fixed conditions
	rows, err := tx.Query(ctx, `SELECT id, product_id, kind::text, asset_id, external_url, alt FROM product_media WHERE `+where+` ORDER BY product_id, position`, arg)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mediaRow, error) {
		var m mediaRow
		return m, row.Scan(&m.id, &m.product, &m.kind, &m.asset, &m.external, &m.alt)
	})
}

func (r *Resolver) loadMediaOf(ctx context.Context, products []uuid.UUID) (map[uuid.UUID][]*Media, error) {
	out := map[uuid.UUID][]*Media{}
	err := r.read(ctx, authz.ProductsView, func(tx db.TenantTx) error {
		rows, err := r.loadMediaRows(ctx, tx, `product_id = ANY($1)`, products)
		if err != nil {
			return err
		}
		objs, err := r.mediaObjects(ctx, tx, rows)
		if err != nil {
			return err
		}
		for i, m := range rows {
			out[m.product] = append(out[m.product], objs[i])
		}
		return nil
	})
	for _, id := range products {
		if out[id] == nil {
			out[id] = []*Media{}
		}
	}
	return out, err
}

func (r *Resolver) loadMedia(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*Media, error) {
	out := map[uuid.UUID]*Media{}
	err := r.read(ctx, authz.ProductsView, func(tx db.TenantTx) error {
		rows, err := r.loadMediaRows(ctx, tx, `id = ANY($1)`, ids)
		if err != nil {
			return err
		}
		objs, err := r.mediaObjects(ctx, tx, rows)
		for i, m := range rows {
			out[m.id] = objs[i]
		}
		return err
	})
	return out, err
}

// ---------- inventory ----------

func (r *Resolver) loadItems(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*InventoryItem, error) {
	out := map[uuid.UUID]*InventoryItem{}
	cost := false
	if e, ok := authz.FromContext(ctx); ok {
		cost = e.Has(authz.ProductsCostView)
	}
	err := r.read(ctx, authz.ProductsView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT i.id, v.sku, i.tracked, v.cost FROM inventory_items i JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
			WHERE i.id = ANY($1)`, ids)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			i := &InventoryItem{currency: current(ctx).Currency}
			var c *int64
			if err := rows.Scan(&i.UUID, &i.Sku, &i.Tracked, &c); err != nil {
				return err
			}
			if cost {
				i.cost = c
			}
			out[i.UUID] = i
		}
		return rows.Err()
	})
	return out, err
}

func (r *Resolver) loadLevelsOf(ctx context.Context, items []uuid.UUID) (map[uuid.UUID][]*InventoryLevel, error) {
	out := map[uuid.UUID][]*InventoryLevel{}
	err := r.read(ctx, authz.InventoryView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT l.inventory_item_id, l.location_id, l.available, l.available + l.committed + l.reserved + l.damaged + l.safety_stock + l.quality_control,
			l.committed, l.incoming, l.updated_at FROM inventory_levels l JOIN locations loc ON loc.store_id = l.store_id AND loc.id = l.location_id
			WHERE l.inventory_item_id = ANY($1) ORDER BY l.inventory_item_id, loc.position, loc.id`, items)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l InventoryLevel
			if err := rows.Scan(&l.itemID, &l.locationID, &l.Available, &l.OnHand, &l.Committed, &l.Incoming, &l.UpdatedAt); err != nil {
				return err
			}
			out[l.itemID] = append(out[l.itemID], &l)
		}
		return rows.Err()
	})
	for _, id := range items {
		if out[id] == nil {
			out[id] = []*InventoryLevel{}
		}
	}
	return out, err
}

// ---------- collections ----------

const collectionCols = `c.id, c.title, c.handle, c.body_html, c.kind::text, c.sort_order::text, c.updated_at, c.products_count, c.rules, c.disjunctive,
	c.image_asset_id, c.seo_title, c.seo_description`

func scanCollection(row pgx.CollectableRow) (*Collection, error) {
	var c Collection
	err := row.Scan(&c.UUID, &c.Title, &c.Handle, &c.DescriptionHTML, &c.Kind, &c.SortOrder, &c.UpdatedAt, &c.ProductsCount, &c.rules, &c.disjunctive,
		&c.imageAssetID, &c.seoTitle, &c.seoDescription)
	return &c, err
}

func (r *Resolver) loadCollections(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*Collection, error) {
	out := map[uuid.UUID]*Collection{}
	err := r.read(ctx, authz.ProductsView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+collectionCols+` FROM collections c WHERE c.id = ANY($1)`, ids)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, scanCollection)
		for _, c := range list {
			out[c.UUID] = c
		}
		return err
	})
	return out, err
}

func (r *Resolver) loadCollectionsOf(ctx context.Context, products []uuid.UUID) (map[uuid.UUID][]*Collection, error) {
	out := map[uuid.UUID][]*Collection{}
	err := r.read(ctx, authz.ProductsView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT cp.product_id, `+collectionCols+` FROM collection_products cp
			JOIN collections c ON c.store_id = cp.store_id AND c.id = cp.collection_id WHERE cp.product_id = ANY($1) ORDER BY cp.product_id, c.title, c.id`, products)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pid uuid.UUID
			var c Collection
			if err := rows.Scan(&pid, &c.UUID, &c.Title, &c.Handle, &c.DescriptionHTML, &c.Kind, &c.SortOrder, &c.UpdatedAt, &c.ProductsCount, &c.rules,
				&c.disjunctive, &c.imageAssetID, &c.seoTitle, &c.seoDescription); err != nil {
				return err
			}
			out[pid] = append(out[pid], &c)
		}
		return rows.Err()
	})
	for _, id := range products {
		if out[id] == nil {
			out[id] = []*Collection{}
		}
	}
	return out, err
}

// ---------- customers ----------

const customerCols = `c.id, c.first_name, c.last_name, c.email, c.phone, c.locale, c.note, c.state::text, c.orders_count, c.total_spent, c.currency,
	c.created_at, c.updated_at,
	coalesce((SELECT array_agg(t.tag ORDER BY t.tag) FROM customer_tags t WHERE t.store_id = c.store_id AND t.customer_id = c.id), '{}')`

func scanCustomer(pii bool, storeCurrency string) func(row pgx.CollectableRow) (*Customer, error) {
	return func(row pgx.CollectableRow) (*Customer, error) {
		var c Customer
		var first, last, locale, note, currency string
		err := row.Scan(&c.UUID, &first, &last, &c.Email, &c.Phone, &locale, &note, &c.State, &c.NumberOfOrders, &c.spent, &currency,
			&c.CreatedAt, &c.UpdatedAt, &c.Tags)
		c.FirstName, c.LastName, c.Locale, c.Note = strPtr(first), strPtr(last), strPtr(locale), strPtr(note)
		c.currency, c.pii = currency, pii
		if c.currency == "" {
			c.currency = storeCurrency
		}
		if !pii { // as REST: contact details masked
			if c.Email != nil {
				m := authz.MaskEmail(*c.Email)
				c.Email = &m
			}
			if c.Phone != nil {
				m := authz.MaskPhone(*c.Phone)
				c.Phone = &m
			}
		}
		return &c, err
	}
}

func (r *Resolver) loadCustomers(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*Customer, error) {
	out := map[uuid.UUID]*Customer{}
	err := r.read(ctx, authz.CustomersView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+customerCols+` FROM customers c WHERE c.id = ANY($1) AND c.deleted_at IS NULL`, ids)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, scanCustomer(authz.CanSeePII(ctx), current(ctx).Currency))
		for _, c := range list {
			out[c.UUID] = c
		}
		return err
	})
	return out, err
}

func (r *Resolver) loadAddressesOf(ctx context.Context, customers []uuid.UUID) (map[uuid.UUID][]*address, error) {
	out := map[uuid.UUID][]*address{}
	pii := authz.CanSeePII(ctx)
	err := r.read(ctx, authz.CustomersView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT customer_id, first_name, last_name, company, address1, address2, city, province_code, zip, country_code, phone, is_default
			FROM customer_addresses WHERE customer_id = ANY($1) ORDER BY customer_id, is_default DESC, created_at`, customers)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var cid uuid.UUID
			var first, last, company, a1, a2, city, prov, zip, country, phone string
			var def bool
			if err := rows.Scan(&cid, &first, &last, &company, &a1, &a2, &city, &prov, &zip, &country, &phone, &def); err != nil {
				return err
			}
			if !pii {
				first, last, company, a1, a2, zip, phone = "", "", "", "", "", "", ""
			}
			a := &address{isDefault: def, MailingAddress: MailingAddress{FirstName: strPtr(first), LastName: strPtr(last), Company: strPtr(company),
				Address1: strPtr(a1), Address2: strPtr(a2), City: strPtr(city), ProvinceCode: strPtr(prov), Province: strPtr(prov), Zip: strPtr(zip),
				CountryCode: strPtr(country), Country: strPtr(country), Phone: strPtr(phone)}}
			if n := strings.TrimSpace(first + " " + last); n != "" {
				a.Name = &n
			}
			out[cid] = append(out[cid], a)
		}
		return rows.Err()
	})
	for _, id := range customers {
		if out[id] == nil {
			out[id] = []*address{}
		}
	}
	return out, err
}

// ---------- orders ----------

const orderCols = `o.id, o.name, o.number, o.email, o.phone, o.created_at, o.processed_at, o.updated_at, o.cancelled_at, o.closed_at, o.cancel_reason,
	o.state::text, o.financial_status::text, o.fulfillment_status::text, o.currency, o.source, o.note, o.is_sample, o.token, o.customer_id,
	o.total, o.subtotal, o.total_tax, o.total_shipping, o.total_discounts, o.total_refunded, o.total_received, o.shipping_address, o.billing_address,
	coalesce((SELECT array_agg(t.tag ORDER BY t.tag) FROM order_tags t WHERE t.store_id = o.store_id AND t.order_id = o.id), '{}')`

func (r *Resolver) scanOrder(ctx context.Context, pii bool) func(row pgx.CollectableRow) (*Order, error) {
	return func(row pgx.CollectableRow) (*Order, error) {
		var o Order
		var note, token string
		var number int64
		err := row.Scan(&o.UUID, &o.Name, &number, &o.Email, &o.Phone, &o.CreatedAt, &o.ProcessedAt, &o.UpdatedAt, &o.CancelledAt, &o.ClosedAt,
			&o.CancelReason, &o.State, &o.FinancialStatus, &o.FulfillmentStatus, &o.CurrencyCode, &o.SourceName, &note, &o.Test, &token, &o.customerID,
			&o.total, &o.subtotal, &o.tax, &o.shipping, &o.discounts, &o.refunded, &o.received, &o.shippingAddress, &o.billingAddress, &o.Tags)
		o.Number, o.Note = int(number), strPtr(note)
		if r.OrderStatusURL != nil && token != "" {
			u := r.OrderStatusURL(ctx, token)
			o.StatusPageURL = strPtr(u)
		}
		if !pii {
			if o.Email != nil {
				m := authz.MaskEmail(*o.Email)
				o.Email = &m
			}
			o.Phone, o.shippingAddress, o.billingAddress = nil, nil, nil
		}
		return &o, err
	}
}

// orderScope is what orders the caller may see (as REST): an app without
// read_all_orders the last 60 days; staff limited to locations theirs.
func orderScope(ctx context.Context, arg func(any) string) string {
	var conds []string
	if e, ok := authz.FromContext(ctx); ok && e.OrdersSince != nil {
		conds = append(conds, "o.created_at >= "+arg(*e.OrdersSince))
	}
	if scope := authz.LocationScope(ctx); scope != nil && authz.Require(ctx, authz.OrdersViewAll) != nil {
		conds = append(conds, "EXISTS (SELECT 1 FROM fulfillment_orders f WHERE f.store_id = o.store_id AND f.order_id = o.id AND f.location_id = ANY("+
			arg(scope)+"::uuid[]))")
	}
	if len(conds) == 0 {
		return "true"
	}
	return strings.Join(conds, " AND ")
}

func (r *Resolver) loadOrders(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*Order, error) {
	out := map[uuid.UUID]*Order{}
	err := r.read(ctx, authz.OrdersView, func(tx db.TenantTx) error {
		args := []any{ids}
		arg := func(v any) string { args = append(args, v); return "$" + itoa(len(args)) }
		// nosemgrep: sql-string-concat -- fixed columns; orderScope's values are parameters
		rows, err := tx.Query(ctx, `SELECT `+orderCols+` FROM orders o WHERE o.id = ANY($1) AND `+orderScope(ctx, arg), args...)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, r.scanOrder(ctx, authz.CanSeePII(ctx)))
		for _, o := range list {
			out[o.UUID] = o
		}
		return err
	})
	return out, err
}

func (r *Resolver) loadLinesOf(ctx context.Context, orders []uuid.UUID) (map[uuid.UUID][]*LineItem, error) {
	out := map[uuid.UUID][]*LineItem{}
	err := r.read(ctx, authz.OrdersView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT l.id, l.order_id, l.title, l.variant_title, l.sku, l.vendor, l.quantity, l.fulfilled_quantity, l.refunded_quantity,
			l.taxable, l.requires_shipping, l.product_id, l.variant_id, l.image, l.price, l.original_price, l.total_discount, o.currency
			FROM order_lines l JOIN orders o ON o.store_id = l.store_id AND o.id = l.order_id WHERE l.order_id = ANY($1) ORDER BY l.order_id, l.position`, orders)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l LineItem
			var vt, sku, vendor, image string
			if err := rows.Scan(&l.UUID, &l.orderID, &l.Title, &vt, &sku, &vendor, &l.Quantity, &l.FulfilledQuantity, &l.RefundedQuantity, &l.Taxable,
				&l.RequiresShipping, &l.productID, &l.variantID, &image, &l.price, &l.original, &l.discount, &l.currency); err != nil {
				return err
			}
			l.VariantTitle, l.Sku, l.Vendor, l.image = strPtr(vt), strPtr(sku), strPtr(vendor), strPtr(image)
			out[l.orderID] = append(out[l.orderID], &l)
		}
		return rows.Err()
	})
	for _, id := range orders {
		if out[id] == nil {
			out[id] = []*LineItem{}
		}
	}
	return out, err
}

// mailing reads an address stored as JSON (orders).
func mailing(raw []byte) *MailingAddress {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var a struct {
		FirstName    string `json:"first_name"`
		LastName     string `json:"last_name"`
		Company      string `json:"company"`
		Address1     string `json:"address1"`
		Address2     string `json:"address2"`
		City         string `json:"city"`
		Province     string `json:"province"`
		ProvinceCode string `json:"province_code"`
		Zip          string `json:"zip"`
		Country      string `json:"country"`
		CountryCode  string `json:"country_code"`
		Phone        string `json:"phone"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return nil
	}
	m := &MailingAddress{FirstName: strPtr(a.FirstName), LastName: strPtr(a.LastName), Company: strPtr(a.Company), Address1: strPtr(a.Address1),
		Address2: strPtr(a.Address2), City: strPtr(a.City), Province: strPtr(firstOf(a.Province, a.ProvinceCode)), ProvinceCode: strPtr(a.ProvinceCode),
		Zip: strPtr(a.Zip), Country: strPtr(firstOf(a.Country, a.CountryCode)), CountryCode: strPtr(a.CountryCode), Phone: strPtr(a.Phone)}
	if n := strings.TrimSpace(a.FirstName + " " + a.LastName); n != "" {
		m.Name = &n
	}
	return m
}

func firstOf(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// ---------- locations, metafields ----------

func (r *Resolver) loadLocations(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*Location, error) {
	out := map[uuid.UUID]*Location{}
	err := r.read(ctx, authz.InventoryView, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id, name, is_active, fulfils_online_orders, address, phone FROM locations WHERE id = ANY($1)`, ids)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, scanLocation)
		for _, l := range list {
			_, id, _ := parseGID(l.ID)
			out[id] = l
		}
		return err
	})
	return out, err
}

func scanLocation(row pgx.CollectableRow) (*Location, error) {
	var id uuid.UUID
	var l Location
	var addr []byte
	var phone string
	err := row.Scan(&id, &l.Name, &l.IsActive, &l.FulfillsOnlineOrders, &addr, &phone)
	l.ID = gid("Location", id)
	l.Address = mailing(addr)
	if l.Address != nil && l.Address.Phone == nil {
		l.Address.Phone = strPtr(phone)
	}
	return &l, err
}

var ownerPerm = map[string]authz.Permission{"product": authz.ProductsView, "collection": authz.ProductsView, "customer": authz.CustomersView,
	"order": authz.OrdersView}

func (r *Resolver) loadMetafieldsOf(ctx context.Context, owners []owner) (map[owner][]*Metafield, error) {
	out := map[owner][]*Metafield{}
	byKind := map[string][]uuid.UUID{}
	for _, o := range owners {
		byKind[o.kind] = append(byKind[o.kind], o.id)
	}
	var firstErr error
	for kind, ids := range byKind {
		err := r.read(ctx, ownerPerm[kind], func(tx db.TenantTx) error {
			rows, err := tx.Query(ctx, `SELECT id, owner_id, namespace, key, type, value, created_at, updated_at FROM metafields
				WHERE owner_type = $1 AND owner_id = ANY($2) ORDER BY owner_id, namespace, key`, kind, ids)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, oid uuid.UUID
				var m Metafield
				var raw []byte
				if err := rows.Scan(&id, &oid, &m.Namespace, &m.Key, &m.Type, &raw, &m.CreatedAt, &m.UpdatedAt); err != nil {
					return err
				}
				m.ID = gid("Metafield", id)
				var v any
				if json.Unmarshal(raw, &v) == nil {
					m.JSONValue = v
					if s, ok := v.(string); ok {
						m.Value = s
					} else {
						m.Value = string(raw)
					}
				}
				k := owner{kind, oid}
				out[k] = append(out[k], &m)
			}
			return rows.Err()
		})
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, o := range owners {
		if out[o] == nil {
			out[o] = []*Metafield{}
		}
	}
	return out, firstErr
}
