package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
)

func TestMigratedDatabaseRoles(t *testing.T) {
	ctx := context.Background()
	tdb := pgtest.New(t)

	app, err := db.Connect(ctx, tdb.AppURL, db.Options{StatementTimeout: 5 * time.Second})
	require.NoError(t, err)
	defer app.Close()

	var role, timeout string
	var bypass bool
	require.NoError(t, app.QueryRow(ctx,
		`SELECT current_user, current_setting('statement_timeout'), rolbypassrls
		   FROM pg_roles WHERE rolname = current_user`).Scan(&role, &timeout, &bypass))
	assert.Equal(t, "sooquna_app", role)
	assert.Equal(t, "5s", timeout)
	assert.False(t, bypass, "sooquna_app must never bypass RLS")

	// The app role cannot change the schema.
	_, err = app.Exec(ctx, `CREATE TABLE should_fail (id int)`)
	require.Error(t, err)

	// River tables exist and the app role can use them (default privileges applied).
	var n int
	require.NoError(t, app.QueryRow(ctx, `SELECT count(*) FROM river_job`).Scan(&n))

	// updated_at trigger function is available.
	var exists bool
	require.NoError(t, app.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM pg_proc WHERE proname = 'set_updated_at')`).Scan(&exists))
	assert.True(t, exists)
}

func TestEachTestGetsIsolatedDatabase(t *testing.T) {
	a, b := pgtest.New(t), pgtest.New(t)
	assert.NotEqual(t, a.Name, b.Name)
}
