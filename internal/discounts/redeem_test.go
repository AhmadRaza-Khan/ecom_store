package discounts

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/catalog"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/tenancy"
	"github.com/ecom-platform/ecom/internal/testutil/pgtest"
	"github.com/ecom-platform/ecom/internal/testutil/valkeytest"
)

// specs 16 §8: 1000 concurrent redemptions of a code limited to 100 ->
// exactly 100 orders get it.
func TestConcurrentRedemptionsRespectTheLimit(t *testing.T) {
	ctx := context.Background()
	pg := pgtest.New(t)
	app, err := db.Connect(ctx, pg.AppURL, db.Options{MaxConns: 60})
	require.NoError(t, err)
	t.Cleanup(app.Close)
	owner, err := pgx.Connect(ctx, pg.OwnerURL)
	require.NoError(t, err)
	t.Cleanup(func() { owner.Close(ctx) })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	jc, err := jobs.NewInsertClient(app, log)
	require.NoError(t, err)
	tdb := db.NewTenantDB(app)
	s := NewService(tdb, jc, catalog.NewService(tdb, app, jc, valkeytest.New(t), nil, log), nil, log)

	storeID := ids.New()
	_, err = owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency) VALUES ($1, 'promo', 'Promo', 'active', 'QA', 'QAR')`, storeID)
	require.NoError(t, err)
	sctx := tenancy.NewContext(ctx, tenancy.StoreContext{ID: storeID, Handle: "promo", Status: tenancy.StatusActive, Currency: "QAR", Country: "QA"})
	sctx = authz.WithEffective(sctx, authz.Effective{StoreID: storeID, UserID: uuid.New(), Kind: "owner", Permissions: authz.All()})
	sctx = audit.WithActor(sctx, audit.Actor{Type: "user", ID: "t", Name: "T"})
	limit := int32(100)
	d, err := s.Create(sctx, Input{Method: "code", Type: "order", Code: "FLASH100", ValueType: "percentage", Value: "10", UsageLimit: &limit})
	require.NoError(t, err)

	var ok, full atomic.Int32
	var wg sync.WaitGroup
	for range 1000 {
		wg.Go(func() {
			err := tdb.WithStore(sctx, storeID, func(tx db.TenantTx) error {
				return s.Redeem(sctx, tx, RedeemInput{DiscountID: d.ID, OrderID: uuid.New(), Amount: 500, Currency: "QAR"})
			})
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, ErrUsageLimitReached):
				full.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	assert.Equal(t, int32(100), ok.Load())
	assert.Equal(t, int32(900), full.Load())
	got, err := s.Get(sctx, d.ID)
	require.NoError(t, err)
	assert.Equal(t, int32(100), got.UsageCount)
	var rows int
	require.NoError(t, owner.QueryRow(ctx, "SELECT count(*) FROM discount_redemptions WHERE discount_id = $1", d.ID).Scan(&rows))
	assert.Equal(t, 100, rows)
}
