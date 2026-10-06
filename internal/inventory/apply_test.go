package inventory

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/testutil/pgtest"
	"github.com/ecom-platform/ecom/internal/testutil/valkeytest"
)

type engineEnv struct {
	t      *testing.T
	ctx    context.Context
	tdb    *db.TenantDB
	owner  *pgx.Conn
	engine *Engine
	store  uuid.UUID
	loc    uuid.UUID
	loc2   uuid.UUID
}

func newEngineEnv(t *testing.T, maxConns int32) *engineEnv {
	t.Helper()
	ctx := context.Background()
	pg := pgtest.New(t)
	app, err := db.Connect(ctx, pg.AppURL, db.Options{MaxConns: maxConns})
	require.NoError(t, err)
	t.Cleanup(app.Close)
	owner, err := pgx.Connect(ctx, pg.OwnerURL)
	require.NoError(t, err)
	t.Cleanup(func() { owner.Close(ctx) })
	jc, err := jobs.NewInsertClient(app, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	e := &engineEnv{t: t, ctx: audit.WithActor(ctx, audit.Actor{Type: "user", ID: "test"}), tdb: db.NewTenantDB(app), owner: owner,
		engine: &Engine{events: newEmitter(jc)}, store: ids.New(), loc: ids.New(), loc2: ids.New()}
	_, err = owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency) VALUES ($1, 'inv', 'Inv', 'active', 'QA', 'QAR')`, e.store)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO locations (store_id, id, name, position) VALUES ($1, $2, 'Doha', 1), ($1, $3, 'Lusail', 2)`, e.store, e.loc, e.loc2)
	require.NoError(t, err)
	_, _ = valkeytest.New(t), 0
	return e
}

// item creates a product + variant + inventory item with qty at loc.
func (e *engineEnv) item(qty int, policy string) uuid.UUID {
	e.t.Helper()
	pid, vid, iid := ids.New(), ids.New(), ids.New()
	_, err := e.owner.Exec(e.ctx, `INSERT INTO products (store_id, id, title, handle) VALUES ($1, $2, 'P', $3)`, e.store, pid, "p-"+pid.String())
	require.NoError(e.t, err)
	_, err = e.owner.Exec(e.ctx, `INSERT INTO variants (store_id, id, product_id, title, price, position, inventory_policy) VALUES ($1, $2, $3, 'Default Title', 100, 1, $4)`,
		e.store, vid, pid, policy)
	require.NoError(e.t, err)
	_, err = e.owner.Exec(e.ctx, `INSERT INTO inventory_items (store_id, id, variant_id) VALUES ($1, $2, $3)`, e.store, iid, vid)
	require.NoError(e.t, err)
	if qty != 0 {
		require.NoError(e.t, e.tdb.WithStore(e.ctx, e.store, func(tx db.TenantTx) error {
			_, err := e.engine.Apply(e.ctx, tx, []Change{{ItemID: iid, LocationID: e.loc, State: Available, Set: &qty, Reason: "received"}})
			return err
		}))
	}
	return iid
}

func (e *engineEnv) level(item, loc uuid.UUID) Level {
	e.t.Helper()
	var l Level
	require.NoError(e.t, e.owner.QueryRow(e.ctx, `SELECT available, committed, reserved, incoming, damaged FROM inventory_levels
		WHERE inventory_item_id = $1 AND location_id = $2`, item, loc).Scan(&l.Available, &l.Committed, &l.Reserved, &l.Incoming, &l.Damaged))
	return l
}

// ledgerMatches checks the acceptance invariant: ledger sum per
// (item, location, state) equals the level column.
func (e *engineEnv) ledgerMatches() {
	e.t.Helper()
	var mismatches int
	require.NoError(e.t, e.owner.QueryRow(e.ctx, verifySQL+` SELECT count(*) FROM mismatches`, e.store).Scan(&mismatches))
	assert.Zero(e.t, mismatches, "ledger and levels disagree")
}

func TestNoOversellUnderConcurrency(t *testing.T) {
	e := newEngineEnv(t, 40)
	hot, other := e.item(100, "deny"), e.item(1000, "deny")

	var wg sync.WaitGroup
	var ok, short, deadlocks, otherErr atomic.Int64
	for i := range 500 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Two items in random order: lock ordering must prevent deadlocks.
			lines := []Line{{ItemID: hot, LocationID: e.loc, Qty: 1}, {ItemID: other, LocationID: e.loc, Qty: 1}}
			if rand.IntN(2) == 0 {
				lines[0], lines[1] = lines[1], lines[0]
			}
			err := e.tdb.WithStore(e.ctx, e.store, func(tx db.TenantTx) error {
				_, err := e.engine.Reserve(e.ctx, tx, uuid.New(), lines, 15*time.Minute)
				return err
			})
			var ie *InsufficientError
			var pg *pgconn.PgError
			switch {
			case err == nil:
				ok.Add(1)
			case errors.As(err, &ie):
				short.Add(1)
			case errors.As(err, &pg) && pg.Code == "40P01":
				deadlocks.Add(1)
			default:
				otherErr.Add(1)
				t.Logf("checkout %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	assert.EqualValues(t, 100, ok.Load(), "exactly the available units are sold")
	assert.EqualValues(t, 400, short.Load())
	assert.Zero(t, deadlocks.Load(), "deadlocks")
	assert.Zero(t, otherErr.Load())
	assert.Equal(t, Level{Available: 0, Reserved: 100}, e.level(hot, e.loc))
	assert.Equal(t, Level{Available: 900, Reserved: 100}, e.level(other, e.loc))
	e.ledgerMatches()
}

func TestReservationLifecycle(t *testing.T) {
	e := newEngineEnv(t, 5)
	item := e.item(10, "deny")
	in := func(fn func(tx db.TenantTx) error) { require.NoError(t, e.tdb.WithStore(e.ctx, e.store, fn)) }

	co1, co2, order := uuid.New(), uuid.New(), uuid.New()
	in(func(tx db.TenantTx) error {
		lines, err := e.engine.Reserve(e.ctx, tx, co1, []Line{{ItemID: item, Qty: 3}}, time.Minute) // allocated
		require.Equal(t, e.loc, lines[0].LocationID, "allocation picks the location with stock")
		return err
	})
	in(func(tx db.TenantTx) error {
		_, err := e.engine.Reserve(e.ctx, tx, co2, []Line{{ItemID: item, LocationID: e.loc, Qty: 2}}, time.Minute)
		return err
	})
	assert.Equal(t, Level{Available: 5, Reserved: 5}, e.level(item, e.loc))

	in(func(tx db.TenantTx) error { return e.engine.Commit(e.ctx, tx, co1, order) })
	in(func(tx db.TenantTx) error { return e.engine.Release(e.ctx, tx, co2) })
	in(func(tx db.TenantTx) error { return e.engine.Release(e.ctx, tx, co2) }) // idempotent
	assert.Equal(t, Level{Available: 7, Committed: 3}, e.level(item, e.loc))

	in(func(tx db.TenantTx) error {
		return e.engine.Fulfil(e.ctx, tx, order, []Line{{ItemID: item, LocationID: e.loc, Qty: 2}})
	})
	in(func(tx db.TenantTx) error {
		return e.engine.CancelCommitted(e.ctx, tx, order, []Line{{ItemID: item, LocationID: e.loc, Qty: 1}})
	})
	in(func(tx db.TenantTx) error {
		return e.engine.Restock(e.ctx, tx, "return", "r1", []Line{{ItemID: item, LocationID: e.loc, Qty: 1}})
	})
	assert.Equal(t, Level{Available: 9}, e.level(item, e.loc))
	e.ledgerMatches()

	// Over-committing fails atomically: nothing changes.
	err := e.tdb.WithStore(e.ctx, e.store, func(tx db.TenantTx) error {
		_, err := e.engine.CommitDirect(e.ctx, tx, uuid.New(), []Line{{ItemID: item, LocationID: e.loc, Qty: 50}})
		return err
	})
	var ie *InsufficientError
	require.ErrorAs(t, err, &ie)
	assert.Equal(t, Level{Available: 9}, e.level(item, e.loc))
}

func TestContinueSellingAndValidation(t *testing.T) {
	e := newEngineEnv(t, 5)
	backorder := e.item(1, "continue")
	run := func(changes ...Change) error {
		return e.tdb.WithStore(e.ctx, e.store, func(tx db.TenantTx) error { _, err := e.engine.Apply(e.ctx, tx, changes); return err })
	}
	// Selling a "continue" variant may go negative...
	require.NoError(t, run(Change{ItemID: backorder, LocationID: e.loc, State: Available, Delta: -3, Reason: "sale"}))
	assert.Equal(t, -2, e.level(backorder, e.loc).Available)
	// ...but a manual correction can't, and no other state can.
	var ie *InsufficientError
	require.ErrorAs(t, run(Change{ItemID: backorder, LocationID: e.loc, State: Available, Delta: -1, Reason: "correction"}), &ie)
	require.ErrorAs(t, run(Change{ItemID: backorder, LocationID: e.loc, State: Damaged, Delta: -1, Reason: "damaged"}), &ie)
	assert.Error(t, run(Change{ItemID: backorder, LocationID: e.loc, State: "bogus", Delta: 1, Reason: "other"}))
	assert.Error(t, run(Change{ItemID: backorder, LocationID: e.loc, State: Available, Delta: 1, Reason: "bogus"}))
	assert.Error(t, run(Change{ItemID: backorder, LocationID: uuid.New(), State: Available, Delta: 1, Reason: "received"}), "unknown location")

	// Set computes the delta; untracked items reject manual changes and skip sales.
	ten := 10
	require.NoError(t, run(Change{ItemID: backorder, LocationID: e.loc2, State: Available, Set: &ten, Reason: "cycle_count"}))
	assert.Equal(t, 10, e.level(backorder, e.loc2).Available)
	untracked := e.item(0, "deny")
	_, err := e.owner.Exec(e.ctx, `UPDATE inventory_items SET tracked = false WHERE id = $1`, untracked)
	require.NoError(t, err)
	assert.ErrorIs(t, run(Change{ItemID: untracked, LocationID: e.loc, State: Available, Delta: 5, Reason: "correction"}), ErrNotTracked)
	require.NoError(t, run(Change{ItemID: untracked, LocationID: e.loc, State: Available, Delta: -5, Reason: "sale"}), "untracked items sell freely")
	e.ledgerMatches()
}

func TestStockEvents(t *testing.T) {
	e := newEngineEnv(t, 5)
	item := e.item(10, "deny") // store default threshold: 5
	events := func() []string {
		rows, err := e.owner.Query(e.ctx, `SELECT args->'event'->>'type' FROM river_job WHERE kind = 'event.dispatch' AND args->'event'->>'type' LIKE 'inventory.%' ORDER BY id`)
		require.NoError(t, err)
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			out = append(out, s)
		}
		return out
	}
	step := func(delta int) {
		require.NoError(t, e.tdb.WithStore(e.ctx, e.store, func(tx db.TenantTx) error {
			_, err := e.engine.Apply(e.ctx, tx, []Change{{ItemID: item, LocationID: e.loc, State: Available, Delta: delta, Reason: "correction"}})
			return err
		}))
	}
	step(-4) // 6: nothing
	step(-2) // 4: low stock
	step(-4) // 0: out of stock
	step(3)  // 3: back in stock
	// The initial stocking (0 -> 10) counts as back in stock too.
	assert.Equal(t, []string{"inventory.back_in_stock", "inventory.low_stock", "inventory.out_of_stock", "inventory.back_in_stock"}, events())
	var updated int
	require.NoError(t, e.owner.QueryRow(e.ctx, `SELECT count(*) FROM river_job WHERE args->'event'->>'type' = 'inventory_level.updated'`).Scan(&updated))
	assert.Equal(t, 1, updated, "level updates are debounced per item")
}
