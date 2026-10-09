package tenancy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/db/migrate"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
	"github.com/sooquna/sooquna/internal/testutil/tenantfixtures"
)

// createStore inserts a store row as sooquna_owner (bypasses RLS; test setup only).
func createStore(t *testing.T, owner *pgx.Conn, handle string) uuid.UUID {
	t.Helper()
	id := ids.New()
	_, err := owner.Exec(context.Background(),
		`INSERT INTO stores (id, handle, name, status, country, currency) VALUES ($1, $2, $3, 'active', 'QA', 'QAR')`,
		id, handle, handle)
	require.NoError(t, err)
	return id
}

// tenantTables discovers every table the RLS lint treats as tenant-owned.
func tenantTables(t *testing.T, conn *pgx.Conn) []string {
	t.Helper()
	rows, err := conn.Query(context.Background(), `
		SELECT c.relname FROM pg_class c
		  JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'public'
		  JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'store_id' AND NOT a.attisdropped
		 WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition ORDER BY 1`)
	require.NoError(t, err)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	var out []string
	for _, n := range names {
		if !migrate.GlobalTablesWithStoreID[n] {
			out = append(out, n)
		}
	}
	require.NotEmpty(t, out, "expected at least one tenant table")
	return out
}

// insertSQL builds an INSERT of exactly the fixture's columns, cast from JSON so
// fixtures stay generic.
func insertSQL(table string, row map[string]any) (string, []byte) {
	cols := make([]string, 0, len(row))
	for c := range row {
		cols = append(cols, pgx.Identifier{c}.Sanitize())
	}
	list := strings.Join(cols, ", ")
	tbl := pgx.Identifier{table}.Sanitize()
	raw, _ := json.Marshal(row)
	return fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM json_populate_record(NULL::%s, $1::json)",
		tbl, list, list, tbl), raw
}

func isRLSViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

// TestTenantIsolation is the mandatory isolation suite (specs 02 §9). For every
// tenant table it proves that, in store A's context, store B's rows are invisible,
// unmodifiable, and cannot be written, and that no context means no rows.
func TestTenantIsolation(t *testing.T) {
	ctx := context.Background()
	tdb := pgtest.New(t)

	owner, err := pgx.Connect(ctx, tdb.OwnerURL)
	require.NoError(t, err)
	defer owner.Close(ctx)

	storeA := createStore(t, owner, "store-a")
	storeB := createStore(t, owner, "store-b")

	// One connection, so every check also runs on a connection that previously
	// carried another store's context (transaction-local leakage check).
	cfg, err := pgxpool.ParseConfig(tdb.AppURL)
	require.NoError(t, err)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()
	app := db.NewTenantDB(pool)

	for _, table := range tenantTables(t, owner) {
		t.Run(table, func(t *testing.T) {
			fixture, ok := tenantfixtures.Rows[table]
			if !ok {
				t.Fatalf("tenant table %q has no fixture: add one to internal/testutil/tenantfixtures", table)
			}
			tbl := pgx.Identifier{table}.Sanitize()
			// Prerequisite rows (foreign keys) for every fixture row used below.
			if pre, ok := tenantfixtures.Before[table]; ok {
				for _, c := range []struct {
					s uuid.UUID
					n int
				}{{storeA, 1}, {storeB, 1}, {storeB, 2}, {storeA, 3}} {
					for _, r := range pre(c.s, c.n) {
						q, raw := insertSQL(r.Table, r.Values)
						_, err := owner.Exec(ctx, q+" ON CONFLICT DO NOTHING", raw)
						require.NoError(t, err, "seed prerequisite")
					}
				}
			}
			for _, s := range []uuid.UUID{storeA, storeB} {
				q, raw := insertSQL(table, fixture(s, 1))
				_, err := owner.Exec(ctx, q, raw)
				require.NoError(t, err, "seed fixture row")
			}

			// Append-only tables (audit log) deny UPDATE/DELETE outright, which is stricter.
			// Some tables allow UPDATE but not DELETE (customers are never hard-deleted).
			var canModify, canDelete bool
			require.NoError(t, owner.QueryRow(ctx, `SELECT has_table_privilege('sooquna_app', $1, 'UPDATE'), has_table_privilege('sooquna_app', $1, 'DELETE')`,
				table).Scan(&canModify, &canDelete))

			// Reads: only own rows, even with no WHERE store_id clause. (Other
			// subtests' prerequisite rows may exist, so compare with the truth.)
			var ownRows int
			require.NoError(t, owner.QueryRow(ctx, "SELECT count(*) FROM "+tbl+" WHERE store_id = $1", storeA).Scan(&ownRows))
			require.NoError(t, app.WithStore(ctx, storeA, func(tx db.TenantTx) error {
				var total, foreign int
				require.NoError(t, tx.QueryRow(ctx, "SELECT count(*) FROM "+tbl).Scan(&total))
				require.NoError(t, tx.QueryRow(ctx, "SELECT count(*) FROM "+tbl+" WHERE store_id = $1", storeB).Scan(&foreign))
				assert.Equal(t, ownRows, total, "store A sees exactly its own rows")
				assert.Equal(t, 0, foreign, "store B rows invisible to store A")

				if !canModify {
					return nil
				}
				// Updates/deletes cannot reach store B rows.
				tag, err := tx.Exec(ctx, "UPDATE "+tbl+" SET store_id = store_id WHERE store_id = $1", storeB)
				require.NoError(t, err)
				assert.Zero(t, tag.RowsAffected(), "update reached store B")
				if !canDelete {
					return nil
				}
				tag, err = tx.Exec(ctx, "DELETE FROM "+tbl+" WHERE store_id = $1", storeB)
				require.NoError(t, err)
				assert.Zero(t, tag.RowsAffected(), "delete reached store B")
				return nil
			}))

			// Writes: inserting a store B row from store A context fails WITH CHECK.
			err := app.WithStore(ctx, storeA, func(tx db.TenantTx) error {
				q, raw := insertSQL(table, fixture(storeB, 2))
				_, err := tx.Exec(ctx, q, raw)
				return err
			})
			assert.True(t, isRLSViolation(err), "insert of store B row from store A: want RLS violation, got %v", err)

			// Moving an own row to store B fails WITH CHECK (or is not permitted at all).
			err = app.WithStore(ctx, storeA, func(tx db.TenantTx) error {
				_, err := tx.Exec(ctx, "UPDATE "+tbl+" SET store_id = $1", storeB)
				return err
			})
			assert.True(t, isRLSViolation(err), "re-homing row to store B: want RLS violation, got %v", err)

			// No store context: zero rows (fail closed), no error, on a reused connection.
			var n int
			require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM "+tbl).Scan(&n))
			assert.Zero(t, n, "rows visible without store context")
			q, raw := insertSQL(table, fixture(storeA, 3))
			_, err = pool.Exec(ctx, q, raw)
			assert.True(t, isRLSViolation(err), "insert without store context: want RLS violation, got %v", err)
		})
	}
}

func TestGlobalTablesNotReadableByApp(t *testing.T) {
	ctx := context.Background()
	tdb := pgtest.New(t)
	conn, err := pgx.Connect(ctx, tdb.AppURL)
	require.NoError(t, err)
	defer conn.Close(ctx)
	for _, table := range []string{"stores", "domains_index", "store_cells"} {
		_, err := conn.Exec(ctx, "SELECT 1 FROM "+table+" LIMIT 1")
		assert.True(t, isRLSViolation(err), "%s readable by sooquna_app: %v", table, err)
	}
}

// Partitions carry no RLS of their own; the app must not reach them directly.
func TestPartitionsNotDirectlyAccessible(t *testing.T) {
	ctx := context.Background()
	tdb := pgtest.New(t)
	owner, err := pgx.Connect(ctx, tdb.OwnerURL)
	require.NoError(t, err)
	defer owner.Close(ctx)
	var part string
	require.NoError(t, owner.QueryRow(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		JOIN pg_class p ON p.oid = i.inhparent WHERE p.relname = 'audit_events' LIMIT 1`).Scan(&part))
	app, err := pgx.Connect(ctx, tdb.AppURL)
	require.NoError(t, err)
	defer app.Close(ctx)
	_, err = app.Exec(ctx, "SELECT 1 FROM "+pgx.Identifier{part}.Sanitize()+" LIMIT 1")
	assert.True(t, isRLSViolation(err), "partition %s readable by sooquna_app: %v", part, err)
}

func TestWithStoreRequiresStore(t *testing.T) {
	tdb := pgtest.New(t)
	pool, err := db.Connect(context.Background(), tdb.AppURL, db.Options{})
	require.NoError(t, err)
	defer pool.Close()
	err = db.NewTenantDB(pool).WithStore(context.Background(), uuid.Nil, func(db.TenantTx) error { return nil })
	assert.ErrorIs(t, err, db.ErrNoStore)
}

func TestRLSLint(t *testing.T) {
	ctx := context.Background()
	tdb := pgtest.New(t)
	owner, err := pgx.Connect(ctx, tdb.OwnerURL)
	require.NoError(t, err)
	defer owner.Close(ctx)

	v, err := migrate.CheckRLS(ctx, owner)
	require.NoError(t, err)
	assert.Empty(t, v, "migrations must pass the RLS lint")

	// A careless new table is caught.
	_, err = owner.Exec(ctx, `
		CREATE TABLE careless (id uuid PRIMARY KEY, store_id uuid NOT NULL);
		CREATE TABLE half_done (id uuid PRIMARY KEY, store_id uuid NOT NULL);
		ALTER TABLE half_done ENABLE ROW LEVEL SECURITY;
		CREATE POLICY tenant_isolation ON half_done USING (true);
		CREATE TABLE widened (id uuid PRIMARY KEY, store_id uuid NOT NULL);
		ALTER TABLE widened ENABLE ROW LEVEL SECURITY;
		ALTER TABLE widened FORCE ROW LEVEL SECURITY;
		CREATE POLICY tenant_isolation ON widened
		  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
		  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
		CREATE POLICY everyone ON widened USING (true);`)
	require.NoError(t, err)

	v, err = migrate.CheckRLS(ctx, owner)
	require.NoError(t, err)
	got := map[string][]string{}
	for _, x := range v {
		got[x.Table] = append(got[x.Table], x.Reason)
	}
	assert.Len(t, got["careless"], 3)  // not enabled, not forced, no policy
	assert.Len(t, got["half_done"], 3) // not forced, bad USING, bad WITH CHECK
	assert.Len(t, got["widened"], 1)   // extra permissive policy
}

// BenchmarkWithStore measures the RLS context overhead against a plain
// transaction (acceptance: p95 overhead < 0.3ms).
func BenchmarkWithStore(b *testing.B) {
	ctx := context.Background()
	tdb := pgtest.New(b)
	pool, err := db.Connect(ctx, tdb.AppURL, db.Options{})
	require.NoError(b, err)
	defer pool.Close()
	app := db.NewTenantDB(pool)
	storeID := ids.New()

	b.Run("plain_tx", func(b *testing.B) {
		for b.Loop() {
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "SELECT count(*) FROM idempotency_keys")
				return err
			})
			require.NoError(b, err)
		}
	})
	b.Run("with_store", func(b *testing.B) {
		for b.Loop() {
			err := app.WithStore(ctx, storeID, func(tx db.TenantTx) error {
				_, err := tx.Exec(ctx, "SELECT count(*) FROM idempotency_keys")
				return err
			})
			require.NoError(b, err)
		}
	})
}
