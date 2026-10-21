package storeexport

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/db/migrate"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
)

// A new tenant table must be decided here: exported, or left out and why.
// Otherwise a table of tokens could end up in merchants' exports unnoticed.
func TestEveryTableHasAPolicy(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pgtest.New(t).OwnerURL)
	require.NoError(t, err)
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `SELECT c.relname, array_agg(a2.attname::text) FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'public'
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'store_id' AND NOT a.attisdropped
		JOIN pg_attribute a2 ON a2.attrelid = c.oid AND a2.attnum > 0 AND NOT a2.attisdropped
		WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition GROUP BY c.relname`)
	require.NoError(t, err)
	columns := map[string][]string{}
	for rows.Next() {
		var name string
		var cols []string
		require.NoError(t, rows.Scan(&name, &cols))
		if !migrate.GlobalTablesWithStoreID[name] {
			columns[name] = cols
		}
	}
	require.NoError(t, rows.Err())
	require.NotEmpty(t, columns)

	for table := range columns {
		assert.Contains(t, tables, table, "tenant table %q has no export policy: add it to internal/storeexport/tables.go", table)
	}
	for table, p := range tables {
		cols, ok := columns[table]
		if !assert.True(t, ok, "policy for %q, which isn't a tenant table", table) {
			continue
		}
		for _, c := range p.redact {
			assert.Contains(t, cols, c, "%s: redacted column %q doesn't exist", table, c)
		}
		assert.False(t, p.skip != "" && len(p.redact) > 0, "%s: skipped tables need no redactions", table)
	}
}
