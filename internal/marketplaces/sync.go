package marketplaces

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// Keeping marketplaces in step:
//
//   - a stock change (inventory_level.updated) or a price change
//     (product.updated) marks the variant's listings; the sync sweep (every
//     20 seconds) pushes them: a sale on the store reaches the marketplace
//     within a minute;
//   - new listings are created there (on the matching catalog product when
//     the barcode is known, else as a new product in its mapped category),
//     and checked until the marketplace accepts or refuses them;
//   - orders are imported every 3 minutes: stock is committed as for any
//     order, so the storefront follows within 5;
//   - a fulfilment of a marketplace order is confirmed there with its
//     tracking; a cancellation there cancels it here;
//   - once settled, the marketplace's fees are kept per order (the
//     marketplace sales report shows them).

// SetMedia lets new listings carry the product's image.
func (s *Service) SetMedia(m *media.Service) { s.media = m }

// Subscribe marks listings when stock or prices change, and queues
// shipment confirmations.
func (s *Service) Subscribe(bus *outbox.Bus) {
	bus.Subscribe("marketplaces.stock", "inventory_level.updated", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not an inventory item
		}
		// The variant, and bundles made of it (specs-v2/51).
		_, err = tx.Exec(ctx, `UPDATE channel_listings l SET needs_push = true FROM inventory_items i
			WHERE i.id = $1 AND NOT l.needs_push AND (l.variant_id = i.variant_id
			  OR l.variant_id IN (SELECT c.bundle_variant_id FROM bundle_components c WHERE c.component_variant_id = i.variant_id))`, id)
		return err
	})
	bus.Subscribe("marketplaces.prices", "product.updated", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not a product
		}
		_, err = tx.Exec(ctx, `UPDATE channel_listings l SET needs_push = true FROM variants v
			WHERE v.store_id = l.store_id AND v.id = l.variant_id AND v.product_id = $1 AND NOT l.needs_push`, id)
		return err
	})
	bus.Subscribe("marketplaces.shipments", "fulfillment.created", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		var data struct {
			FulfillmentID string `json:"fulfillment_id"`
		}
		_ = json.Unmarshal(e.Data, &data)
		orderID, err := uuid.Parse(e.Resource.ID)
		if err != nil || data.FulfillmentID == "" {
			return nil //nolint:nilerr // not an order fulfilment
		}
		entry, _ := json.Marshal([]map[string]any{{"fulfillment_id": data.FulfillmentID, "confirmed": false}})
		_, err = tx.Exec(ctx, `UPDATE channel_orders SET shipments = shipments || $2::jsonb WHERE order_id = $1 AND fulfilled_by = 'merchant'
			AND NOT shipments @> $3::jsonb`, orderID, entry, `[{"fulfillment_id":"`+data.FulfillmentID+`"}]`)
		return err
	})
}

// ---------- prices and quantities ----------

func exponent(currency string) int64 {
	e, err := money.Currency(currency).Exponent()
	if err != nil {
		return 2
	}
	return int64(e)
}

func pow10(n int64) *big.Rat {
	return new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(n), nil))
}

func roundRat(r *big.Rat) int64 {
	f, _ := r.Float64()
	if f < 0 {
		return -int64(-f + 0.5)
	}
	return int64(f + 0.5)
}

// rate is how many marketplace-currency units one store unit is worth.
func (st Settings) rate(storeCurrency, currency string) *big.Rat {
	if storeCurrency == currency {
		return big.NewRat(1, 1)
	}
	r, ok := new(big.Rat).SetString(strings.TrimSpace(st.Rates[currency]))
	if !ok || r.Sign() <= 0 {
		return nil
	}
	return r
}

// offerPrice: the store price in the marketplace's currency, with the
// markup. ok false: no exchange rate for it.
func (st Settings) offerPrice(storePrice int64, storeCurrency, currency string) (int64, bool) {
	r := st.rate(storeCurrency, currency)
	if r == nil {
		return 0, false
	}
	v := new(big.Rat).SetInt64(storePrice)
	v.Quo(v, pow10(exponent(storeCurrency)))
	v.Mul(v, r)
	if st.PriceRule == "markup" {
		bps, _ := percentBps(st.Markup)
		v.Mul(v, big.NewRat(10000+bps, 10000))
	}
	v.Mul(v, pow10(exponent(currency)))
	return roundRat(v), true
}

// toStore converts a marketplace amount into the store's currency.
func (st Settings) toStore(amount int64, storeCurrency, currency string) int64 {
	r := st.rate(storeCurrency, currency)
	if r == nil {
		return amount
	}
	v := new(big.Rat).SetInt64(amount)
	v.Quo(v, pow10(exponent(currency)))
	v.Quo(v, r)
	v.Mul(v, pow10(exponent(storeCurrency)))
	return roundRat(v)
}

// ---------- the sync sweep ----------

type pushRow struct {
	ID            uuid.UUID
	MarketplaceID string
	VariantID     uuid.UUID
	ProductID     uuid.UUID
	SKU           string
	ExternalID    *string
	ProductType   *string
	Override      *int64
	NeedsCreate   bool
	Removing      bool
	Status        string
	Price         int64
	Barcode       string
	Title         string
	Vendor        string
	Body          string
	CategoryID    *string
	Asset         *uuid.UUID
}

// Sync pushes a store's pending listing changes and shipment
// confirmations, and checks listings the marketplace is still reviewing.
func (s *Service) Sync(ctx context.Context, storeID uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	ctx = audit.WithActor(ctx, audit.Actor{Type: "system", Name: "marketplaces"})
	var conns []connRow
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+connCols+` FROM channel_connections WHERE status IN ('connected', 'error')`)
		if err != nil {
			return err
		}
		conns, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (connRow, error) { return scanConn(r) })
		return err
	}); err != nil {
		return err
	}
	for _, c := range conns {
		c.Marketplaces = s.marketplacesOf(c.Channel, c.MarketplaceIDs)
		creds, err := s.creds(storeID, c)
		if err != nil {
			continue
		}
		if IsCatalog(c.Channel) {
			if err := s.syncCatalog(ctx, storeID, c, creds); err != nil {
				s.connFailed(ctx, storeID, c, err)
				continue
			}
			s.connOK(ctx, storeID, c.ID, "last_stock_sync_at")
			continue
		}
		conn := s.connectors[c.Channel]
		if err := s.pushListings(ctx, storeID, c, conn, creds); err != nil {
			s.connFailed(ctx, storeID, c, err)
			continue
		}
		if err := s.confirmShipments(ctx, storeID, c, conn, creds); err != nil {
			s.connFailed(ctx, storeID, c, err)
			continue
		}
		if err := s.checkListings(ctx, storeID, c, conn, creds); err != nil {
			s.connFailed(ctx, storeID, c, err)
			continue
		}
		s.connOK(ctx, storeID, c.ID, "last_stock_sync_at")
	}
	return nil
}

const pushBatch = 200

func (s *Service) pushListings(ctx context.Context, storeID uuid.UUID, c connRow, conn Connector, creds Creds) error {
	var list []pushRow
	avail := map[uuid.UUID]int{}
	limited := map[uuid.UUID]bool{}
	pre := map[uuid.UUID]bool{}
	mappings := map[string]Mapping{}
	meta := map[uuid.UUID]map[string]json.RawMessage{}
	images := map[uuid.UUID]string{}
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT l.id, l.marketplace_id, l.variant_id, v.product_id, l.external_sku, l.external_id, l.product_type, l.price_override,
			l.needs_create, l.removing, l.status, v.price, v.barcode, p.title, p.vendor, p.body_html, p.category_id,
			(SELECT m.asset_id FROM product_media m WHERE m.store_id = p.store_id AND m.product_id = p.id AND m.kind = 'image' ORDER BY m.position LIMIT 1)
			FROM channel_listings l JOIN variants v ON v.store_id = l.store_id AND v.id = l.variant_id
			JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
			WHERE l.connection_id = $1 AND (l.needs_push OR l.needs_create OR l.removing) AND (l.status <> 'error' OR l.removing OR NOT l.needs_create)
			ORDER BY l.removing DESC, l.needs_create, l.updated_at LIMIT $2`, c.ID, pushBatch)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (pushRow, error) {
			var p pushRow
			err := r.Scan(&p.ID, &p.MarketplaceID, &p.VariantID, &p.ProductID, &p.SKU, &p.ExternalID, &p.ProductType, &p.Override, &p.NeedsCreate,
				&p.Removing, &p.Status, &p.Price, &p.Barcode, &p.Title, &p.Vendor, &p.Body, &p.CategoryID, &p.Asset)
			return p, err
		})
		if err != nil || len(list) == 0 {
			return err
		}
		variants := make([]uuid.UUID, 0, len(list))
		products := []uuid.UUID{}
		var assets []uuid.UUID
		for _, p := range list {
			variants = append(variants, p.VariantID)
			products = append(products, p.ProductID)
			if p.Asset != nil && p.NeedsCreate {
				assets = append(assets, *p.Asset)
			}
		}
		av, err := s.inventory.AvailabilityOf(ctx, tx, variants)
		if err != nil {
			return err
		}
		for id, a := range av {
			avail[id], limited[id], pre[id] = a.Available, a.Limited, a.PreOrder
		}
		mrows, err := tx.Query(ctx, `SELECT taxonomy_id, external_category, attributes FROM channel_category_mappings WHERE connection_id = $1`, c.ID)
		if err != nil {
			return err
		}
		for mrows.Next() {
			var m Mapping
			var raw []byte
			if err := mrows.Scan(&m.TaxonomyID, &m.ExternalCategory, &raw); err != nil {
				mrows.Close()
				return err
			}
			_ = json.Unmarshal(raw, &m.Attributes)
			mappings[m.TaxonomyID] = m
		}
		mrows.Close()
		// Per-product attributes: metafields in the marketplace.<channel> namespace.
		frows, err := tx.Query(ctx, `SELECT owner_id, key, value FROM metafields WHERE owner_type = 'product' AND owner_id = ANY($1) AND namespace = $2`,
			products, "marketplace."+c.Channel)
		if err == nil {
			for frows.Next() {
				var id uuid.UUID
				var k string
				var v []byte
				if frows.Scan(&id, &k, &v) == nil {
					if meta[id] == nil {
						meta[id] = map[string]json.RawMessage{}
					}
					meta[id][k] = v
				}
			}
			frows.Close()
		}
		if len(assets) > 0 && s.media != nil {
			got, err := s.media.Views(ctx, tx, assets)
			if err != nil {
				return err
			}
			for id, a := range got {
				images[id] = a.URL
			}
		}
		return nil
	})
	if err != nil || len(list) == 0 {
		return err
	}
	storeCurrency := current(ctx).Currency
	for _, p := range list {
		var mkt Marketplace
		for _, m := range c.Marketplaces {
			if m.ID == p.MarketplaceID {
				mkt = m
			}
		}
		if mkt.ID == "" { // no longer sold there
			s.saveListing(ctx, storeID, p.ID, listingUpdate{status: "inactive", clean: true})
			continue
		}
		if p.Removing {
			err := conn.DeleteListing(ctx, creds, c.Settings.Sandbox, p.MarketplaceID, p.SKU)
			if err := fatal(err); err != nil {
				return err
			}
			s.saveListing(ctx, storeID, p.ID, listingUpdate{status: "inactive", clean: true, err: err})
			continue
		}
		price, ok := c.Settings.offerPrice(p.Price, storeCurrency, mkt.Currency)
		if p.Override != nil {
			price, ok = *p.Override, true
		}
		if !ok {
			s.saveListing(ctx, storeID, p.ID, listingUpdate{status: "error", issues: []Issue{{Code: "no_rate", Severity: "ERROR",
				Message: "Set the exchange rate for " + mkt.Currency + " in the channel's settings."}}})
			continue
		}
		qty := c.Settings.UntrackedQuantity
		if limited[p.VariantID] {
			qty = max(avail[p.VariantID]-c.Settings.StockBuffer, 0)
		}
		if pre[p.VariantID] {
			qty = 0 // pre-orders sell on the store only
		}
		offer := Offer{MarketplaceID: p.MarketplaceID, SKU: p.SKU, Currency: mkt.Currency, Price: price, Quantity: qty,
			SkipQuantity: c.Settings.Fulfillment == "marketplace"}
		if p.ProductType != nil {
			offer.ProductType = *p.ProductType
		}
		var res ListingResult
		if p.NeedsCreate {
			push := ListingPush{MarketplaceID: p.MarketplaceID, SKU: p.SKU, Title: p.Title, Brand: p.Vendor, Description: plain(p.Body), Barcode: p.Barcode,
				ImageURL: images[deref(p.Asset)], Offer: offer}
			if m, found, merr := conn.Match(ctx, creds, c.Settings.Sandbox, p.MarketplaceID, p.Barcode); merr == nil && found {
				push.MatchedID, push.ProductType = m.ExternalID, m.ProductType
			} else if err := fatal(merr); err != nil {
				return err
			}
			if push.MatchedID == "" {
				m, mapped := Mapping{}, false
				if p.CategoryID != nil {
					m, mapped = mappings[*p.CategoryID]
				}
				if !mapped {
					s.saveListing(ctx, storeID, p.ID, listingUpdate{status: "error", issues: []Issue{{Code: "no_category", Severity: "ERROR",
						Message: "No " + mkt.Name + " product matches its barcode. Give the product a category and map it to a marketplace category, or add its barcode (EAN/UPC)."}}})
					continue
				}
				push.ProductType, push.Attributes = m.ExternalCategory, map[string]json.RawMessage{}
				for k, v := range m.Attributes {
					push.Attributes[k] = v
				}
				for k, v := range meta[p.ProductID] {
					push.Attributes[k] = v
				}
			}
			res, err = conn.PutListing(ctx, creds, c.Settings.Sandbox, push)
		} else {
			res, err = conn.PatchOffer(ctx, creds, c.Settings.Sandbox, offer)
		}
		if err := fatal(err); err != nil {
			return err
		}
		u := listingUpdate{status: res.Status, issues: res.Issues, external: res.ExternalID, productType: res.ProductType, price: &price, err: err,
			created: p.NeedsCreate, clean: true}
		if !offer.SkipQuantity {
			u.quantity = &qty
		}
		if !p.NeedsCreate && res.Status == "pending" {
			u.status = p.Status // a patch accepted: it stays as it was
		}
		s.saveListing(ctx, storeID, p.ID, u)
	}
	return nil
}

func deref(id *uuid.UUID) uuid.UUID {
	if id == nil {
		return uuid.Nil
	}
	return *id
}

// fatal: errors that stop the whole sync (the credentials, the marketplace
// down); a listing's own refusal is recorded on it instead.
func fatal(err error) error {
	var ce *ChannelError
	if errors.As(err, &ce) && (ce.Auth() || ce.Retryable()) {
		return err
	}
	if err != nil && !errors.As(err, &ce) {
		return err
	}
	return nil
}

type listingUpdate struct {
	status      string
	issues      []Issue
	external    string
	productType string
	price       *int64
	quantity    *int
	err         error
	created     bool
	clean       bool
}

func (s *Service) saveListing(ctx context.Context, storeID, id uuid.UUID, u listingUpdate) {
	if u.err != nil {
		var ce *ChannelError
		msg := "The marketplace refused this listing."
		if errors.As(u.err, &ce) {
			msg = ce.Message
		}
		u.status, u.issues = "error", append(u.issues, Issue{Code: "rejected", Severity: "ERROR", Message: msg})
	}
	if u.issues == nil {
		u.issues = []Issue{}
	}
	raw, _ := json.Marshal(u.issues)
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE channel_listings SET status = $2, errors = $3, external_id = coalesce(nullif($4, ''), external_id),
			product_type = coalesce(nullif($5, ''), product_type), pushed_price = coalesce($6, pushed_price), pushed_quantity = coalesce($7, pushed_quantity),
			needs_create = CASE WHEN $8 THEN false ELSE needs_create END, needs_push = CASE WHEN $9 THEN false ELSE needs_push END,
			removing = CASE WHEN $2 = 'inactive' THEN false ELSE removing END, last_pushed_at = now(), last_checked_at = now() WHERE id = $1`,
			id, u.status, raw, u.external, u.productType, u.price, u.quantity, u.created || u.status == "error", u.clean)
		return err
	})
	if err != nil {
		s.log.WarnContext(ctx, "marketplaces: listing not saved", slog.String("listing", id.String()), slog.Any("error", err))
	}
}

// checkListings asks about listings the marketplace is still reviewing.
func (s *Service) checkListings(ctx context.Context, storeID uuid.UUID, c connRow, conn Connector, creds Creds) error {
	type row struct {
		id       uuid.UUID
		mkt, sku string
	}
	var list []row
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id, marketplace_id, external_sku FROM channel_listings WHERE connection_id = $1 AND status = 'pending'
			AND NOT needs_create AND (last_checked_at IS NULL OR last_checked_at < $2) ORDER BY last_checked_at NULLS FIRST LIMIT 50`,
			c.ID, s.now().Add(-2*time.Minute))
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
			var x row
			err := r.Scan(&x.id, &x.mkt, &x.sku)
			return x, err
		})
		return err
	}); err != nil {
		return err
	}
	errorsFound := 0
	for _, l := range list {
		res, err := conn.ListingStatus(ctx, creds, c.Settings.Sandbox, l.mkt, l.sku)
		if err := fatal(err); err != nil {
			return err
		}
		if res.Status == "error" {
			errorsFound++
		}
		raw, _ := json.Marshal(nonNil(res.Issues))
		if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
			_, err := tx.Exec(ctx, `UPDATE channel_listings SET status = $2, errors = $3, external_id = coalesce(nullif($4, ''), external_id),
				product_type = coalesce(nullif($5, ''), product_type), last_checked_at = now() WHERE id = $1`, l.id, res.Status, raw, res.ExternalID, res.ProductType)
			return err
		}); err != nil {
			return err
		}
	}
	if errorsFound > 0 {
		s.notifyOnce(ctx, storeID, c, "listings", "Some "+c.Name+" listings need attention",
			strconv.Itoa(errorsFound)+" listings were refused. Open Sales channels to see why and fix them.")
	}
	return nil
}

func nonNil(list []Issue) []Issue {
	if list == nil {
		return []Issue{}
	}
	return list
}

// ---------- orders ----------

// Import brings in new and changed orders from every connection.
func (s *Service) Import(ctx context.Context, storeID uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	ctx = audit.WithActor(ctx, audit.Actor{Type: "system", Name: "marketplaces"})
	var conns []connRow
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+connCols+` FROM channel_connections WHERE status IN ('connected', 'error')`)
		if err != nil {
			return err
		}
		conns, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (connRow, error) { return scanConn(r) })
		return err
	}); err != nil {
		return err
	}
	for _, c := range conns {
		if !c.Settings.ImportOrders || IsCatalog(c.Channel) { // catalogs bring visits, not orders
			continue
		}
		creds, err := s.creds(storeID, c)
		if err != nil {
			continue
		}
		since := s.now().Add(-24 * time.Hour)
		if c.LastOrderSyncAt != nil {
			since = c.LastOrderSyncAt.Add(-10 * time.Minute) // overlap: orders updated while we asked
		}
		started := s.now()
		list, err := s.connectors[c.Channel].PullOrders(ctx, creds, c.Settings.Sandbox, c.MarketplaceIDs, since)
		if err != nil {
			s.connFailed(ctx, storeID, c, err)
			continue
		}
		failed := 0
		for _, mo := range list {
			if err := s.importOrder(ctx, storeID, c, mo); err != nil {
				failed++
				s.log.WarnContext(ctx, "marketplaces: order not imported", slog.String("order", mo.ID), slog.Any("error", err))
			}
		}
		if failed > 0 {
			s.notifyOnce(ctx, storeID, c, "orders", c.Name+" orders couldn't be imported",
				strconv.Itoa(failed)+" orders couldn't be added. They're retried on the next sync.")
			continue // keep the window: they're tried again
		}
		if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
			_, err := tx.Exec(ctx, `UPDATE channel_connections SET last_order_sync_at = $2 WHERE id = $1`, c.ID, started)
			return err
		}); err != nil {
			return err
		}
		s.connOK(ctx, storeID, c.ID, "")
	}
	return nil
}

func (s *Service) importOrder(ctx context.Context, storeID uuid.UUID, c connRow, mo MarketOrder) error {
	name := s.connectors[c.Channel].Info().Name
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var orderID *uuid.UUID
		var status string
		err := tx.QueryRow(ctx, `SELECT order_id, status FROM channel_orders WHERE connection_id = $1 AND external_order_id = $2 FOR UPDATE`,
			c.ID, mo.ID).Scan(&orderID, &status)
		known := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		switch mo.Status {
		case "cancelled":
			if !known || orderID == nil || status == "cancelled" {
				return nil
			}
			if err := s.orders.CancelMarketplaceOrder(ctx, tx, *orderID, name); err != nil && !errors.Is(err, orders.ErrHasFulfillment) {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE channel_orders SET status = 'cancelled', raw = $3, synced_at = now() WHERE connection_id = $1 AND external_order_id = $2`,
				c.ID, mo.ID, mo.Raw)
			return err
		case "unshipped", "partially_shipped", "shipped":
		default: // pending (not paid yet), unfulfillable: not an order yet
			return nil
		}
		if known && orderID != nil {
			return nil // imported already: never twice
		}
		storeCurrency := current(ctx).Currency
		in := orders.MarketplaceOrderInput{Source: "marketplace_" + c.Channel, ChannelName: name, ExternalID: mo.ID, Email: mo.BuyerEmail,
			Address: mo.Address, FulfilledByMarketplace: mo.FulfilledBy == "marketplace", PlacedAt: mo.CreatedAt}
		if mo.Address != nil {
			in.Phone = mo.Address.Phone
		}
		var items []map[string]any
		for _, it := range mo.Items {
			if it.Quantity <= 0 {
				continue
			}
			var variantID *uuid.UUID
			var v uuid.UUID
			if err := tx.QueryRow(ctx, `SELECT variant_id FROM channel_listings WHERE connection_id = $1 AND marketplace_id = $2 AND external_sku = $3`,
				c.ID, mo.MarketplaceID, it.SKU).Scan(&v); err == nil {
				variantID = &v
			} else if err := tx.QueryRow(ctx, `SELECT id FROM variants WHERE sku = $1 ORDER BY created_at LIMIT 1`, it.SKU).Scan(&v); err == nil {
				variantID = &v // sold there before it was listed from here
			}
			total := c.Settings.toStore(it.ItemTotal, storeCurrency, mo.Currency)
			in.Lines = append(in.Lines, orders.MarketplaceLine{VariantID: variantID, Title: it.Title, SKU: it.SKU, Quantity: it.Quantity,
				UnitPrice: total / it.Quantity})
			in.Shipping += c.Settings.toStore(it.Shipping, storeCurrency, mo.Currency)
			in.Discount += c.Settings.toStore(it.Discount, storeCurrency, mo.Currency)
			items = append(items, map[string]any{"order_item_id": it.OrderItemID, "sku": it.SKU, "quantity": it.Quantity})
		}
		if len(in.Lines) == 0 {
			return nil
		}
		sp, err := tx.PgxTx().Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = sp.Rollback(ctx) }()
		id, perr := s.orders.CreateMarketplaceOrder(ctx, tx, in)
		fulfilledBy := map[bool]string{true: "marketplace", false: "merchant"}[in.FulfilledByMarketplace]
		if perr != nil {
			if err := sp.Rollback(ctx); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO channel_orders (store_id, connection_id, external_order_id, marketplace_id, raw, status, fulfilled_by, currency,
				gross, error) VALUES ($1, $2, $3, $4, $5, 'error', $6, $7, $8, $9)
				ON CONFLICT (store_id, connection_id, external_order_id) DO UPDATE SET error = $9, raw = $5, synced_at = now()`,
				tx.StoreID(), c.ID, mo.ID, mo.MarketplaceID, mo.Raw, fulfilledBy, mo.Currency, mo.GrandTotal, perr.Error())
			if err != nil {
				return err
			}
			return perr
		}
		if err := sp.Commit(ctx); err != nil {
			return err
		}
		// Which of our lines is which of theirs (for the shipment confirmation).
		rows, err := tx.Query(ctx, `SELECT id, sku, quantity FROM order_lines WHERE order_id = $1 AND parent_line_id IS NULL ORDER BY position`, id)
		if err != nil {
			return err
		}
		type ol struct {
			id  uuid.UUID
			sku string
			qty int64
		}
		lines, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ol, error) {
			var x ol
			err := r.Scan(&x.id, &x.sku, &x.qty)
			return x, err
		})
		if err != nil {
			return err
		}
		used := map[uuid.UUID]bool{}
		for _, item := range items {
			for _, l := range lines {
				if !used[l.id] && (l.sku == item["sku"] || l.sku == "") && l.qty == item["quantity"] {
					item["line_id"], used[l.id] = l.id.String(), true
					break
				}
			}
		}
		itemsRaw, _ := json.Marshal(items)
		st := "imported"
		if in.FulfilledByMarketplace || mo.Status == "shipped" {
			st = "shipped"
		}
		_, err = tx.Exec(ctx, `INSERT INTO channel_orders (store_id, connection_id, external_order_id, marketplace_id, order_id, raw, status, fulfilled_by,
			currency, gross, items) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			ON CONFLICT (store_id, connection_id, external_order_id) DO UPDATE SET order_id = $5, raw = $6, status = $7, error = NULL, items = $11,
			synced_at = now()`, tx.StoreID(), c.ID, mo.ID, mo.MarketplaceID, id, mo.Raw, st, fulfilledBy, mo.Currency, mo.GrandTotal, itemsRaw)
		return err
	})
}

// confirmShipments sends tracking for fulfilments of marketplace orders.
func (s *Service) confirmShipments(ctx context.Context, storeID uuid.UUID, c connRow, conn Connector, creds Creds) error {
	type pending struct {
		external, mkt string
		orderID       uuid.UUID
		items         []map[string]any
		shipments     []map[string]any
	}
	var list []pending
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT external_order_id, marketplace_id, order_id, items, shipments FROM channel_orders
			WHERE connection_id = $1 AND order_id IS NOT NULL AND shipments @> '[{"confirmed": false}]' LIMIT 50`, c.ID)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (pending, error) {
			var p pending
			var items, ships []byte
			err := r.Scan(&p.external, &p.mkt, &p.orderID, &items, &ships)
			_ = json.Unmarshal(items, &p.items)
			_ = json.Unmarshal(ships, &p.shipments)
			return p, err
		})
		return err
	}); err != nil {
		return err
	}
	for _, p := range list {
		changed := false
		for i, sh := range p.shipments {
			if sh["confirmed"] == true {
				continue
			}
			fid, _ := uuid.Parse(sh["fulfillment_id"].(string))
			var carrier, tracking string
			var at time.Time
			var lines []ShipmentItem
			if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
				if err := tx.QueryRow(ctx, `SELECT tracking_company, tracking_number, created_at FROM fulfillments WHERE id = $1`, fid).Scan(&carrier, &tracking,
					&at); err != nil {
					return err
				}
				rows, err := tx.Query(ctx, `SELECT order_line_id, quantity FROM fulfillment_lines WHERE fulfillment_id = $1`, fid)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var lid uuid.UUID
					var q int64
					if err := rows.Scan(&lid, &q); err != nil {
						return err
					}
					for _, it := range p.items {
						if it["line_id"] == lid.String() {
							lines = append(lines, ShipmentItem{OrderItemID: it["order_item_id"].(string), Quantity: q})
						}
					}
				}
				return rows.Err()
			}); err != nil {
				if errors.Is(err, pgx.ErrNoRows) { // the fulfilment was removed
					p.shipments[i]["confirmed"], changed = true, true
					continue
				}
				return err
			}
			if len(lines) == 0 {
				p.shipments[i]["confirmed"], p.shipments[i]["skipped"], changed = true, true, true
				continue
			}
			if tracking == "" {
				continue // waits for a tracking number (added to the fulfilment)
			}
			err := conn.ConfirmShipment(ctx, creds, c.Settings.Sandbox, Shipment{OrderID: p.external, MarketplaceID: p.mkt,
				PackageRef: strconv.Itoa(i + 1), Carrier: carrier, Tracking: tracking, ShippedAt: at, Items: lines})
			if err := fatal(err); err != nil {
				return err
			}
			if err != nil {
				var ce *ChannelError
				_ = errors.As(err, &ce)
				p.shipments[i]["error"] = ce.Message
				s.notifyOnce(ctx, storeID, c, "shipments", c.Name+" didn't accept a shipment",
					"Order "+p.external+": "+ce.Message+" Fix the tracking on the order's fulfilment.")
				changed = true
				continue
			}
			p.shipments[i]["confirmed"], p.shipments[i]["at"], p.shipments[i]["tracking"], changed = true, s.now(), tracking, true
			delete(p.shipments[i], "error")
		}
		if !changed {
			continue
		}
		raw, _ := json.Marshal(p.shipments)
		if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
			_, err := tx.Exec(ctx, `UPDATE channel_orders SET shipments = $3, status = CASE WHEN status = 'imported' THEN 'shipped' ELSE status END
				WHERE connection_id = $1 AND external_order_id = $2`, c.ID, p.external, raw)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// Fees imports settled fees for shipped orders (the last 30 days).
func (s *Service) Fees(ctx context.Context, storeID uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	type row struct {
		conn     connRow
		external string
	}
	var list []row
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT co.external_order_id, c.`+strings.ReplaceAll(connCols, ", ", ", c.")+` FROM channel_orders co
			JOIN channel_connections c ON c.store_id = co.store_id AND c.id = co.connection_id
			WHERE co.fees IS NULL AND co.status = 'shipped' AND co.synced_at > now() - interval '30 days' AND c.status IN ('connected', 'error') LIMIT 100`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r row
			var hint, settings []byte
			if err := rows.Scan(&r.external, &r.conn.ID, &r.conn.Channel, &r.conn.Name, &r.conn.MarketplaceIDs, &r.conn.Status, &r.conn.credsEnc, &hint,
				&settings, &r.conn.LastOrderSyncAt, &r.conn.LastStockSyncAt, &r.conn.LastError, &r.conn.CreatedAt, &r.conn.Version, &r.conn.LastStatusAt); err != nil {
				return err
			}
			r.conn.Settings = defaults()
			_ = json.Unmarshal(settings, &r.conn.Settings)
			list = append(list, r)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	for _, r := range list {
		creds, err := s.creds(storeID, r.conn)
		if err != nil {
			continue
		}
		fees, _, ok, err := s.connectors[r.conn.Channel].OrderFees(ctx, creds, r.conn.Settings.Sandbox, r.external)
		if err != nil || !ok {
			continue
		}
		if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
			_, err := tx.Exec(ctx, `UPDATE channel_orders SET fees = $3 WHERE connection_id = $1 AND external_order_id = $2`, r.conn.ID, r.external, fees)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// Reconcile pushes every live listing again (nightly): whatever a missed
// event or a change on the marketplace's side left out of step.
func (s *Service) Reconcile(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `UPDATE channel_listings SET needs_push = true WHERE status IN ('active', 'pending') AND NOT needs_create AND NOT removing`)
	return err
}

// ---------- connection health ----------

func plain(html string) string {
	var b strings.Builder
	in := false
	for _, r := range html {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
			b.WriteRune(' ')
		case !in:
			b.WriteRune(r)
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	if len(out) > 2000 {
		out = out[:2000]
	}
	return out
}

func (s *Service) connFailed(ctx context.Context, storeID uuid.UUID, c connRow, err error) {
	msg := "The marketplace couldn't be reached. Sync is retried in a minute."
	var ce *ChannelError
	auth := false
	if errors.As(err, &ce) {
		msg, auth = ce.Message, ce.Auth()
		if auth {
			msg = c.Name + " no longer accepts this connection's credentials. Connect the account again."
		}
	}
	s.log.WarnContext(ctx, "marketplaces: sync failed", slog.String("connection", c.ID.String()), slog.Any("error", err))
	_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE channel_connections SET last_error = $2, status = CASE WHEN $3 THEN 'error' ELSE status END WHERE id = $1`, c.ID, msg, auth)
		return err
	})
	if auth {
		s.notifyOnce(ctx, storeID, c, "auth", c.Name+" is disconnected", msg)
	}
}

func (s *Service) connOK(ctx context.Context, storeID, id uuid.UUID, col string) {
	set := ""
	if col != "" {
		set = ", " + col + " = now()"
	}
	_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		// nosemgrep: sql-string-concat -- col is a fixed column name
		_, err := tx.Exec(ctx, `UPDATE channel_connections SET last_error = NULL, status = CASE WHEN status = 'error' THEN 'connected' ELSE status END`+set+
			` WHERE id = $1`, id)
		return err
	})
}

// notifyOnce tells the staff about a problem, at most once a day per kind.
func (s *Service) notifyOnce(ctx context.Context, storeID uuid.UUID, c connRow, kind, title, body string) {
	if s.notify == nil || s.rc == nil {
		return
	}
	key := "s:" + storeID.String() + ":channel_alert:" + c.ID.String() + ":" + kind
	if ok, err := s.rc.SetNX(ctx, key, "1", 24*time.Hour).Result(); err != nil || !ok {
		return
	}
	_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "channel_problem", Title: title, Body: body, Link: "/settings/channels",
			Severity: "warning", Permission: authz.ChannelsManage})
	})
}

// ---------- jobs ----------

type SyncArgs struct{}

func (SyncArgs) Kind() string { return "marketplaces.sync" }

// SyncWorker pushes listing changes and confirms shipments (every 20 s).
type SyncWorker struct {
	river.WorkerDefaults[SyncArgs]
	Marketplaces *Service
	Pool         *pgxpool.Pool
}

func (w *SyncWorker) Timeout(*river.Job[SyncArgs]) time.Duration { return 10 * time.Minute }

func (w *SyncWorker) Work(ctx context.Context, _ *river.Job[SyncArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT DISTINCT store_id FROM channel_listings WHERE needs_push OR needs_create OR removing OR status = 'pending'
		UNION SELECT DISTINCT store_id FROM channel_orders WHERE shipments @> '[{"confirmed": false}]'
		UNION SELECT store_id FROM channel_connections WHERE channel IN ('meta', 'google') AND status IN ('connected', 'error')
		  AND (last_status_at IS NULL OR last_status_at < now() - interval '15 minutes')`)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range stores {
		if err := w.Marketplaces.Sync(ctx, id); err != nil {
			w.Marketplaces.log.WarnContext(ctx, "marketplaces sync", slog.String("store", id.String()), slog.Any("error", err))
		}
	}
	return nil
}

func SyncJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(20*time.Second),
		func() (river.JobArgs, *river.InsertOpts) { return SyncArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

type ImportArgs struct{}

func (ImportArgs) Kind() string { return "marketplaces.import_orders" }

// ImportWorker imports orders every 3 minutes, and settled fees.
type ImportWorker struct {
	river.WorkerDefaults[ImportArgs]
	Marketplaces *Service
	Pool         *pgxpool.Pool
}

func (w *ImportWorker) Timeout(*river.Job[ImportArgs]) time.Duration { return 15 * time.Minute }

func (w *ImportWorker) Work(ctx context.Context, _ *river.Job[ImportArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT DISTINCT store_id FROM channel_connections WHERE status IN ('connected', 'error')`)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range stores {
		if err := w.Marketplaces.Import(ctx, id); err != nil {
			w.Marketplaces.log.WarnContext(ctx, "marketplaces import", slog.String("store", id.String()), slog.Any("error", err))
		}
		if err := w.Marketplaces.Fees(ctx, id); err != nil {
			w.Marketplaces.log.WarnContext(ctx, "marketplaces fees", slog.String("store", id.String()), slog.Any("error", err))
		}
	}
	return nil
}

func ImportJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(3*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return ImportArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

type ReconcileArgs struct{}

func (ReconcileArgs) Kind() string { return "marketplaces.reconcile" }

type ReconcileWorker struct {
	river.WorkerDefaults[ReconcileArgs]
	Marketplaces *Service
}

func (w *ReconcileWorker) Work(ctx context.Context, _ *river.Job[ReconcileArgs]) error {
	return w.Marketplaces.Reconcile(ctx)
}

func ReconcileJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return ReconcileArgs{}, nil }, nil)
}
