package engage

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/platform/phone"
)

// Back-in-stock alerts, V2 (specs-v2/49): the alert's links (a click goes
// straight to the cart; unsubscribe), orders within 7 days counted as
// conversions, later batches while stock remains, and the admin's "send
// now" and export.

// conversionWindow: an order this soon after the alert counts for it.
const conversionWindow = 7 * 24 * time.Hour

func displayMoney(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return ""
	}
	return currency + " " + m.Decimal()
}

// stockAlert is the request behind an alert link.
func (s *Service) stockAlert(ctx context.Context, tx db.TenantTx, token string) (id, variantID uuid.UUID, status string, err error) {
	err = tx.QueryRow(ctx, `SELECT id, variant_id, status FROM stock_notifications WHERE token_hash = $1`, crypto.HashToken(token)).
		Scan(&id, &variantID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

// httpStockClick: the alert's "Shop now". The click is recorded, then the
// variant goes in the cart and the shopper lands on checkout.
func (s *Service) httpStockClick(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	token := chi.URLParam(r, "token")
	var variantID uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		id, v, _, err := s.stockAlert(ctx, tx, token)
		if err != nil {
			return err
		}
		variantID = v
		_, err = tx.Exec(ctx, `UPDATE stock_notifications SET clicked_at = coalesce(clicked_at, now()) WHERE id = $1`, id)
		return err
	})
	if err != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	q := url.Values{"id": {variantID.String()}, "quantity": {"1"}, "return_to": {"/checkout"}}
	http.Redirect(w, r, "/cart/add?"+q.Encode(), http.StatusSeeOther)
}

// httpStockUnsubscribe: GET asks (mail scanners follow links), POST stops
// the alerts for this item.
func (s *Service) httpStockUnsubscribe(w http.ResponseWriter, r *http.Request) {
	l := s.account.Lang(r)
	ctx := r.Context()
	token := chi.URLParam(r, "token")
	var title string
	done := false
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		id, _, status, err := s.stockAlert(ctx, tx, token)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT p.title FROM stock_notifications n JOIN products p ON p.store_id = n.store_id AND p.id = n.product_id
			WHERE n.id = $1`, id).Scan(&title); err != nil {
			return err
		}
		if status == "cancelled" {
			done = true
			return nil
		}
		if r.Method != http.MethodPost {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE stock_notifications SET status = 'cancelled', cancelled_at = now() WHERE id = $1`, id); err != nil {
			return err
		}
		// And any other request for the same contact still waiting on it.
		if _, err := tx.Exec(ctx, `UPDATE stock_notifications o SET status = 'cancelled', cancelled_at = now() FROM stock_notifications n
			WHERE n.id = $1 AND o.variant_id = n.variant_id AND o.contact_value = n.contact_value AND o.status = 'waiting'`, id); err != nil {
			return err
		}
		done = true
		return nil
	})
	if err != nil {
		s.account.Shell(w, r, http.StatusNotFound, t(l, "stock_unsub.gone"), renderHTML("stock_unsubscribe.html", view{Lang: l, Data: map[string]any{"Gone": true}}))
		return
	}
	s.account.Shell(w, r, 0, t(l, "stock_unsub.title"), renderHTML("stock_unsubscribe.html", view{Lang: l,
		Data: map[string]any{"Done": done, "Product": title, "Token": token}}))
}

// stockConversions credits a new order to the alerts that led to it: the
// same contact, a variant in the order, alerted in the last 7 days.
func (s *Service) stockConversions(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	var email, ph string
	var processed time.Time
	if err := tx.QueryRow(ctx, `SELECT lower(coalesce(email, '')), coalesce(phone, ''), processed_at FROM orders WHERE id = $1`, orderID).
		Scan(&email, &ph, &processed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	contacts := []string{}
	if email != "" {
		contacts = append(contacts, email)
	}
	if ph != "" {
		if e164, err := phone.Normalize(ph, current(ctx).Country); err == nil {
			contacts = append(contacts, e164)
		}
	}
	if len(contacts) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE stock_notifications n SET status = 'converted', converted_order_id = $1, converted_at = now()
		WHERE n.status = 'notified' AND n.contact_value = ANY($2) AND n.notified_at BETWEEN $3::timestamptz - $4::interval AND $3
		  AND n.variant_id IN (SELECT variant_id FROM order_lines WHERE order_id = $1 AND variant_id IS NOT NULL)`,
		orderID, contacts, processed, conversionWindow.String())
	return err
}

// RebatchNow runs the sweep's later batches for one store (tests, support).
func (s *Service) RebatchNow(ctx context.Context, storeID uuid.UUID) error {
	return s.rebatchStock(ctx, storeID)
}

// rebatchStock sends the next batch for variants still in stock whose last
// batch went out rebatch_hours ago (the engage sweep).
func (s *Service) rebatchStock(ctx context.Context, storeID uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		set := s.set(ctx, tx)
		if !set.On(features.BackInStock) {
			return nil
		}
		hours := max(set.Int(features.BackInStock, "rebatch_hours"), 1)
		rows, err := tx.Query(ctx, `SELECT v.id, coalesce(i.tracked, false),
			  coalesce((SELECT sum(l.available) FROM inventory_levels l WHERE l.inventory_item_id = v.inventory_item_id), 0)
			FROM variants v LEFT JOIN inventory_items i ON i.store_id = v.store_id AND i.id = v.inventory_item_id
			WHERE EXISTS (SELECT 1 FROM stock_notifications n WHERE n.variant_id = v.id AND n.status = 'waiting')
			  AND (SELECT max(n.notified_at) FROM stock_notifications n WHERE n.variant_id = v.id) < now() - make_interval(hours => $1)
			LIMIT 200`, int(hours))
		if err != nil {
			return err
		}
		type due struct {
			id        uuid.UUID
			tracked   bool
			available int64
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
			var d due
			return d, r.Scan(&d.id, &d.tracked, &d.available)
		})
		if err != nil {
			return err
		}
		min := max(1, set.Int(features.BackInStock, "min_quantity"))
		for _, d := range list {
			if d.tracked && d.available < min {
				continue
			}
			if _, err := s.alertVariant(ctx, tx, d.id, batchSize(set, d.tracked, d.available)); err != nil {
				return err
			}
		}
		return nil
	})
}

// SendStockAlerts is the admin's "send now": everyone waiting on the
// variant is told at once, whatever the stock (the merchant decides).
func (s *Service) SendStockAlerts(ctx context.Context, variantID uuid.UUID) (int, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return 0, err
	}
	var n int
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if !s.set(ctx, tx).On(features.BackInStock) {
			return ErrOff
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM variants WHERE id = $1)`, variantID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		for {
			sent, err := s.alertVariant(ctx, tx, variantID, maxBatch)
			if err != nil {
				return err
			}
			n += sent
			if sent < maxBatch || n >= 5000 {
				break
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "back_in_stock.sent", ResourceType: "variant", ResourceID: variantID.String(),
			Metadata: map[string]any{"notified": n}})
	})
	return n, err
}

// httpStockExport: the requests as CSV (contacts need the PII permission).
func (s *Service) httpStockExport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := authz.Require(ctx, authz.CustomersViewPII); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	var variant *uuid.UUID
	if v, err := uuid.Parse(r.URL.Query().Get("variant_id")); err == nil {
		variant = &v
	}
	var out [][]string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT p.title, v.title, coalesce(v.sku, ''), n.contact_type, n.contact_value, n.locale, n.status, n.marketing,
			  n.created_at, n.notified_at, n.clicked_at, n.converted_at
			FROM stock_notifications n JOIN products p ON p.store_id = n.store_id AND p.id = n.product_id
			JOIN variants v ON v.store_id = n.store_id AND v.id = n.variant_id
			WHERE ($1::uuid IS NULL OR n.variant_id = $1) ORDER BY n.created_at LIMIT 50000`, variant)
		if err != nil {
			return err
		}
		defer rows.Close()
		ts := func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return t.UTC().Format(time.RFC3339)
		}
		for rows.Next() {
			var product, vt, sku, kind, contact, locale, status string
			var marketing bool
			var created time.Time
			var notified, clicked, converted *time.Time
			if err := rows.Scan(&product, &vt, &sku, &kind, &contact, &locale, &status, &marketing, &created, &notified, &clicked, &converted); err != nil {
				return err
			}
			if vt == "Default Title" {
				vt = ""
			}
			out = append(out, []string{product, vt, sku, kind, csvSafe(contact), locale, status, fmt.Sprint(marketing), ts(&created), ts(notified), ts(clicked), ts(converted)})
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "back_in_stock.exported", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"rows": len(out)}})
	})
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="back-in-stock.csv"`)
	_, _ = w.Write([]byte("\ufeff")) // Excel opens Arabic correctly
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"product", "variant", "sku", "channel", "contact", "locale", "status", "accepts_marketing", "requested_at", "notified_at",
		"clicked_at", "converted_at"})
	_ = cw.WriteAll(out)
}

// csvSafe keeps a cell from running as a spreadsheet formula.
func csvSafe(v string) string {
	if v == "" || !strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return v
	}
	if v[0] == '+' && strings.Trim(v[1:], "0123456789") == "" {
		return v // a phone number
	}
	return "'" + v
}

func (s *Service) httpStockSendNow(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		reply(w, r, 0, nil, ErrNotFound)
		return
	}
	n, err := s.SendStockAlerts(r.Context(), id)
	reply(w, r, http.StatusOK, map[string]int{"notified": n}, err)
}

// emitStockSubscription: the back_in_stock_subscriptions/create webhook.
func (s *Service) emitStockSubscription(ctx context.Context, tx db.TenantTx, id, variantID uuid.UUID) error {
	return s.events.Emit(ctx, tx, "back_in_stock_subscription.created", outbox.Resource{Type: "back_in_stock_subscription", ID: id.String()},
		map[string]any{"id": id.String(), "variant_id": variantID.String()})
}
