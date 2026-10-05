// Package tenantfixtures provides one minimal valid row per tenant table for the
// RLS isolation suite (internal/tenancy). The suite discovers tenant tables from
// the schema and FAILS for any table without an entry here, so every module that
// adds a tenant table must add its fixture in the same change.
package tenantfixtures

import (
	"fmt"

	"github.com/google/uuid"
)

// RowFunc returns column values for the n-th fixture row owned by storeID. Values
// are JSON-encoded and cast via json_populate_record, so use JSON-friendly types
// (bytea as "\\x..." hex strings).
type RowFunc func(storeID uuid.UUID, n int) map[string]any

var Rows = map[string]RowFunc{
	"idempotency_keys": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "key": fmt.Sprintf("key-%d", n), "request_hash": "\\x00"}
	},
	"roles": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Role %d", n), "permissions": []string{"orders.view"}}
	},
	"store_members": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "user_id": uuid.New(), "kind": "staff", "role_key": "support"}
	},
	"store_invitations": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "email": fmt.Sprintf("invitee%d@example.com", n),
			"token_hash": fmt.Sprintf("\\x%x", uuid.New()), "invited_by": uuid.New(), "expires_at": "2099-01-01T00:00:00Z"}
	},
	"ownership_transfers": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "from_user_id": uuid.New(), "to_user_id": uuid.New(),
			"token_hash": fmt.Sprintf("\\x%x", uuid.New()), "expires_at": "2099-01-01T00:00:00Z", "cancelled_at": "2026-01-01T00:00:00Z"}
	},
	"audit_events": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "actor_type": "system", "action": fmt.Sprintf("test.event_%d", n)}
	},
}
