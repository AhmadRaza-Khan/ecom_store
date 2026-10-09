// Package oauth is the embedded OAuth 2.1 / OpenID Connect authorization server
// (specs 01 §3) built on ory/fosite, plus the access-token verifier used by
// api.sooquna.com and the admin SPA's BFF.
package oauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	josev3 "github.com/go-jose/go-jose/v3"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/oauth/oauthdb"
	"github.com/sooquna/sooquna/internal/platform/crypto"
)

// ErrNoSigningKey means no active key exists; run `sooqunactl keys rotate`.
var ErrNoSigningKey = errors.New("oauth: no active signing key (run: sooqunactl keys rotate)")

const (
	activeKeys     = 2 // the signer plus its predecessor, so in-flight tokens verify
	keyReloadEvery = time.Minute
)

type signingKey struct {
	kid  string
	priv *ecdsa.PrivateKey
}

// KeyManager holds the ES256 signing keys, envelope-encrypted in Postgres and
// cached in memory. Every node reloads periodically, and immediately when it
// meets an unknown kid, so `sooqunactl keys rotate` propagates without restarts.
type KeyManager struct {
	q       *oauthdb.Queries
	keyring crypto.Keyring
	log     *slog.Logger

	mu       sync.RWMutex
	keys     []signingKey // newest first
	loadedAt time.Time
	lastMiss time.Time
}

func NewKeyManager(pool *pgxpool.Pool, keyring crypto.Keyring, log *slog.Logger) *KeyManager {
	return &KeyManager{q: oauthdb.New(pool), keyring: keyring, log: log}
}

func keyAAD(kid string) []byte { return []byte("oauth_signing_key:" + kid) }

func (k *KeyManager) load(ctx context.Context) error {
	rows, err := k.q.ListActiveSigningKeys(ctx)
	if err != nil {
		return fmt.Errorf("oauth: load keys: %w", err)
	}
	keys := make([]signingKey, 0, len(rows))
	for _, r := range rows {
		der, err := k.keyring.Decrypt(r.PrivateKeyEncrypted, keyAAD(r.Kid))
		if err != nil {
			return fmt.Errorf("oauth: decrypt key %s: %w", r.Kid, err)
		}
		priv, err := x509.ParseECPrivateKey(der)
		if err != nil {
			return fmt.Errorf("oauth: parse key %s: %w", r.Kid, err)
		}
		keys = append(keys, signingKey{kid: r.Kid, priv: priv})
	}
	k.mu.Lock()
	k.keys, k.loadedAt = keys, time.Now()
	k.mu.Unlock()
	return nil
}

func (k *KeyManager) snapshot(ctx context.Context) ([]signingKey, error) {
	k.mu.RLock()
	keys, stale := k.keys, time.Since(k.loadedAt) > keyReloadEvery
	k.mu.RUnlock()
	if stale || len(keys) == 0 {
		if err := k.load(ctx); err != nil {
			if len(keys) > 0 {
				k.log.WarnContext(ctx, "signing key reload failed; using cached keys", slog.Any("error", err))
				return keys, nil
			}
			return nil, err
		}
		k.mu.RLock()
		keys = k.keys
		k.mu.RUnlock()
	}
	return keys, nil
}

// Ensure loads keys and, if none exist and autoCreate is set (local/test only),
// creates the first one. Production keys are created with `sooqunactl keys rotate`.
func (k *KeyManager) Ensure(ctx context.Context, autoCreate bool) error {
	if err := k.load(ctx); err != nil {
		return err
	}
	k.mu.RLock()
	n := len(k.keys)
	k.mu.RUnlock()
	if n > 0 {
		return nil
	}
	if !autoCreate {
		return ErrNoSigningKey
	}
	_, err := k.Rotate(ctx)
	return err
}

// Rotate creates a new signing key (it signs from now on) and retires all but
// the newest two.
func (k *KeyManager) Rotate(ctx context.Context) (string, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	kid := base64.RawURLEncoding.EncodeToString(crypto.RandomBytes(12))
	der, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return "", err
	}
	enc, err := k.keyring.Encrypt(der, keyAAD(kid))
	if err != nil {
		return "", err
	}
	pub, err := json.Marshal(jose.JSONWebKey{Key: &priv.PublicKey, KeyID: kid, Algorithm: string(jose.ES256), Use: "sig"})
	if err != nil {
		return "", err
	}
	if err := k.q.InsertSigningKey(ctx, oauthdb.InsertSigningKeyParams{
		Kid: kid, Alg: string(jose.ES256), PrivateKeyEncrypted: enc, PublicJwk: pub,
	}); err != nil {
		return "", fmt.Errorf("oauth: insert key: %w", err)
	}
	if err := k.q.RetireOldSigningKeys(ctx, activeKeys); err != nil {
		return "", fmt.Errorf("oauth: retire keys: %w", err)
	}
	return kid, k.load(ctx)
}

// SigningKey returns the current key in the form fosite's signer expects.
func (k *KeyManager) SigningKey(ctx context.Context) (any, error) {
	keys, err := k.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, ErrNoSigningKey
	}
	return &josev3.JSONWebKey{Key: keys[0].priv, KeyID: keys[0].kid, Algorithm: string(josev3.ES256), Use: "sig"}, nil
}

// PublicKey returns the verification key for kid, reloading (at most every
// 10s) when it is unknown so freshly rotated keys verify on every node.
func (k *KeyManager) PublicKey(ctx context.Context, kid string) (*ecdsa.PublicKey, bool) {
	find := func(keys []signingKey) *ecdsa.PublicKey {
		for _, sk := range keys {
			if sk.kid == kid {
				return &sk.priv.PublicKey
			}
		}
		return nil
	}
	keys, err := k.snapshot(ctx)
	if err == nil {
		if pk := find(keys); pk != nil {
			return pk, true
		}
	}
	k.mu.Lock()
	retry := time.Since(k.lastMiss) > 10*time.Second
	if retry {
		k.lastMiss = time.Now()
	}
	k.mu.Unlock()
	if retry && k.load(ctx) == nil {
		k.mu.RLock()
		pk := find(k.keys)
		k.mu.RUnlock()
		return pk, pk != nil
	}
	return nil, false
}

// JWKS returns the public keys of all active signing keys.
func (k *KeyManager) JWKS(ctx context.Context) (jose.JSONWebKeySet, error) {
	keys, err := k.snapshot(ctx)
	if err != nil {
		return jose.JSONWebKeySet{}, err
	}
	set := jose.JSONWebKeySet{Keys: make([]jose.JSONWebKey, 0, len(keys))}
	for _, sk := range keys {
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: &sk.priv.PublicKey, KeyID: sk.kid, Algorithm: string(jose.ES256), Use: "sig"})
	}
	return set, nil
}
