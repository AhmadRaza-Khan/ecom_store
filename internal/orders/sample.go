package orders

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/sample"
	"github.com/sooquna/sooquna/internal/pricing"
)

// Sample orders (specs 32): placed through the same pricing, tax, stock and
// customer bookkeeping as real orders, with source "sample", is_sample set
// and test payments, so they never send anything or count as revenue.

// SampleOrderInput is one sample order.
type SampleOrderInput struct {
	CustomerID      *uuid.UUID
	Email, Phone    string
	Locale          string
	Lines           []DraftLineInput
	Discount        *DiscountInput // the order discount ...
	DiscountID      *uuid.UUID     // ... and the store discount it came from
	Code            string         // ... with its code
	Shipping        *ShippingInput
	ShippingAddress *address.Address
	PaymentMethod   string // card | cod
	Paid            bool   // card: paid at checkout; cod: unpaid until delivery
	Tags            []string
	Note            string
}

var errNotSampleWork = errors.New("orders: sample orders are created only during sample work")

// CreateSample places a sample order. Only the sample data module calls it,
// with a sample context.
func (s *Service) CreateSample(ctx context.Context, in SampleOrderInput) (uuid.UUID, error) {
	if !sample.Is(ctx) {
		return uuid.Nil, errNotSampleWork
	}
	if err := authz.Require(ctx, authz.OrdersCreate); err != nil {
		return uuid.Nil, err
	}
	if in.PaymentMethod != "card" && in.PaymentMethod != "cod" {
		return uuid.Nil, fieldErr("payment_method", "invalid", "Choose card or cod.")
	}
	pl := placement{in: DraftInput{CustomerID: in.CustomerID, Email: in.Email, Phone: in.Phone, Lines: in.Lines, Discount: in.Discount,
		Shipping: in.Shipping, ShippingAddress: in.ShippingAddress, Note: in.Note, Tags: in.Tags},
		currency: current(ctx).Currency, customerID: in.CustomerID, source: "sample", method: in.PaymentMethod, provider: "sample",
		pending: !in.Paid, sample: true, locale: in.Locale, idempotency: "sample:" + ids.New().String()}
	if in.Paid {
		pl.paidEvent = "Paid by card (sample payment)."
		if in.PaymentMethod == "cod" {
			pl.paidEvent = "Cash collected on delivery (sample payment)."
		}
	}
	if in.Code != "" {
		pl.codes = []string{strings.ToUpper(in.Code)}
		if in.DiscountID != nil && in.Discount != nil {
			// The code's use counts on the store discount, like a checkout's.
			pl.applied = []checkout.AppliedDiscount{{DiscountID: *in.DiscountID, Title: in.Discount.Title, Code: strings.ToUpper(in.Code),
				Class: pricing.ClassOrder, Type: "code"}}
		}
	}
	var id uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		id, err = s.place(ctx, tx, pl)
		return err
	})
	return id, err
}

// MarkSamplePaid records the cash a sample COD order collected on delivery.
func (s *Service) MarkSamplePaid(ctx context.Context, id uuid.UUID) error {
	if !sample.Is(ctx) {
		return errNotSampleWork
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var total, received int64
		var currency string
		if err := tx.QueryRow(ctx, `SELECT total, total_received, currency FROM orders WHERE id = $1 AND is_sample FOR UPDATE`, id).
			Scan(&total, &received, &currency); err != nil {
			return err
		}
		if received >= total {
			return nil
		}
		if _, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, kind, status, provider, method, amount, currency,
			actor, idempotency_key, test) VALUES ($1, $2, $3, 'sale', 'success', 'sample', 'cod', $4, $5, $6, $7, true)`,
			tx.StoreID(), ids.New(), id, total-received, currency, actorName(ctx), "sample-paid:"+id.String()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET total_received = total, version = version + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		if err := refreshStatuses(ctx, tx, id); err != nil {
			return err
		}
		if err := event(ctx, tx, id, "payment", "Cash collected on delivery (sample payment).", nil); err != nil {
			return err
		}
		return s.emit(ctx, tx, "order.paid", id)
	})
}

// sampleTimeTables hold an order's history; BackdateSample moves every
// timestamp in them. Child rows without an order_id keep their times
// (nothing reads them by date).
// (Payment transactions are append-only for the app; the sample module
// moves its test payments itself.)
var sampleTimeTables = []string{"order_events", "fulfillment_orders", "fulfillments", "shipments", "refunds", "return_requests",
	"discount_redemptions"}

// BackdateSample moves a sample order and everything that happened to it by
// the same offset, so it reads as placed at placedAt (the dashboards then
// show a history, not one busy day). It returns the offset.
func (s *Service) BackdateSample(ctx context.Context, id uuid.UUID, placedAt time.Time) (time.Duration, error) {
	if !sample.Is(ctx) {
		return 0, errNotSampleWork
	}
	var shift time.Duration
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var created time.Time
		var customerID *uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT created_at, customer_id FROM orders WHERE id = $1 AND is_sample FOR UPDATE`, id).
			Scan(&created, &customerID); err != nil {
			return err
		}
		shift = placedAt.Sub(created)
		if err := shiftTimes(ctx, tx, "orders", "id", id, shift); err != nil {
			return err
		}
		for _, t := range sampleTimeTables {
			if err := shiftTimes(ctx, tx, t, "order_id", id, shift); err != nil {
				return err
			}
		}
		if customerID != nil {
			if _, err := tx.Exec(ctx, `UPDATE customers c SET last_order_at = (SELECT max(o.processed_at) FROM orders o
				WHERE o.customer_id = c.id AND o.cancelled_at IS NULL) WHERE c.id = $1 AND c.is_sample`, *customerID); err != nil {
				return err
			}
		}
		return s.emit(ctx, tx, "order.updated", id) // reports re-read it
	})
	return shift, err
}

// shiftTimes moves every timestamptz column of the rows where col = id.
func shiftTimes(ctx context.Context, tx db.TenantTx, table, col string, id uuid.UUID, shift time.Duration) error {
	rows, err := tx.Query(ctx, `SELECT column_name FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = $1 AND data_type = 'timestamp with time zone' ORDER BY ordinal_position`, table)
	if err != nil {
		return err
	}
	cols, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(cols) == 0 {
		return err
	}
	set := make([]string, len(cols))
	for i, c := range cols {
		set[i] = pgx.Identifier{c}.Sanitize() + " = " + pgx.Identifier{c}.Sanitize() + " + $2::interval"
	}
	_, err = tx.Exec(ctx, `UPDATE `+pgx.Identifier{table}.Sanitize()+` SET `+strings.Join(set, ", ")+` WHERE `+pgx.Identifier{col}.Sanitize()+` = $1`,
		id, shift)
	return err
}

// manualProvider: money recorded by hand on a sample order is a sample
// test payment, like the order's own (specs 32).
func manualProvider(o Summary) string {
	if o.Sample {
		return "sample"
	}
	return "manual"
}
