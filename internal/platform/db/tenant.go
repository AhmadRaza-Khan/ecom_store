package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// ErrNoStore is returned when WithStore is called with the nil UUID.
var ErrNoStore = errors.New("db: store id is required")

// TenantDB is the sooquna_app pool (RLS enforced). Its only way to run queries is
// WithStore, so tenant tables can never be queried without a store context.
type TenantDB struct {
	pool *pgxpool.Pool
}

func NewTenantDB(pool *pgxpool.Pool) *TenantDB { return &TenantDB{pool: pool} }

// TenantTx is a transaction bound to one store via the transaction-local
// app.store_id setting. It can only be obtained from WithStore. It satisfies
// sqlc's DBTX interface, so generated tenant repos accept it directly.
type TenantTx struct {
	tx      pgx.Tx
	storeID uuid.UUID
}

func (t TenantTx) StoreID() uuid.UUID { return t.storeID }

func (t TenantTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.tx.Exec(ctx, sql, args...)
}

func (t TenantTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.tx.Query(ctx, sql, args...)
}

func (t TenantTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.tx.QueryRow(ctx, sql, args...)
}

func (t TenantTx) CopyFrom(ctx context.Context, table pgx.Identifier, cols []string, src pgx.CopyFromSource) (int64, error) {
	return t.tx.CopyFrom(ctx, table, cols, src)
}

func (t TenantTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	return t.tx.SendBatch(ctx, b)
}

// PgxTx exposes the underlying transaction for River's InsertTx (the outbox).
// Use jobs.InsertForStore rather than calling this directly.
func (t TenantTx) PgxTx() pgx.Tx { return t.tx }

// WithStore runs fn in a transaction where RLS restricts every tenant table to
// storeID. The setting is transaction-local (set_config(..., true)), so it is safe
// with PgBouncer transaction pooling and never leaks to the next user of the
// connection. fn's error rolls the transaction back.
func (d *TenantDB) WithStore(ctx context.Context, storeID uuid.UUID, fn func(TenantTx) error) error {
	return d.WithStoreTx(ctx, storeID, pgx.TxOptions{}, fn)
}

// WithStoreTx is WithStore with transaction options, e.g. a read-only
// repeatable-read snapshot for a consistent export.
func (d *TenantDB) WithStoreTx(ctx context.Context, storeID uuid.UUID, opts pgx.TxOptions, fn func(TenantTx) error) error {
	if storeID == uuid.Nil {
		return ErrNoStore
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("store_id", storeID.String()))
	return pgx.BeginTxFunc(ctx, d.pool, opts, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('app.store_id', $1, true)", storeID.String()); err != nil {
			return fmt.Errorf("db: set store context: %w", err)
		}
		return fn(TenantTx{tx: tx, storeID: storeID})
	})
}

// Pool returns the raw pool for non-tenant work that the app role is allowed to
// do: the narrow lookup functions (store_context_by_*) and River.
func (d *TenantDB) Pool() *pgxpool.Pool { return d.pool }

// PlatformDB is the sooquna_platform pool (BYPASSRLS): global tables and cross-store
// jobs only. It is a distinct type so platform access is explicit at every call
// site; each use is audited (module 03).
type PlatformDB struct {
	pool *pgxpool.Pool
}

func NewPlatformDB(pool *pgxpool.Pool) *PlatformDB { return &PlatformDB{pool: pool} }

func (d *PlatformDB) Pool() *pgxpool.Pool { return d.pool }

// Tx runs fn in a platform transaction.
func (d *PlatformDB) Tx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, d.pool, fn)
}
