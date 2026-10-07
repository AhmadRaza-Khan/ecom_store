package customers

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/customers/customersdb"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
)

// BulkInput is Shopify's customer index bulk actions on selected customers.
type BulkInput struct {
	Action string      `json:"action"` // add_tags | remove_tags | delete
	IDs    []uuid.UUID `json:"ids"`
	Tags   []string    `json:"tags,omitempty"`
}

type BulkResult struct {
	Updated int `json:"updated"`
	// Skipped: customers that have orders can't be deleted (erase them instead).
	Skipped int `json:"skipped"`
}

const maxBulk = 250

func (s *Service) Bulk(ctx context.Context, in BulkInput) (BulkResult, error) {
	perm := authz.CustomersEdit
	if in.Action == "delete" {
		perm = authz.CustomersDelete
	}
	if err := authz.Require(ctx, perm); err != nil {
		return BulkResult{}, err
	}
	if len(in.IDs) == 0 || len(in.IDs) > maxBulk {
		return BulkResult{}, fieldErr("ids", "invalid", "Select 1 to 250 customers.")
	}
	var tags, lower []string
	switch in.Action {
	case "add_tags", "remove_tags":
		var err error
		if tags, err = normalizeTags(in.Tags); err != nil {
			return BulkResult{}, err
		}
		if len(tags) == 0 {
			return BulkResult{}, fieldErr("tags", "required", "Enter at least one tag.")
		}
		for _, t := range tags {
			lower = append(lower, strings.ToLower(t))
		}
	case "delete":
	default:
		return BulkResult{}, errs.Invalid("invalid_action", "Unknown bulk action.")
	}
	var out BulkResult
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		rows, err := tx.Query(ctx, `SELECT id, orders_count FROM customers WHERE id = ANY($1) AND deleted_at IS NULL AND erased_at IS NULL ORDER BY id FOR UPDATE`, in.IDs)
		if err != nil {
			return err
		}
		var ids []uuid.UUID
		for rows.Next() {
			var id uuid.UUID
			var orders int32
			if err := rows.Scan(&id, &orders); err != nil {
				rows.Close()
				return err
			}
			if in.Action == "delete" && orders > 0 {
				out.Skipped++
				continue
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		switch in.Action {
		case "add_tags":
			// Case-insensitive: "VIP" isn't added next to an existing "vip".
			if _, err := tx.Exec(ctx, `INSERT INTO customer_tags (store_id, customer_id, tag)
				SELECT $1, c, t FROM unnest($2::uuid[]) AS c, unnest($3::text[]) AS t
				WHERE NOT EXISTS (SELECT 1 FROM customer_tags x WHERE x.customer_id = c AND lower(x.tag) = lower(t))
				ON CONFLICT DO NOTHING`, tx.StoreID(), ids, tags); err != nil {
				return err
			}
		case "remove_tags":
			if _, err := tx.Exec(ctx, `DELETE FROM customer_tags WHERE customer_id = ANY($1) AND lower(tag) = ANY($2)`, ids, lower); err != nil {
				return err
			}
		case "delete":
			for _, id := range ids {
				if err := s.revokeSessions(ctx, tx, q, id); err != nil {
					return err
				}
				if err := q.SoftDeleteCustomer(ctx, id); err != nil {
					return err
				}
			}
		}
		if in.Action != "delete" {
			// Editors open on these customers see a conflict instead of
			// overwriting the new tags.
			if _, err := tx.Exec(ctx, `UPDATE customers SET version = version + 1 WHERE id = ANY($1)`, ids); err != nil {
				return err
			}
		}
		event := map[string]string{"add_tags": "customer.updated", "remove_tags": "customer.updated", "delete": "customer.deleted"}[in.Action]
		for _, id := range ids {
			if err := s.emit(ctx, tx, event, id, nil); err != nil {
				return err
			}
		}
		out.Updated = len(ids)
		return audit.Write(ctx, tx, audit.Entry{Action: "customer.bulk_" + in.Action, ResourceType: resourceCustomer, ResourceID: "bulk",
			Metadata: map[string]any{"count": len(ids), "skipped": out.Skipped, "tags": tags}})
	})
	return out, err
}
