package retention_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/retention"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
	"github.com/sooquna/sooquna/internal/testutil/tenantfixtures"
)

func insert(ctx context.Context, t *testing.T, conn *pgx.Conn, table string, row map[string]any) {
	t.Helper()
	cols := make([]string, 0, len(row))
	for c := range row {
		cols = append(cols, pgx.Identifier{c}.Sanitize())
	}
	list, tbl := strings.Join(cols, ", "), pgx.Identifier{table}.Sanitize()
	raw, _ := json.Marshal(row)
	_, err := conn.Exec(ctx, fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM json_populate_record(NULL::%s, $1::json) ON CONFLICT DO NOTHING",
		tbl, list, list, tbl), raw)
	require.NoError(t, err, table)
}

// Every rule: a row past its retention goes (or loses its personal fields),
// a recent one stays as it was.
func TestSchedule(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	owner, err := pgx.Connect(ctx, db.OwnerURL)
	require.NoError(t, err)
	defer owner.Close(ctx)
	pool, err := pgxpool.New(ctx, db.PlatformURL)
	require.NoError(t, err)
	defer pool.Close()

	store := ids.New()
	_, err = owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency) VALUES ($1, 'ret', 'ret', 'active', 'QA', 'QAR')`, store)
	require.NoError(t, err)

	for _, r := range retention.Schedule {
		t.Run(r.Table, func(t *testing.T) {
			for n := 1; n <= 2; n++ {
				if pre, ok := tenantfixtures.Before[r.Table]; ok {
					for _, p := range pre(store, n) {
						insert(ctx, t, owner, p.Table, p.Values)
					}
				}
				insert(ctx, t, owner, r.Table, tenantfixtures.Rows[r.Table](store, n))
			}
			// Row 1 is past retention, row 2 is a day younger than it.
			col := pgx.Identifier{r.Column}.Sanitize()
			tbl := pgx.Identifier{r.Table}.Sanitize()
			_, err := owner.Exec(ctx, `WITH x AS (SELECT ctid, row_number() OVER (ORDER BY ctid) AS n FROM `+tbl+`)
				UPDATE `+tbl+` t SET `+col+` = CASE WHEN x.n = 1 THEN now() - make_interval(secs => $1) - interval '1 day'
				ELSE now() - make_interval(secs => $1) + interval '1 day' END FROM x WHERE x.ctid = t.ctid`, r.Keep.Seconds())
			require.NoError(t, err)

			n, err := retention.Apply(ctx, pool, r)
			require.NoError(t, err)
			assert.EqualValues(t, 1, n, "the old row only")
			again, err := retention.Apply(ctx, pool, r)
			require.NoError(t, err)
			assert.Zero(t, again, "nothing left to do")

			var rows int
			require.NoError(t, owner.QueryRow(ctx, `SELECT count(*) FROM `+tbl).Scan(&rows))
			if r.Anonymize == "" {
				assert.Equal(t, 1, rows, "deleted")
				return
			}
			assert.Equal(t, 2, rows, "anonymized rows stay")
			var redacted int
			require.NoError(t, owner.QueryRow(ctx, `SELECT count(*) FROM `+tbl+` WHERE email = 'redacted@invalid' AND vars = '{}'`).Scan(&redacted))
			assert.Equal(t, 1, redacted)
		})
	}
}
