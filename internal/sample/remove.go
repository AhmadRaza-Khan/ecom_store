package sample

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Removal (specs 32 §2): in dependency order — orders, customers,
// discounts, collections, products (and their stock, media links and
// translations), articles and the blog, pages, pictures, menu items, then
// the settings sample data turned on. Items the merchant edited stay when
// asked, as their own data. Idempotent: a re-run removes what's left.

// remove is the merchant's removal: clear, verify, mark removed.
func (s *Service) remove(ctx context.Context, storeID, batch uuid.UUID, keepEdited bool) error {
	ctx, _, err := s.workCtx(ctx, storeID)
	if err != nil {
		return err
	}
	if err := s.clear(ctx, batch, keepEdited); err != nil {
		return err
	}
	left, err := s.leftovers(ctx, batch)
	if err != nil {
		return err
	}
	if left > 0 {
		return fmt.Errorf("sample data: %d rows still present after removal", left)
	}
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE seed_batches SET status = 'removed', removed_at = now(), version = version + 1 WHERE id = $1`, batch); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE store_settings SET sample_in_reports = false`); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "sample_data.removed", ResourceType: "store", ResourceID: storeID.String(),
			Metadata: map[string]any{"batch": batch, "keep_edited": keepEdited}})
	})
	if err == nil {
		s.purgeStorefront(ctx, storeID)
	}
	return err
}

func (s *Service) records(ctx context.Context, batch uuid.UUID) (map[string][]uuid.UUID, error) {
	out := map[string][]uuid.UUID{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT resource_type, resource_id FROM seed_records WHERE batch_id = $1`, batch)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t string
			var id uuid.UUID
			if err := rows.Scan(&t, &id); err != nil {
				return err
			}
			out[t] = append(out[t], id)
		}
		return rows.Err()
	})
	return out, err
}

// clear removes a batch's rows. keepEdited keeps what the merchant changed.
func (s *Service) clear(ctx context.Context, batch uuid.UUID, keepEdited bool) error {
	recs, err := s.records(ctx, batch)
	if err != nil || len(recs) == 0 {
		return err
	}
	kept := map[string][]uuid.UUID{}
	if keepEdited {
		if kept, err = s.keepEdited(ctx, batch); err != nil {
			return err
		}
	}
	drop := func(typ string) []uuid.UUID {
		var out []uuid.UUID
		for _, id := range recs[typ] {
			if !slices.Contains(kept[typ], id) {
				out = append(out, id)
			}
		}
		return out
	}
	steps := []struct {
		name string
		fn   func() error
	}{
		{"orders", func() error { return s.removeOrders(ctx, drop("order")) }},
		{"customers", func() error { return s.removeCustomers(ctx, batch, drop("customer")) }},
		{"discounts", func() error {
			return each(drop("discount"), func(id uuid.UUID) error { return s.discounts.Delete(ctx, id) })
		}},
		{"collections", func() error {
			return each(drop("collection"), func(id uuid.UUID) error { return s.catalog.DeleteCollection(ctx, id) })
		}},
		{"products", func() error { return s.removeProducts(ctx, drop("product")) }},
		{"articles", func() error { return s.removeArticles(ctx, drop("article"), drop("blog")) }},
		{"pages", func() error { return s.removePages(ctx, drop("page")) }},
		{"pictures", func() error { return s.removeAssets(ctx, drop("asset")) }},
		{"menus", func() error { return s.removeMenuItems(ctx, recs["menu_item"]) }},
		{"settings", func() error { return s.revertSettings(ctx, recs, len(kept["product"]) > 0) }},
	}
	for _, st := range steps {
		if err := st.fn(); err != nil {
			return fmt.Errorf("sample data: removing %s: %w", st.name, err)
		}
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		// What stays is the merchant's now; the rest of the provenance stays
		// with the batch (the verification reads it).
		if _, err := tx.Exec(ctx, `DELETE FROM translations WHERE resource_id = ANY($1)`, removedIDs(recs, kept)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE seed_batches SET kept = $2 WHERE id = $1`, batch, keptJSON(kept))
		return err
	})
}

// each runs fn for every id; already gone is fine.
func each(list []uuid.UUID, fn func(uuid.UUID) error) error {
	for _, id := range list {
		if err := fn(id); err != nil && !gone(err) {
			return err
		}
	}
	return nil
}

func gone(err error) bool {
	var e *errs.Error
	return errors.Is(err, pgx.ErrNoRows) || errors.Is(err, catalog.ErrNotFound) || (errors.As(err, &e) && e.Kind == errs.KindNotFound)
}

// keepEdited takes the edited rows out of the batch: no sample flag, no
// provenance; they're the merchant's.
func (s *Service) keepEdited(ctx context.Context, batch uuid.UUID) (map[string][]uuid.UUID, error) {
	kept := map[string][]uuid.UUID{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		for typ, table := range editable {
			rows, err := tx.Query(ctx, `SELECT r.resource_id FROM seed_records r JOIN `+table+` t ON t.store_id = r.store_id AND t.id = r.resource_id
				WHERE r.batch_id = $1 AND r.resource_type = $2 AND r.version_at_seed IS NOT NULL AND t.version > r.version_at_seed`, batch, typ)
			if err != nil {
				return err
			}
			list, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil {
				return err
			}
			if len(list) == 0 {
				continue
			}
			kept[typ] = list
			if flaggedTable, ok := flagged[typ]; ok {
				if _, err := tx.Exec(ctx, `UPDATE `+flaggedTable+` SET is_sample = false WHERE id = ANY($1)`, list); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `DELETE FROM seed_records WHERE batch_id = $1 AND resource_type = $2 AND resource_id = ANY($3)`, batch, typ, list); err != nil {
				return err
			}
		}
		// A kept article keeps its blog.
		if len(kept["article"]) > 0 {
			rows, err := tx.Query(ctx, `SELECT DISTINCT blog_id FROM articles WHERE id = ANY($1)`, kept["article"])
			if err != nil {
				return err
			}
			blogs, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil {
				return err
			}
			kept["blog"] = append(kept["blog"], blogs...)
			if _, err := tx.Exec(ctx, `DELETE FROM seed_records WHERE batch_id = $1 AND resource_type = 'blog' AND resource_id = ANY($2)`, batch, blogs); err != nil {
				return err
			}
		}
		return nil
	})
	return kept, err
}

// ---------- orders ----------

// orderSide: rows about an order that aren't removed with it by cascade.
var orderSide = []string{"payment_attempts", "discount_redemptions", "conversion_events", "review_requests", "gift_card_transactions", "shipments"}

// removeOrders deletes sample orders. Orders, refunds and payments are
// append-only for the app (accounting); the platform role removes the
// sample ones, every statement scoped to the store and the sample flags.
func (s *Service) removeOrders(ctx context.Context, list []uuid.UUID) error {
	storeID := storeOf(ctx)
	ev := outbox.Emitter{Jobs: s.jobs}
	for len(list) > 0 {
		chunk := list[:min(len(list), 200)]
		list = list[len(chunk):]
		err := pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
			// Only orders that are sample orders, and only their test payments.
			rows, err := tx.Query(ctx, `SELECT id FROM orders WHERE store_id = $1 AND id = ANY($2) AND is_sample`, storeID, chunk)
			if err != nil {
				return err
			}
			mine, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil || len(mine) == 0 {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM payment_transactions WHERE store_id = $1 AND order_id = ANY($2) AND provider = 'sample' AND test`,
				storeID, mine); err != nil {
				return err
			}
			for _, t := range orderSide {
				if _, err := tx.Exec(ctx, `DELETE FROM `+t+` WHERE store_id = $1 AND order_id = ANY($2)`, storeID, mine); err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, `DELETE FROM orders WHERE store_id = $1 AND id = ANY($2) AND is_sample`, storeID, mine)
			return err
		})
		if err != nil {
			return err
		}
		err = s.inStore(ctx, func(tx db.TenantTx) error {
			if _, err := tx.Exec(ctx, `UPDATE product_reviews SET order_id = NULL WHERE order_id = ANY($1)`, chunk); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE analytics_sessions SET order_id = NULL, converted = false WHERE order_id = ANY($1)`, chunk); err != nil {
				return err
			}
			for _, id := range chunk {
				// Reports drop the order; the search index forgets it.
				if err := s.analytics.SyncOrder(ctx, tx, id); err != nil {
					return err
				}
				if err := ev.Emit(ctx, tx, "order.deleted", outbox.Resource{Type: "order", ID: id.String()}, nil); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// ---------- customers ----------

// customerSide: a customer's own rows (no cascade on customers).
var customerSide = []string{"customer_tags", "customer_addresses", "customer_marketing_consents", "customer_events", "customer_credentials",
	"customer_sessions", "customer_identities", "customer_tokens", "privacy_requests", "segment_members", "marketing_flow_runs",
	"marketing_messages", "stock_notifications", "wishlist_items"}

func (s *Service) removeCustomers(ctx context.Context, batch uuid.UUID, list []uuid.UUID) error {
	if len(list) == 0 {
		return nil
	}
	ev := outbox.Emitter{Jobs: s.jobs}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		// Someone real ordered as a sample customer: they stay, as a customer.
		rows, err := tx.Query(ctx, `SELECT DISTINCT customer_id FROM orders WHERE customer_id = ANY($1) AND NOT is_sample`, list)
		if err != nil {
			return err
		}
		real, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		if len(real) > 0 {
			if _, err := tx.Exec(ctx, `UPDATE customers SET is_sample = false WHERE id = ANY($1)`, real); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM seed_records WHERE batch_id = $1 AND resource_type = 'customer' AND resource_id = ANY($2)`, batch, real); err != nil {
				return err
			}
		}
		var drop []uuid.UUID
		for _, id := range list {
			if !slices.Contains(real, id) {
				drop = append(drop, id)
			}
		}
		if len(drop) == 0 {
			return nil
		}
		for _, t := range []string{"carts", "checkouts", "draft_orders", "product_reviews", "return_requests", "gift_cards"} {
			if _, err := tx.Exec(ctx, `UPDATE `+t+` SET customer_id = NULL WHERE customer_id = ANY($1)`, drop); err != nil {
				return err
			}
		}
		// Customers and their consent history are kept for the record from
		// the app; the platform role removes the sample ones.
		if err := pgx.BeginFunc(ctx, s.platform, func(ptx pgx.Tx) error {
			storeID := tx.StoreID()
			rows, err := ptx.Query(ctx, `SELECT id FROM customers WHERE store_id = $1 AND id = ANY($2) AND is_sample`, storeID, drop)
			if err != nil {
				return err
			}
			mine, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil || len(mine) == 0 {
				return err
			}
			for _, t := range customerSide {
				if _, err := ptx.Exec(ctx, `DELETE FROM `+t+` WHERE store_id = $1 AND customer_id = ANY($2)`, storeID, mine); err != nil {
					return err
				}
			}
			if _, err := ptx.Exec(ctx, `DELETE FROM metafields WHERE store_id = $1 AND owner_type = 'customer' AND owner_id = ANY($2)`, storeID, mine); err != nil {
				return err
			}
			_, err = ptx.Exec(ctx, `DELETE FROM customers WHERE store_id = $1 AND id = ANY($2) AND is_sample`, storeID, mine)
			return err
		}); err != nil {
			return err
		}
		for _, id := range drop {
			if err := ev.Emit(ctx, tx, "customer.deleted", outbox.Resource{Type: "customer", ID: id.String()}, nil); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---------- products ----------

func (s *Service) removeProducts(ctx context.Context, list []uuid.UUID) error {
	// The catalog's delete first: collections, publications, media links,
	// search and feeds hear about it.
	if err := each(list, func(id uuid.UUID) error { return s.catalog.Delete(ctx, id) }); err != nil {
		return err
	}
	storeID := storeOf(ctx)
	for len(list) > 0 {
		chunk := list[:min(len(list), 200)]
		list = list[len(chunk):]
		// The stock ledger is append-only for the app; the platform role
		// removes the sample products' entries with them.
		err := pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id FROM products WHERE store_id = $1 AND id = ANY($2) AND is_sample`, storeID, chunk)
			if err != nil {
				return err
			}
			mine, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil || len(mine) == 0 {
				return err
			}
			items := `SELECT i.id FROM inventory_items i JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
				WHERE v.store_id = $1 AND v.product_id = ANY($2)`
			for _, q := range []string{
				`DELETE FROM inventory_adjustments WHERE store_id = $1 AND inventory_item_id IN (` + items + `)`,
				`DELETE FROM inventory_reservations WHERE store_id = $1 AND inventory_item_id IN (` + items + `)`,
				`DELETE FROM metafields WHERE store_id = $1 AND owner_type = 'product' AND owner_id = ANY($2)`,
				`DELETE FROM metafields WHERE store_id = $1 AND owner_type = 'variant' AND owner_id IN (SELECT id FROM variants WHERE store_id = $1 AND product_id = ANY($2))`,
				`DELETE FROM asset_references WHERE store_id = $1 AND ref_type = 'product' AND ref_id = ANY($2::uuid[]::text[])`,
				`DELETE FROM rollup_product_daily WHERE store_id = $1 AND product_id = ANY($2)`,
				`DELETE FROM product_sales_ranks WHERE store_id = $1 AND product_id = ANY($2)`,
				`DELETE FROM products WHERE store_id = $1 AND id = ANY($2) AND is_sample`,
			} {
				if _, err := tx.Exec(ctx, q, storeID, mine); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// ---------- content ----------

func (s *Service) removeArticles(ctx context.Context, articles, blogs []uuid.UUID) error {
	if len(articles) > 0 {
		if err := s.content.DeleteArticles(ctx, articles); err != nil && !gone(err) {
			return err
		}
	}
	return each(blogs, func(id uuid.UUID) error {
		var others bool
		if err := s.inStore(ctx, func(tx db.TenantTx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM articles WHERE blog_id = $1)`, id).Scan(&others)
		}); err != nil || others {
			return err // the merchant wrote in it: the blog stays
		}
		return s.content.DeleteBlog(ctx, id)
	})
}

func (s *Service) removePages(ctx context.Context, list []uuid.UUID) error {
	if len(list) == 0 {
		return nil
	}
	if err := s.content.DeletePages(ctx, list); err != nil && !gone(err) {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `DELETE FROM pages WHERE id = ANY($1) AND is_sample`, list)
		return err
	})
}

// removeAssets deletes the pictures nothing kept uses any more.
func (s *Service) removeAssets(ctx context.Context, list []uuid.UUID) error {
	return each(list, func(id uuid.UUID) error {
		var used bool
		if err := s.inStore(ctx, func(tx db.TenantTx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM asset_references WHERE asset_id = $1)
				OR EXISTS (SELECT 1 FROM product_media m JOIN products p ON p.store_id = m.store_id AND p.id = m.product_id WHERE m.asset_id = $1 AND p.deleted_at IS NULL)
				OR EXISTS (SELECT 1 FROM collections WHERE image_asset_id = $1) OR EXISTS (SELECT 1 FROM articles WHERE image_asset_id = $1)`, id).Scan(&used)
		}); err != nil || used {
			return err
		}
		return s.media.Delete(ctx, id, true)
	})
}

// removeMenuItems takes out the items sample data added, and any item
// still linking to something that's gone.
func (s *Service) removeMenuItems(ctx context.Context, added []uuid.UUID) error {
	menus, err := s.content.Menus(ctx)
	if err != nil {
		return err
	}
	ids := map[string]bool{}
	for _, id := range added {
		ids[id.String()] = true
	}
	var prune func([]content.MenuItem) ([]content.MenuItem, bool)
	prune = func(items []content.MenuItem) ([]content.MenuItem, bool) {
		out := []content.MenuItem{}
		changed := false
		for _, it := range items {
			if ids[it.ID] || (it.Missing && it.Ref != "") {
				changed = true
				continue
			}
			kids, c := prune(it.Items)
			it.Items, it.Href, it.Missing = kids, "", false
			changed = changed || c
			out = append(out, it)
		}
		return out, changed
	}
	for _, m := range menus {
		items, changed := prune(m.Items)
		if !changed {
			continue
		}
		if _, err := s.content.SaveMenu(ctx, &m.ID, content.MenuInput{Version: m.Version, Handle: m.Handle, Title: m.Title, Items: items}); err != nil {
			return fmt.Errorf("menu %s: %w", m.Handle, err)
		}
	}
	return nil
}

// ---------- settings ----------

func (s *Service) revertSettings(ctx context.Context, recs map[string][]uuid.UUID, productsKept bool) error {
	if !productsKept {
		if err := each(recs["metafield_definition"], func(id uuid.UUID) error { return s.catalog.DeleteDefinition(ctx, id, true) }); err != nil {
			return err
		}
	}
	if err := each(recs["pickup"], func(loc uuid.UUID) error {
		l, err := s.inventory.Location(ctx, loc)
		if err != nil || !l.PickupEnabled {
			return err
		}
		_, err = s.inventory.SetPickup(ctx, loc, inventory.PickupInput{Enabled: false, ReadyTime: l.PickupReadyTime, Instructions: l.PickupInstructions})
		return err
	}); err != nil {
		return err
	}
	return each(recs["local_delivery"], func(loc uuid.UUID) error {
		v, err := s.shipping.LocalDelivery(ctx, loc)
		if err != nil || !v.Enabled {
			return err
		}
		in := shipping.LocalDeliveryInput{Enabled: false, Instructions: v.Instructions, Schedule: v.Schedule, Version: v.Version,
			Latitude: v.Location.Latitude, Longitude: v.Location.Longitude}
		for _, a := range v.Areas {
			id := a.ID
			in.Areas = append(in.Areas, shipping.AreaInput{ID: &id, Name: a.Name, Kind: a.Kind, RadiusKm: a.RadiusKm, Polygon: a.Polygon,
				Codes: a.Codes, Price: a.Price, MinOrder: a.MinOrder, FreeOver: a.FreeOver})
		}
		_, err = s.shipping.UpdateLocalDelivery(ctx, loc, in)
		return err
	})
}

// ---------- verification ----------

// leftovers counts recorded rows that still exist (zero after removal).
func (s *Service) leftovers(ctx context.Context, batch uuid.UUID) (int, error) {
	tables := map[string]string{"product": "products", "customer": "customers", "order": "orders", "collection": "collections",
		"page": "pages", "article": "articles", "discount": "discounts", "blog": "blogs"}
	total := 0
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		for typ, table := range tables {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM seed_records r JOIN `+table+` t ON t.store_id = r.store_id AND t.id = r.resource_id
				WHERE r.batch_id = $1 AND r.resource_type = $2`, batch, typ).Scan(&n); err != nil {
				return err
			}
			total += n
		}
		var flaggedLeft int
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM products WHERE is_sample) + (SELECT count(*) FROM customers WHERE is_sample)
			+ (SELECT count(*) FROM orders WHERE is_sample) + (SELECT count(*) FROM collections WHERE is_sample) + (SELECT count(*) FROM pages WHERE is_sample)
			+ (SELECT count(*) FROM articles WHERE is_sample) + (SELECT count(*) FROM discounts WHERE is_sample)`).Scan(&flaggedLeft); err != nil {
			return err
		}
		total += flaggedLeft
		return nil
	})
	return total, err
}

// removedIDs: the removed resources' ids, as translations key them.
func removedIDs(recs, kept map[string][]uuid.UUID) []string {
	var out []string
	for typ, list := range recs {
		if typ == "pickup" || typ == "local_delivery" {
			continue
		}
		for _, id := range list {
			if !slices.Contains(kept[typ], id) {
				out = append(out, id.String())
			}
		}
	}
	return out
}

func keptJSON(kept map[string][]uuid.UUID) map[string][]uuid.UUID {
	out := map[string][]uuid.UUID{}
	for k, v := range kept {
		if len(v) > 0 {
			out[k] = v
		}
	}
	return out
}

func storeOf(ctx context.Context) uuid.UUID {
	sc, _ := tenancy.FromContext(ctx)
	return sc.ID
}
