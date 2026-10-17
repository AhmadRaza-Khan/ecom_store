package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/sample"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/testutil/factory"
)

// Load-test seeding (specs 32 §4): stores are created through the real
// wizard path, then filled with COPY as the platform role (one transaction
// per store, several stores at once). The invariants hold: each order's
// total is its lines plus shipping (the orders_check constraint), each
// inventory item's ledger sums to its level, customers' stats match their
// orders, and every row is recorded in seed_records and flagged as sample.
// Pictures, search documents and report facts are left out (rebuild them
// with the search reindex and the sample reports job if needed).

func (s *seeder) loadTest(ctx context.Context, owner, staff identity.User) error {
	start := time.Now()
	stores := make(chan storeJob, 8)
	var done atomic.Int64
	g, gctx := errgroup.WithContext(ctx)
	for range 6 {
		g.Go(func() error {
			for j := range stores {
				if err := s.bulk(gctx, j.id, j.index, j.industry); err != nil {
					return fmt.Errorf("store %d: %w", j.index+1, err)
				}
				if n := done.Add(1); n%25 == 0 || int(n) == s.f.stores {
					fmt.Printf("  %d/%d stores filled (%s)\n", n, s.f.stores, time.Since(start).Round(time.Second))
				}
			}
			return nil
		})
	}
	g.Go(func() error {
		defer close(stores)
		for i := 0; i < s.f.stores; i++ {
			industry := s.f.industry
			if industry == "mixed" {
				industry = sample.Industries[i%len(sample.Industries)]
			}
			cr, err := s.store(gctx, owner, i, industry)
			if err != nil {
				return fmt.Errorf("store %d: %w", i+1, err)
			}
			if err := s.addStaff(gctx, cr.StoreID, staff.ID); err != nil {
				return err
			}
			select {
			case stores <- storeJob{id: cr.StoreID, index: i, industry: industry, created: cr}:
			case <-gctx.Done():
				return gctx.Err()
			}
		}
		return nil
	})
	if err := g.Wait(); err != nil {
		return err
	}
	fmt.Printf("\nLoad test: %d stores × %d products × %d orders in %s.\n", s.f.stores, s.loadProducts(), s.f.orders, time.Since(start).Round(time.Second))
	return nil
}

type storeJob struct {
	id       uuid.UUID
	index    int
	industry string
	created  store.Created
}

func (s *seeder) loadProducts() int {
	if s.f.products > 0 {
		return s.f.products
	}
	return 1000
}

// enum types COPY needs registered on its connection.
var enumTypes = []string{"product_status", "inventory_policy", "customer_state", "order_financial_status", "order_fulfillment_status",
	"order_state", "inventory_state", "inventory_reason"}

func registerEnums(ctx context.Context, conn *pgx.Conn) error {
	for _, name := range enumTypes {
		t, err := conn.LoadType(ctx, name)
		if err != nil {
			return err
		}
		conn.TypeMap().RegisterType(t)
	}
	return nil
}

type lpProduct struct {
	id, variant, item uuid.UUID
	title, sku        string
	price             int64
	grams             int
	sold              int
}

type lpCustomer struct {
	id                  uuid.UUID
	email, phone        string
	firstName, lastName string
	orders              int
	spent               int64
	lastAt              time.Time
	address             address.Address
	addr                []byte // the same, as orders store it
}

func (s *seeder) bulk(ctx context.Context, storeID uuid.UUID, index int, industry string) error {
	pool := s.b.Platform.Pool()
	sc, err := s.resolver.ByID(ctx, storeID)
	if err != nil {
		return err
	}
	cur := sc.Currency
	ds := sample.For(industry)
	g := factory.New(s.f.seed + uint64(index)) //nolint:gosec // index >= 0
	var loc uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM locations WHERE store_id = $1 AND is_active ORDER BY fulfils_online_orders DESC, position LIMIT 1`,
		storeID).Scan(&loc); err != nil {
		return fmt.Errorf("location: %w", err)
	}
	batch := ids.New()
	now := time.Now().UTC()

	// Products: one variant each, prices and names from the dataset.
	products := make([]lpProduct, s.loadProducts())
	for i := range products {
		def := ds.Products[i%len(ds.Products)]
		products[i] = lpProduct{id: ids.New(), variant: ids.New(), item: ids.New(), title: fmt.Sprintf("%s %d", def.Title.EN, i/len(ds.Products)+1),
			sku: fmt.Sprintf("LT%d-%06d", index, i), price: sample.Price(def.Price*(0.8+0.4*g.Rand().Float64()), cur), grams: max(def.Grams, 1)}
	}
	customers := make([]lpCustomer, max(s.f.customers, 1))
	for i := range customers {
		p := g.Person()
		country := factory.Pick(g, []string{"QA", "AE", "SA"})
		phone := factory.Phone(country, index*100000+i)
		a := g.Address(country, p, phone, false)
		addr, _ := json.Marshal(a)
		customers[i] = lpCustomer{id: ids.New(), email: factory.Email(p, index*1_000_000+i), phone: phone, firstName: p.FirstName, lastName: p.LastName,
			address: a, addr: addr}
	}

	// Orders, oldest first.
	type lpOrder struct {
		id, customer       uuid.UUID
		number             int
		at                 time.Time
		subtotal, shipping int64
		paid, fulfilled    bool
		cod                bool
	}
	type lpLine struct {
		order, product int
		qty            int
	}
	orders := make([]lpOrder, s.f.orders)
	var lines []lpLine
	ship := sample.Price(ds.Shipping, cur)
	span := float64(s.f.days) * float64(24*time.Hour)
	for i := range orders {
		ago := time.Duration(span * (1 - float64(i)/float64(max(len(orders), 1))))
		o := lpOrder{id: ids.New(), number: 1001 + i, at: now.Add(-ago), customer: customers[g.Intn(len(customers))].id}
		for k := 0; k < 1+g.Intn(3); k++ {
			pi := g.Intn(len(products))
			qty := 1 + g.Intn(2)
			lines = append(lines, lpLine{order: i, product: pi, qty: qty})
			products[pi].sold += qty
			o.subtotal += products[pi].price * int64(qty)
		}
		o.shipping = ship
		o.cod = g.Chance(0.3)
		o.paid = !o.cod || ago > 72*time.Hour
		o.fulfilled = ago > 48*time.Hour
		orders[i] = o
	}
	byID := map[uuid.UUID]*lpCustomer{}
	for i := range customers {
		byID[customers[i].id] = &customers[i]
	}
	for _, o := range orders {
		c := byID[o.customer]
		c.orders++
		c.spent += o.subtotal + o.shipping
		c.lastAt = o.at
	}

	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := registerEnums(ctx, tx.Conn()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO seed_batches (store_id, id, kind, industry) VALUES ($1, $2, 'load_test', $3)`, storeID, batch, industry); err != nil {
			return err
		}
		copyRows := func(table string, cols []string, n int, row func(i int) []any) error {
			_, err := tx.CopyFrom(ctx, pgx.Identifier{table}, cols, pgx.CopyFromFunc(func() func() ([]any, error) {
				i := 0
				return func() ([]any, error) {
					if i >= n {
						return nil, nil
					}
					r := row(i)
					i++
					return r, nil
				}
			}()))
			if err != nil {
				return fmt.Errorf("copy %s: %w", table, err)
			}
			return nil
		}
		pub := now
		if err := copyRows("products", []string{"store_id", "id", "title", "handle", "body_html", "status", "product_type", "vendor", "published_at", "is_sample"},
			len(products), func(i int) []any {
				p := products[i]
				def := ds.Products[i%len(ds.Products)]
				return []any{storeID, p.id, p.title, fmt.Sprintf("%s-%d", def.Key, i+1), def.Body.EN, "active", def.Type.EN, def.Vendor, pub, true}
			}); err != nil {
			return err
		}
		if err := copyRows("variants", []string{"store_id", "id", "product_id", "title", "sku", "barcode", "price", "taxable", "requires_shipping",
			"weight_grams", "weight_unit", "inventory_policy", "position"}, len(products), func(i int) []any {
			p := products[i]
			return []any{storeID, p.variant, p.id, "Default Title", p.sku, factory.EAN13(index*10_000_000 + i), p.price, true, true, p.grams, "g", "deny", 1}
		}); err != nil {
			return err
		}
		if err := copyRows("inventory_items", []string{"store_id", "id", "variant_id", "tracked"}, len(products), func(i int) []any {
			return []any{storeID, products[i].item, products[i].variant, true}
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE variants v SET inventory_item_id = i.id FROM inventory_items i
			WHERE v.store_id = $1 AND i.store_id = $1 AND i.variant_id = v.id AND v.inventory_item_id IS NULL`, storeID); err != nil {
			return err
		}
		if err := copyRows("publications", []string{"store_id", "resource_type", "resource_id", "channel", "published_at"}, len(products), func(i int) []any {
			return []any{storeID, "product", products[i].id, "online_store", pub}
		}); err != nil {
			return err
		}
		// Stock: received = what's left + what sold; the ledger says so.
		avail := make([]int, len(products))
		for i := range products {
			avail[i] = g.Between(5, 100)
		}
		if err := copyRows("inventory_levels", []string{"store_id", "inventory_item_id", "location_id", "available"}, len(products), func(i int) []any {
			return []any{storeID, products[i].item, loc, avail[i]}
		}); err != nil {
			return err
		}
		var ledger [][]any
		for i, p := range products {
			received := avail[i] + p.sold
			ledger = append(ledger, []any{storeID, ids.New(), p.item, loc, "available", received, received, "received", "system", "Load test", now})
			if p.sold > 0 {
				ledger = append(ledger, []any{storeID, ids.New(), p.item, loc, "available", -p.sold, avail[i], "sale", "system", "Load test", now})
			}
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"inventory_adjustments"}, []string{"store_id", "id", "inventory_item_id", "location_id", "state",
			"delta", "quantity_after", "reason", "actor_type", "actor_name", "created_at"}, pgx.CopyFromRows(ledger)); err != nil {
			return fmt.Errorf("copy ledger: %w", err)
		}
		// Customers: a multi-row insert (email is citext).
		for i := 0; i < len(customers); i += 500 {
			part := customers[i:min(i+500, len(customers))]
			var sb strings.Builder
			args := []any{storeID, cur}
			sb.WriteString(`INSERT INTO customers (store_id, id, email, phone, first_name, last_name, locale, state, currency, orders_count, total_spent,
				last_order_at, email_marketing_state, is_sample) VALUES `)
			for j, c := range part {
				if j > 0 {
					sb.WriteString(", ")
				}
				n := len(args)
				fmt.Fprintf(&sb, "($1, $%d, $%d::citext, $%d, $%d, $%d, 'en', 'enabled', $2, $%d, $%d, $%d, 'subscribed', true)", n+1, n+2, n+3, n+4, n+5, n+6, n+7, n+8)
				var last *time.Time
				if c.orders > 0 {
					last = &c.lastAt
				}
				args = append(args, c.id, c.email, c.phone, c.firstName, c.lastName, c.orders, c.spent, last)
			}
			if _, err := tx.Exec(ctx, sb.String(), args...); err != nil {
				return fmt.Errorf("customers: %w", err)
			}
		}
		if err := copyRows("customer_addresses", []string{"store_id", "id", "customer_id", "first_name", "last_name", "address1", "address2", "city",
			"province_code", "zip", "country_code", "phone", "is_default"}, len(customers), func(i int) []any {
			a := customers[i].address
			return []any{storeID, ids.New(), customers[i].id, a.FirstName, a.LastName, a.Address1, a.Address2, a.City, a.ProvinceCode, a.Zip,
				a.CountryCode, a.Phone, true}
		}); err != nil {
			return err
		}
		if err := copyRows("orders", []string{"store_id", "id", "number", "name", "token", "customer_id", "email", "currency", "locale", "source",
			"financial_status", "fulfillment_status", "state", "delivery_method", "payment_method", "subtotal", "total_shipping", "total",
			"total_received", "shipping_address", "billing_address", "shipping_line", "processed_at", "created_at", "is_sample"}, len(orders), func(i int) []any {
			o := orders[i]
			c := byID[o.customer]
			fin, ful, method, received := "paid", "unfulfilled", "card", o.subtotal+o.shipping
			if o.cod {
				method = "cod"
			}
			if !o.paid {
				fin, received = "pending", 0
			}
			if o.fulfilled {
				ful = "fulfilled"
			}
			line, _ := json.Marshal(map[string]any{"title": "Standard delivery", "price": o.shipping, "kind": "shipping", "final": o.shipping})
			return []any{storeID, o.id, o.number, fmt.Sprintf("#%d", o.number), strings.ReplaceAll(o.id.String(), "-", ""), o.customer, c.email, cur, "en", "sample",
				fin, ful, "open", "shipping", method, o.subtotal, o.shipping, o.subtotal + o.shipping, received, json.RawMessage(c.addr), json.RawMessage(c.addr),
				json.RawMessage(line), o.at, o.at, true}
		}); err != nil {
			return err
		}
		if err := copyRows("order_lines", []string{"store_id", "id", "order_id", "position", "variant_id", "product_id", "inventory_item_id", "location_id",
			"title", "sku", "quantity", "price", "original_price", "requires_shipping", "taxable", "weight_grams", "fulfilled_quantity"}, len(lines), func(i int) []any {
			l := lines[i]
			p := products[l.product]
			fulfilled := 0
			if orders[l.order].fulfilled {
				fulfilled = l.qty
			}
			return []any{storeID, ids.New(), orders[l.order].id, i, p.variant, p.id, p.item, loc, p.title, p.sku, l.qty, p.price, p.price, true, true, p.grams, fulfilled}
		}); err != nil {
			return err
		}
		// Provenance: everything is sample data, removable in one click.
		rec := func(typ string, list []uuid.UUID) error {
			return copyRows("seed_records", []string{"store_id", "batch_id", "resource_type", "resource_id", "version_at_seed"}, len(list), func(i int) []any {
				return []any{storeID, batch, typ, list[i], 1}
			})
		}
		var pIDs, cIDs, oIDs []uuid.UUID
		for _, p := range products {
			pIDs = append(pIDs, p.id)
		}
		for _, c := range customers {
			cIDs = append(cIDs, c.id)
		}
		for _, o := range orders {
			oIDs = append(oIDs, o.id)
		}
		for _, r := range []struct {
			t    string
			list []uuid.UUID
		}{{"product", pIDs}, {"customer", cIDs}, {"order", oIDs}} {
			if err := rec(r.t, r.list); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE store_settings SET next_order_number = $2, sample_in_reports = true WHERE store_id = $1`,
			storeID, 1001+len(orders)); err != nil {
			return err
		}
		counts, _ := json.Marshal(map[string]int{"product": len(products), "customer": len(customers), "order": len(orders)})
		_, err := tx.Exec(ctx, `UPDATE seed_batches SET status = 'ready', finished_at = now(), counts = $3 WHERE store_id = $1 AND id = $2`,
			storeID, batch, counts)
		return err
	})
}
