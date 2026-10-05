// Package crypto provides secret tokens and envelope encryption for data at rest
// (TOTP secrets, OAuth signing keys, later gateway/courier credentials).
//
// Envelope format (v1):
//
//	0x01 | len(kid) | kid | wrapped DEK (nonce|ct, 12+32+16 bytes) | nonce (12) | ciphertext+tag
//
// Each Encrypt call generates a fresh 256-bit data key (DEK), encrypts the
// plaintext with it (AES-256-GCM), and wraps the DEK with the current master key
// (KEK). Swapping the local keyring for a KMS only changes how DEKs are wrapped.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrDecrypt    = errors.New("crypto: decryption failed")
	ErrUnknownKey = errors.New("crypto: unknown key id")
)

const (
	envelopeV1 = 0x01
	keyLen     = 32
	nonceLen   = 12
	wrappedLen = nonceLen + keyLen + 16
)

// RandomBytes returns n bytes from crypto/rand.
func RandomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto: rand failed: " + err.Error()) // unrecoverable: the OS RNG is broken
	}
	return b
}

// NewToken returns a 256-bit random token, base64url encoded (43 chars).
func NewToken() string {
	return base64.RawURLEncoding.EncodeToString(RandomBytes(32))
}

// HashToken returns SHA-256(token). Only hashes of tokens are ever stored.
func HashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// Equal compares secrets in constant time.
func Equal(a, b []byte) bool { return subtle.ConstantTimeCompare(a, b) == 1 }

// Keyring encrypts and decrypts with envelope encryption. aad binds a ciphertext
// to its context (e.g. "totp:"+userID) so it cannot be swapped between rows.
type Keyring interface {
	Encrypt(plaintext, aad []byte) ([]byte, error)
	Decrypt(ciphertext, aad []byte) ([]byte, error)
}

// LocalKeyring wraps data keys with master keys held in process memory, loaded
// from the secret manager. The first key encrypts; all keys decrypt (rotation).
type LocalKeyring struct {
	current string
	keys    map[string]cipher.AEAD
}

// ParseKeyring parses "kid1:base64key,kid2:base64key" (32-byte keys). The first
// entry is the current encryption key.
func ParseKeyring(spec string) (*LocalKeyring, error) {
	kr := &LocalKeyring{keys: map[string]cipher.AEAD{}}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kid, b64, ok := strings.Cut(part, ":")
		if !ok || kid == "" || len(kid) > 32 {
			return nil, fmt.Errorf("crypto: keyring entry must be kid:base64key")
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) != keyLen {
			return nil, fmt.Errorf("crypto: key %q must be 32 bytes, base64 encoded", kid)
		}
		aead, err := newAEAD(raw)
		if err != nil {
			return nil, err
		}
		if _, dup := kr.keys[kid]; dup {
			return nil, fmt.Errorf("crypto: duplicate key id %q", kid)
		}
		kr.keys[kid] = aead
		if kr.current == "" {
			kr.current = kid
		}
	}
	if kr.current == "" {
		return nil, errors.New("crypto: keyring is empty")
	}
	return kr, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (k *LocalKeyring) Encrypt(plaintext, aad []byte) ([]byte, error) {
	dek := RandomBytes(keyLen)
	kek := k.keys[k.current]
	wrapNonce := RandomBytes(nonceLen)
	wrapped := kek.Seal(wrapNonce, wrapNonce, dek, []byte(k.current))

	data, err := newAEAD(dek)
	if err != nil {
		return nil, err
	}
	nonce := RandomBytes(nonceLen)
	out := make([]byte, 0, 2+len(k.current)+wrappedLen+nonceLen+len(plaintext)+16)
	out = append(out, envelopeV1, byte(len(k.current))) //nolint:gosec // G115: kid length is validated <= 32 in ParseKeyring
	out = append(out, k.current...)
	out = append(out, wrapped...)
	out = append(out, nonce...)
	return data.Seal(out, nonce, plaintext, aad), nil
}

func (k *LocalKeyring) Decrypt(ct, aad []byte) ([]byte, error) {
	if len(ct) < 2 || ct[0] != envelopeV1 {
		return nil, ErrDecrypt
	}
	kidLen := int(ct[1])
	if len(ct) < 2+kidLen+wrappedLen+nonceLen+16 {
		return nil, ErrDecrypt
	}
	kid := string(ct[2 : 2+kidLen])
	kek, ok := k.keys[kid]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownKey, kid)
	}
	rest := ct[2+kidLen:]
	wrapped, rest := rest[:wrappedLen], rest[wrappedLen:]
	dek, err := kek.Open(nil, wrapped[:nonceLen], wrapped[nonceLen:], []byte(kid))
	if err != nil {
		return nil, ErrDecrypt
	}
	data, err := newAEAD(dek)
	if err != nil {
		return nil, err
	}
	pt, err := data.Open(nil, rest[:nonceLen], rest[nonceLen:], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}

// GenerateKeyringSpec returns a fresh single-key keyring spec, for local setup.
func GenerateKeyringSpec(kid string) string {
	return kid + ":" + base64.StdEncoding.EncodeToString(RandomBytes(keyLen))
}
