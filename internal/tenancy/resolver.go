package tenancy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

var ErrStoreNotFound = errs.NotFound("store_not_found", "Store not found.")

// Resolver loads StoreContexts through Valkey, falling back to Postgres via the
// store_context_by_* lookup functions (the app role cannot read stores directly).
//
// Cache layout:
//
//	s:{store_id}:store:ctx   StoreContext JSON         (invalidate on store change)
//	g:host:{hostname}        store id, "" if unknown   (invalidate on domain change)
//
// A Valkey outage degrades to direct DB lookups; it never fails the request.
type Resolver struct {
	pool   *pgxpool.Pool
	rc     redis.Cmdable
	log    *slog.Logger
	TTL    time.Duration
	NegTTL time.Duration // unknown hosts; bounds DB load from random Host headers
}

func NewResolver(pool *pgxpool.Pool, rc redis.Cmdable, log *slog.Logger) *Resolver {
	return &Resolver{pool: pool, rc: rc, log: log, TTL: 5 * time.Minute, NegTTL: 30 * time.Second}
}

func storeCacheKey(id uuid.UUID) string { return cache.ForStore(id).Key("store", "ctx2") } // ctx2: + country
func hostKey(host string) string        { return cache.GlobalKey("host", host) }
func (r *Resolver) warn(ctx context.Context, msg string, err error) {
	r.log.WarnContext(ctx, msg, slog.Any("error", err))
}

// ByID resolves a store by id (admin URLs, API tokens, jobs).
func (r *Resolver) ByID(ctx context.Context, id uuid.UUID) (StoreContext, error) {
	if id == uuid.Nil {
		return StoreContext{}, ErrStoreNotFound
	}
	if raw, err := r.rc.Get(ctx, storeCacheKey(id)).Bytes(); err == nil {
		var sc StoreContext
		if json.Unmarshal(raw, &sc) == nil {
			return sc, nil
		}
	} else if !errors.Is(err, redis.Nil) {
		r.warn(ctx, "store cache read failed", err)
	}

	sc, err := r.query(ctx, `SELECT * FROM store_context_by_id($1)`, id)
	if err != nil {
		return StoreContext{}, err
	}
	r.store(ctx, sc)
	return sc, nil
}

// ByHost resolves a storefront request's Host header.
func (r *Resolver) ByHost(ctx context.Context, rawHost string) (StoreContext, error) {
	host, err := NormalizeHost(rawHost)
	if err != nil {
		return StoreContext{}, ErrStoreNotFound
	}

	cached, err := r.rc.Get(ctx, hostKey(host)).Result()
	switch {
	case err == nil && cached == "":
		return StoreContext{}, ErrStoreNotFound // negative cache
	case err == nil:
		if id, perr := uuid.Parse(cached); perr == nil {
			return r.ByID(ctx, id)
		}
	case !errors.Is(err, redis.Nil):
		r.warn(ctx, "host cache read failed", err)
	}

	sc, err := r.query(ctx, `SELECT * FROM store_context_by_host($1)`, host)
	if errors.Is(err, ErrStoreNotFound) {
		if cerr := r.rc.Set(ctx, hostKey(host), "", r.NegTTL).Err(); cerr != nil {
			r.warn(ctx, "host cache write failed", cerr)
		}
		return StoreContext{}, err
	}
	if err != nil {
		return StoreContext{}, err
	}
	if cerr := r.rc.Set(ctx, hostKey(host), sc.ID.String(), r.TTL).Err(); cerr != nil {
		r.warn(ctx, "host cache write failed", cerr)
	}
	r.store(ctx, sc)
	return sc, nil
}

// InvalidateStore drops the cached StoreContext (call after status/settings change).
func (r *Resolver) InvalidateStore(ctx context.Context, id uuid.UUID) error {
	return r.rc.Del(ctx, storeCacheKey(id)).Err()
}

// InvalidateHost drops a hostname mapping (call after domains_index changes).
func (r *Resolver) InvalidateHost(ctx context.Context, rawHost string) error {
	host, err := NormalizeHost(rawHost)
	if err != nil {
		return err
	}
	return r.rc.Del(ctx, hostKey(host)).Err()
}

func (r *Resolver) store(ctx context.Context, sc StoreContext) {
	raw, err := json.Marshal(sc)
	if err != nil {
		return
	}
	if err := r.rc.Set(ctx, storeCacheKey(sc.ID), raw, r.TTL).Err(); err != nil {
		r.warn(ctx, "store cache write failed", err)
	}
}

func (r *Resolver) query(ctx context.Context, sql string, arg any) (StoreContext, error) {
	var sc StoreContext
	var status string
	var orgID *uuid.UUID
	err := r.pool.QueryRow(ctx, sql, arg).Scan(
		&sc.ID, &sc.Handle, &sc.Name, &status, &sc.CellID, &sc.Currency, &sc.Timezone, &sc.PrimaryLocale, &orgID, &sc.Development, &sc.Country, &sc.PrimaryHost,
		&sc.NoRedirectHosts)
	if orgID != nil {
		sc.OrgID = *orgID
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return StoreContext{}, ErrStoreNotFound
	}
	if err != nil {
		return StoreContext{}, fmt.Errorf("tenancy: resolve store: %w", err)
	}
	sc.Status = Status(status)
	return sc, nil
}
