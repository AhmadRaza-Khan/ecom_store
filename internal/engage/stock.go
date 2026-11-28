package engage

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/phone"
)

// Back-in-stock alerts (store feature "back_in_stock"): a shopper leaves an
// email (or a WhatsApp number) on a sold-out variant; when stock returns
// they're told once. Stock truth is the inventory module's.

type stockInput struct {
	VariantID uuid.UUID `json:"variant_id"`
	Email     string    `json:"email"`
	Phone     string    `json:"phone"`
	Marketing bool      `json:"accepts_marketing"`
	Website   string    `json:"website"` // honeypot
}

func (s *Service) httpStockSubscribe(w http.ResponseWriter, r *http.Request) {
	set, on := s.on(r.Context(), features.BackInStock)
	if !on {
		reply(w, r, 0, nil, ErrOff)
		return
	}
	if err := s.limit(r, "stock", 8, 4); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[stockInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	if in.Website != "" {
		reply(w, r, http.StatusCreated, map[string]bool{"subscribed": true}, nil)
		return
	}
	var customerID *uuid.UUID
	if sess, ok := s.session(r); ok {
		customerID = &sess.CustomerID
	}
	err = s.subscribeStock(r.Context(), set, in, customerID, lang(r))
	reply(w, r, http.StatusCreated, map[string]bool{"subscribed": true}, err)
}

func (s *Service) subscribeStock(ctx context.Context, set features.Set, in stockInput, customerID *uuid.UUID, locale string) error {
	kind, value := "email", strings.ToLower(strings.TrimSpace(in.Email))
	if value == "" && strings.TrimSpace(in.Phone) != "" {
		if !set.Bool(features.BackInStock, "whatsapp") {
			return fieldErr("phone", "unavailable", "Leave your email to be told.")
		}
		e164, err := phone.Normalize(in.Phone, current(ctx).Country)
		if err != nil {
			return fieldErr("phone", "invalid", "Enter a valid WhatsApp number with its country code.")
		}
		kind, value = "whatsapp", e164
	} else if _, err := mail.ParseAddress(value); err != nil || value == "" {
		return fieldErr("email", "invalid", "Enter a valid email.")
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var productID uuid.UUID
		var available int64
		var tracked bool
		err := tx.QueryRow(ctx, `SELECT v.product_id, coalesce((SELECT sum(l.available) FROM inventory_levels l WHERE l.inventory_item_id = v.inventory_item_id), 0),
			  coalesce((SELECT i.tracked FROM inventory_items i WHERE i.id = v.inventory_item_id), false)
			FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
			WHERE v.id = $1 AND p.deleted_at IS NULL AND p.status IN ('active', 'unlisted')`, in.VariantID).Scan(&productID, &available, &tracked)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if tracked && available >= max(1, set.Int(features.BackInStock, "min_quantity")) {
			return fieldErr("variant_id", "in_stock", "Good news: this is in stock now.")
		}
		id := ids.New()
		tag, err := tx.Exec(ctx, `INSERT INTO stock_notifications (store_id, id, product_id, variant_id, contact_type, contact_value, locale, customer_id, marketing)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (store_id, variant_id, contact_type, contact_value) WHERE status = 'waiting' DO NOTHING`,
			tx.StoreID(), id, productID, in.VariantID, kind, value, locale, customerID, in.Marketing)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			if err := s.emitStockSubscription(ctx, tx, id, in.VariantID); err != nil {
				return err
			}
		}
		if in.Marketing && kind == "email" && s.customers != nil {
			return s.customers.NewsletterSignup(ctx, tx, value, []string{"back-in-stock"})
		}
		return nil
	})
}

// restocked alerts the people waiting on the item's variant now that stock
// is back (inventory events). A batch is sized to what came back (stock ×
// the batch multiplier, oldest requests first) so 2 units don't alert 5,000
// people; the rest wait for the next restock, or the sweep's next batch if
// stock is still there after rebatch_hours.
func (s *Service) restocked(ctx context.Context, tx db.TenantTx, inventoryItemID uuid.UUID) error {
	set := s.set(ctx, tx)
	if !set.On(features.BackInStock) {
		return nil
	}
	var variantID uuid.UUID
	var available int64
	var tracked bool
	err := tx.QueryRow(ctx, `SELECT v.id, coalesce((SELECT sum(l.available) FROM inventory_levels l WHERE l.inventory_item_id = v.inventory_item_id), 0),
		  coalesce((SELECT i.tracked FROM inventory_items i WHERE i.id = v.inventory_item_id), false)
		FROM variants v WHERE v.inventory_item_id = $1`, inventoryItemID).Scan(&variantID, &available, &tracked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if tracked && available < max(1, set.Int(features.BackInStock, "min_quantity")) {
		return nil
	}
	_, err = s.alertVariant(ctx, tx, variantID, batchSize(set, tracked, available))
	return err
}

// maxBatch caps one run (the sweep carries on).
const maxBatch = 500

// batchSize: how many to alert for this much stock.
func batchSize(set features.Set, tracked bool, available int64) int {
	if !tracked {
		return maxBatch
	}
	return int(min(int64(maxBatch), max(available, 0)*max(set.Int(features.BackInStock, "batch_multiplier"), 1)))
}

// alertVariant tells up to limit waiting shoppers, oldest first, and says
// how many it told.
func (s *Service) alertVariant(ctx context.Context, tx db.TenantTx, variantID uuid.UUID, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	rows, err := tx.Query(ctx, `SELECT n.id, n.contact_type, n.contact_value, n.locale, p.title, p.handle, v.title, v.price
		FROM stock_notifications n JOIN products p ON p.store_id = n.store_id AND p.id = n.product_id
		JOIN variants v ON v.store_id = n.store_id AND v.id = n.variant_id
		WHERE n.variant_id = $1 AND n.status = 'waiting' AND p.deleted_at IS NULL ORDER BY n.created_at, n.id LIMIT $2 FOR UPDATE OF n SKIP LOCKED`,
		variantID, limit)
	if err != nil {
		return 0, err
	}
	type due struct {
		id                                    uuid.UUID
		kind, value, locale, title, handle, v string
		price                                 int64
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		return d, r.Scan(&d.id, &d.kind, &d.value, &d.locale, &d.title, &d.handle, &d.v, &d.price)
	})
	if err != nil {
		return 0, err
	}
	links := s.links(ctx)
	cur := current(ctx).Currency
	for _, d := range list {
		product := d.title
		variant := ""
		if d.v != "" && d.v != "Default Title" {
			product += " (" + d.v + ")"
			variant = d.v
		}
		// The alert's own links: shop (recorded as a click, then straight
		// to the cart) and unsubscribe.
		token := crypto.NewToken()
		path := "apps/back-in-stock/" + token
		price := displayMoney(d.price, cur)
		e := notify.Email{Type: "back_in_stock", Locale: d.locale, EventID: "back_in_stock:" + d.id.String(), RelatedType: "variant",
			RelatedID: variantID.String(), Link: links.ShopURL("/" + path), ButtonPath: path, Unsubscribe: links.ShopURL("/" + path + "/unsubscribe"),
			Vars:    map[string]string{"product": product, "price": price},
			Summary: &notify.Summary{Lines: []notify.SummaryLine{{Title: d.title, Detail: variant, Quantity: 1, Amount: price}}}}
		if d.kind == "email" {
			e.To = d.value
		} else {
			e.Phone = d.value
		}
		if err := s.notify.Send(ctx, tx, e); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE stock_notifications SET status = 'notified', notified_at = now(), token_hash = $2 WHERE id = $1`,
			d.id, crypto.HashToken(token)); err != nil {
			return 0, err
		}
	}
	return len(list), nil
}

// ---------- admin: demand ----------

type StockDemand struct {
	ProductID uuid.UUID `json:"product_id"`
	VariantID uuid.UUID `json:"variant_id"`
	Title     string    `json:"title"`
	Variant   string    `json:"variant"`
	Waiting   int64     `json:"waiting"`
	Notified  int64     `json:"notified"`
	Clicked   int64     `json:"clicked"`
	Converted int64     `json:"converted"`
	Available int64     `json:"available"`
	Latest    time.Time `json:"latest"`
}

// StockDemand lists what customers are waiting for, most wanted first.
// productID narrows it to one product's variants (the product page).
func (s *Service) StockDemand(ctx context.Context, productID *uuid.UUID) ([]StockDemand, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return nil, err
	}
	var out []StockDemand
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT n.product_id, n.variant_id, p.title, v.title, count(*) FILTER (WHERE n.status = 'waiting'),
			  count(*) FILTER (WHERE n.status IN ('notified', 'converted')), count(*) FILTER (WHERE n.clicked_at IS NOT NULL),
			  count(*) FILTER (WHERE n.status = 'converted'), max(n.created_at),
			  coalesce((SELECT sum(l.available) FROM inventory_levels l WHERE l.inventory_item_id = v.inventory_item_id), 0)
			FROM stock_notifications n JOIN products p ON p.store_id = n.store_id AND p.id = n.product_id
			JOIN variants v ON v.store_id = n.store_id AND v.id = n.variant_id
			WHERE p.deleted_at IS NULL AND n.status <> 'cancelled' AND ($1::uuid IS NULL OR n.product_id = $1)
			GROUP BY n.product_id, n.variant_id, p.title, v.title, v.inventory_item_id
			ORDER BY count(*) FILTER (WHERE n.status = 'waiting') DESC, max(n.created_at) DESC LIMIT 200`, productID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (StockDemand, error) {
			var d StockDemand
			return d, r.Scan(&d.ProductID, &d.VariantID, &d.Title, &d.Variant, &d.Waiting, &d.Notified, &d.Clicked, &d.Converted, &d.Latest, &d.Available)
		})
		return err
	})
	if out == nil {
		out = []StockDemand{}
	}
	return out, err
}
