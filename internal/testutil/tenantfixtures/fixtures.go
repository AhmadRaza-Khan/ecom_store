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
}
