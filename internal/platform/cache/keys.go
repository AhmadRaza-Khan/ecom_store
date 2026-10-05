package cache

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Every Valkey key is namespaced (specs 00 §10, 02 §5):
//
//	s:{store_id}:{kind}:{id}   tenant data — use StoreKeys
//	g:{kind}:{id}              global data (host index, rate limits per IP, ...) — use GlobalKey
//
// TestKeysAreNamespaced fails the build if code uses a literal key outside these prefixes.

// GlobalKey builds a non-tenant key.
func GlobalKey(kind string, parts ...string) string {
	return "g:" + kind + ":" + strings.Join(parts, ":")
}

// StoreKeys builds keys for one store.
type StoreKeys struct {
	storeID uuid.UUID
}

func ForStore(storeID uuid.UUID) StoreKeys { return StoreKeys{storeID: storeID} }

func (k StoreKeys) prefix() string { return "s:" + k.storeID.String() + ":" }

// Key returns s:{store_id}:{kind}:{parts...}. Use for data invalidated explicitly.
func (k StoreKeys) Key(kind string, parts ...string) string {
	return k.prefix() + kind + ":" + strings.Join(parts, ":")
}

// EpochKey holds the store's cache epoch counter.
func (k StoreKeys) EpochKey() string { return k.prefix() + "epoch" }

// Versioned returns s:{store_id}:e{epoch}:{kind}:{parts...}. Bumping the epoch
// (BumpEpoch) orphans every versioned key for the store at once; orphans expire
// by TTL.
func (k StoreKeys) Versioned(ctx context.Context, rc redis.Cmdable, kind string, parts ...string) (string, error) {
	epoch, err := rc.Get(ctx, k.EpochKey()).Int64()
	if err != nil && !errors.Is(err, redis.Nil) {
		return "", err
	}
	return k.prefix() + "e" + strconv.FormatInt(epoch, 10) + ":" + kind + ":" + strings.Join(parts, ":"), nil
}

// BumpEpoch invalidates all versioned keys of the store.
func (k StoreKeys) BumpEpoch(ctx context.Context, rc redis.Cmdable) error {
	return rc.Incr(ctx, k.EpochKey()).Err()
}
