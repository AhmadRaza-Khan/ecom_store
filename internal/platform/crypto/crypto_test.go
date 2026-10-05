package crypto

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnvelopeRoundTripAndRotation(t *testing.T) {
	old, err := ParseKeyring(GenerateKeyringSpec("k1"))
	require.NoError(t, err)
	ct, err := old.Encrypt([]byte("totp-secret"), []byte("totp:user-1"))
	require.NoError(t, err)

	pt, err := old.Decrypt(ct, []byte("totp:user-1"))
	require.NoError(t, err)
	assert.Equal(t, "totp-secret", string(pt))

	// Wrong context (row swap) fails.
	_, err = old.Decrypt(ct, []byte("totp:user-2"))
	assert.ErrorIs(t, err, ErrDecrypt)

	// Tampering fails.
	bad := append([]byte(nil), ct...)
	bad[len(bad)-1] ^= 1
	_, err = old.Decrypt(bad, []byte("totp:user-1"))
	assert.ErrorIs(t, err, ErrDecrypt)

	// After rotation the new key encrypts and the old key still decrypts.
	k1 := GenerateKeyringSpec("k1")
	rotated, err := ParseKeyring(GenerateKeyringSpec("k2") + "," + k1)
	require.NoError(t, err)
	prev, err := ParseKeyring(k1)
	require.NoError(t, err)
	ct1, err := prev.Encrypt([]byte("x"), nil)
	require.NoError(t, err)
	pt, err = rotated.Decrypt(ct1, nil)
	require.NoError(t, err)
	assert.Equal(t, "x", string(pt))
	ct2, err := rotated.Encrypt([]byte("y"), nil)
	require.NoError(t, err)
	_, err = prev.Decrypt(ct2, nil)
	assert.ErrorIs(t, err, ErrUnknownKey)

	for _, junk := range [][]byte{nil, {1}, {2, 0}, {1, 2, 'k', '1'}} {
		_, err := rotated.Decrypt(junk, nil)
		assert.Error(t, err)
	}
}

func TestParseKeyringErrors(t *testing.T) {
	for _, spec := range []string{"", "nokey", "k1:notbase64!", "k1:c2hvcnQ=", GenerateKeyringSpec("a") + "," + GenerateKeyringSpec("a")} {
		_, err := ParseKeyring(spec)
		assert.Error(t, err, spec)
	}
}

func TestTokens(t *testing.T) {
	a, b := NewToken(), NewToken()
	assert.Len(t, a, 43)
	assert.NotEqual(t, a, b)
	assert.True(t, Equal(HashToken(a), HashToken(a)))
	assert.False(t, Equal(HashToken(a), HashToken(b)))
}
