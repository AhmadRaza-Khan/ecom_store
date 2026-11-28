package orders

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Pre-orders (specs-v2/52) on the order's side: pre-ordered lines wait in a
// fulfillment order on hold ("preorder") with no stock committed. When
// stock arrives they're released oldest order first: the stock is
// committed, the hold comes off once every line in it is released, and the
// order's balance falls due.

// PreorderLine is a pre-ordered line still waiting for stock.
type PreorderLine struct {
	OrderID uuid.UUID
	LineID  uuid.UUID
	ItemID  *uuid.UUID
	Qty     int64
}

// WaitingPreorders are a variant's pre-ordered lines not yet released, oldest first.
func WaitingPreorders(ctx context.Context, tx db.TenantTx, variantID uuid.UUID) ([]PreorderLine, error) {
	rows, err := tx.Query(ctx, `SELECT l.order_id, l.id, l.inventory_item_id, l.quantity - l.refunded_quantity
		FROM order_lines l JOIN orders o ON o.store_id = l.store_id AND o.id = l.order_id
		WHERE l.variant_id = $1 AND l.selling_plan ->> 'category' = 'pre_order' AND l.selling_plan ->> 'released_at' IS NULL
		  AND o.cancelled_at IS NULL AND l.quantity > l.refunded_quantity
		ORDER BY o.processed_at, l.position FOR UPDATE OF l`, variantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PreorderLine, error) {
		var p PreorderLine
		return p, r.Scan(&p.OrderID, &p.LineID, &p.ItemID, &p.Qty)
	})
}

// ReleasePreorders releases a variant's waiting lines while there's stock
// for them, and says which orders moved on (their balance can be asked for).
func (s *Service) ReleasePreorders(ctx context.Context, tx db.TenantTx, variantID uuid.UUID) ([]uuid.UUID, error) {
	ctx = postPurchaseActor(ctx, tx.StoreID()) // a system context: every location
	waiting, err := WaitingPreorders(ctx, tx, variantID)
	if err != nil {
		return nil, err
	}
	var released []uuid.UUID
	for _, w := range waiting {
		if w.ItemID != nil {
			sp, err := tx.PgxTx().Begin(ctx)
			if err != nil {
				return released, err
			}
			committed, err := s.inventory.CommitDirect(ctx, tx, w.OrderID, []inventory.Line{{ItemID: *w.ItemID, Qty: int(w.Qty)}})
			var ie *inventory.InsufficientError
			if errors.As(err, &ie) {
				_ = sp.Rollback(ctx)
				break // the rest wait for more stock, in order
			}
			if err != nil {
				_ = sp.Rollback(ctx)
				return released, err
			}
			if err := sp.Commit(ctx); err != nil {
				return released, err
			}
			if len(committed) > 0 {
				if _, err := tx.Exec(ctx, `UPDATE order_lines SET location_id = $2 WHERE id = $1`, w.LineID, committed[0].LocationID); err != nil {
					return released, err
				}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE order_lines SET selling_plan = selling_plan || jsonb_build_object('released_at', now()) WHERE id = $1`, w.LineID); err != nil {
			return released, err
		}
		if err := s.releasePreorderHold(ctx, tx, w.OrderID); err != nil {
			return released, err
		}
		if len(released) == 0 || released[len(released)-1] != w.OrderID {
			released = append(released, w.OrderID)
		}
	}
	return released, nil
}

// releasePreorderHold opens the order's pre-order fulfillment orders whose
// lines are all released.
func (s *Service) releasePreorderHold(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	tag, err := tx.Exec(ctx, `UPDATE fulfillment_orders f SET status = 'open', hold_reason = NULL
		WHERE f.order_id = $1 AND f.status = 'on_hold' AND f.hold_reason = $2
		  AND NOT EXISTS (SELECT 1 FROM fulfillment_order_lines fl JOIN order_lines l ON l.store_id = fl.store_id AND l.id = fl.order_line_id
		                  WHERE fl.fulfillment_order_id = f.id AND l.selling_plan IS NOT NULL AND l.selling_plan ->> 'released_at' IS NULL)`,
		orderID, HoldReasonPreorder)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if err := refreshStatuses(ctx, tx, orderID); err != nil {
		return err
	}
	if err := event(ctx, tx, orderID, "hold_released", "The pre-ordered items are in stock and ready to ship.", map[string]any{"reason": HoldReasonPreorder}); err != nil {
		return err
	}
	return s.emit(ctx, tx, "order.updated", orderID)
}

// MovePreorderDate sets a variant's new expected ship date on its waiting
// orders' fulfillment orders and tells each buyer once (the date is in the
// event id, so a repeat of the same date sends nothing).
func (s *Service) MovePreorderDate(ctx context.Context, tx db.TenantTx, variantID uuid.UUID, title, date string) (int, error) {
	ctx = postPurchaseActor(ctx, tx.StoreID())
	waiting, err := WaitingPreorders(ctx, tx, variantID)
	if err != nil {
		return 0, err
	}
	var at *time.Time
	if d, err := time.Parse("2006-01-02", date); err == nil {
		at = &d
	}
	seen := map[uuid.UUID]bool{}
	for _, w := range waiting {
		if _, err := tx.Exec(ctx, `UPDATE order_lines SET selling_plan = selling_plan || jsonb_build_object('expected_ship_date', $2::text) WHERE id = $1`,
			w.LineID, date); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE fulfillment_orders f SET fulfill_at = $3 WHERE f.order_id = $1 AND f.hold_reason = $2 AND f.status = 'on_hold'`,
			w.OrderID, HoldReasonPreorder, at); err != nil {
			return 0, err
		}
		if seen[w.OrderID] {
			continue
		}
		seen[w.OrderID] = true
		o, err := s.LoadSystem(ctx, tx, w.OrderID)
		if err != nil {
			return 0, err
		}
		if err := event(ctx, tx, w.OrderID, "preorder_date", "The expected ship date of "+title+" changed to "+date+".", map[string]any{"date": date}); err != nil {
			return 0, err
		}
		if err := s.notify.Send(ctx, tx, notify.Email{Type: "preorder_date_changed", To: o.Email, Phone: buyerPhone(&o), Name: buyerName(&o), Locale: o.Locale,
			EventID: "preorder_date:" + w.OrderID.String() + ":" + variantID.String() + ":" + date, RelatedType: "order", RelatedID: o.ID.String(),
			Link: o.StatusURL, ButtonPath: "orders/" + o.Token, Vars: map[string]string{"order": o.Name, "product": title, "date": date}}); err != nil {
			return 0, err
		}
	}
	return len(seen), nil
}

// RecordBalancePayment adds a balance payment to the order (once per
// attempt) and refreshes its payment status.
func (s *Service) RecordBalancePayment(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, key string, p ChangePayment) error {
	ctx = postPurchaseActor(ctx, tx.StoreID())
	txnID := ids.New()
	tag, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, attempt_id, kind, status, provider, method, amount, currency,
		gateway_ref, test, actor, idempotency_key) SELECT $1, $2, $3, $4, 'sale', 'success', $5, $6, $7, currency, nullif($8, ''), $9, 'customer', $10
		FROM orders WHERE id = $3 ON CONFLICT (store_id, idempotency_key) DO NOTHING`,
		tx.StoreID(), txnID, orderID, nilUUID(p.AttemptID), p.Provider, p.Method, p.Amount, p.Reference, p.Test, key)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET total_received = total_received + $2 WHERE id = $1`, orderID, p.Amount); err != nil {
		return err
	}
	if err := refreshStatuses(ctx, tx, orderID); err != nil {
		return err
	}
	var currency string
	_ = tx.QueryRow(ctx, `SELECT currency FROM orders WHERE id = $1`, orderID).Scan(&currency)
	if err := event(ctx, tx, orderID, "paid", "The pre-order balance of "+display(p.Amount, currency)+" was paid.", map[string]any{"amount": decimal(p.Amount, currency)}); err != nil {
		return err
	}
	return s.emitData(ctx, tx, "order_transaction.created", orderID, map[string]any{"transaction_id": txnID})
}

func nilUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// PreorderInfo is a pre-ordered line as the order page shows it.
func PreorderInfo(raw json.RawMessage) (date string, released bool, ok bool) {
	var p struct {
		Category string  `json:"category"`
		Date     string  `json:"expected_ship_date"`
		Released *string `json:"released_at"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Category != "pre_order" {
		return "", false, false
	}
	return p.Date, p.Released != nil, true
}
