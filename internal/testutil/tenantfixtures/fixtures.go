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

// Prereq is a row (table, values) that must exist before a fixture row.
type Prereq func(storeID uuid.UUID, n int) (string, map[string]any)

// fixedID is a deterministic id so a fixture and its prerequisite agree.
func fixedID(storeID uuid.UUID, n int, kind string) uuid.UUID {
	return uuid.NewSHA1(storeID, []byte(fmt.Sprintf("%s-%d", kind, n)))
}

// Before lists prerequisites for tables with foreign keys to other tenant tables.
var Before = map[string]Prereq{
	"asset_references": func(s uuid.UUID, n int) (string, map[string]any) {
		return "assets", map[string]any{"store_id": s, "id": fixedID(s, n, "asset"), "kind": "image", "purpose": "library",
			"filename": "ref.jpg", "content_type": "image/jpeg", "size_bytes": 1, "public": true, "status": "ready"}
	},
}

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
	"assets": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "kind": "image", "purpose": "library",
			"filename": fmt.Sprintf("f%d.jpg", n), "content_type": "image/jpeg", "size_bytes": 10, "public": true, "status": "ready"}
	},
	"uploads": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "purpose": "library", "filename": fmt.Sprintf("u%d.jpg", n),
			"content_type": "image/jpeg", "size_bytes": 10, "storage_key": "k", "expires_at": "2099-01-01T00:00:00Z"}
	},
	"asset_references": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "asset_id": fixedID(s, n, "asset"), "ref_type": "product", "ref_id": fmt.Sprintf("p%d", n)}
	},
	"storage_usage": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "bytes_used": 1}
	},
	"audit_events": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "actor_type": "system", "action": fmt.Sprintf("test.event_%d", n)}
	},
}
