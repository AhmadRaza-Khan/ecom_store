// Package sample marks work done for sample data (specs 32), so side effects
// stay off: no emails, webhooks, invoices, marketing or analytics revenue
// for sample entities. Two signals, checked together: the context (set while
// sample data is being seeded or removed) and the row's is_sample flag
// (anything done later to a sample order, by the merchant or a job).
package sample

import (
	"context"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/db"
)

type ctxKey struct{}

// With marks ctx as sample work.
func With(ctx context.Context) context.Context { return context.WithValue(ctx, ctxKey{}, true) }

// Is reports whether ctx is sample work.
func Is(ctx context.Context) bool {
	v, _ := ctx.Value(ctxKey{}).(bool)
	return v
}

// Tables maps resource types (outbox resources, notification related types)
// to the table whose is_sample column flags them.
var Tables = map[string]string{
	"product": "products", "customer": "customers", "order": "orders", "collection": "collections",
	"page": "pages", "article": "articles", "discount": "discounts",
}

// Row reports whether the resource is flagged as sample. Unknown types,
// malformed ids and missing rows are not sample.
func Row(ctx context.Context, tx db.TenantTx, resourceType, id string) (bool, error) {
	table, ok := Tables[resourceType]
	if !ok {
		return false, nil
	}
	uid, err := uuid.Parse(id)
	if err != nil {
		return false, nil //nolint:nilerr // not a row id
	}
	// The seed record also covers a sample row the merchant just deleted.
	var flagged bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE id = $1 AND is_sample)
		OR EXISTS (SELECT 1 FROM seed_records r JOIN seed_batches b ON b.store_id = r.store_id AND b.id = r.batch_id
		  WHERE r.resource_type = $2 AND r.resource_id = $1 AND b.status IN ('seeding', 'ready', 'removing'))`, uid, resourceType).Scan(&flagged)
	return flagged, err
}

// Of combines both signals: ctx, or the resource's row.
func Of(ctx context.Context, tx db.TenantTx, resourceType, id string) (bool, error) {
	if Is(ctx) {
		return true, nil
	}
	return Row(ctx, tx, resourceType, id)
}
