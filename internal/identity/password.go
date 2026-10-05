package identity

import (
	"bufio"
	"context"
	"crypto/sha1" //nolint:gosec // required by the HIBP k-anonymity API; not used for security
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ccojocar/zxcvbn-go"
	"golang.org/x/crypto/argon2"

	"github.com/ecom-platform/ecom/internal/platform/crypto"
	"github.com/ecom-platform/ecom/internal/platform/errs"
)

// Argon2Params are argon2id cost parameters. Production: m=64MiB, t=3, p=2
// (~150ms on prod hardware; re-benchmark when hardware changes).
type Argon2Params struct {
	MemoryKiB   uint32 `env:"ARGON2_MEMORY_KIB" envDefault:"65536"`
	Iterations  uint32 `env:"ARGON2_ITERATIONS" envDefault:"3"`
	Parallelism uint8  `env:"ARGON2_PARALLELISM" envDefault:"2"`
}

// FastArgon2 is for tests only.
var FastArgon2 = Argon2Params{MemoryKiB: 1024, Iterations: 1, Parallelism: 1}

const (
	saltLen = 16
	hashLen = 32
)

var errMalformedHash = errors.New("identity: malformed password hash")

// Hasher produces and verifies PHC-format argon2id hashes:
// $argon2id$v=19$m=65536,t=3,p=2$<salt>$<hash>
type Hasher struct {
	p     Argon2Params
	dummy string // verified against when a user does not exist (uniform timing)
}

func NewHasher(p Argon2Params) *Hasher {
	h := &Hasher{p: p}
	h.dummy = h.Hash(crypto.NewToken())
	return h
}

func (h *Hasher) Hash(secret string) string {
	salt := crypto.RandomBytes(saltLen)
	key := argon2.IDKey([]byte(secret), salt, h.p.Iterations, h.p.MemoryKiB, h.p.Parallelism, hashLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, h.p.MemoryKiB, h.p.Iterations, h.p.Parallelism, b64.EncodeToString(salt), b64.EncodeToString(key))
}

// Verify checks secret against an encoded hash in constant time. needsRehash is
// true when the hash was made with different parameters (rehash on login).
func (h *Hasher) Verify(secret, encoded string) (ok, needsRehash bool, err error) {
	p, salt, key, err := decodePHC(encoded)
	if err != nil {
		return false, false, err
	}
	keyLen := uint32(len(key)) //nolint:gosec // G115: bounded to 1024 in decodePHC
	got := argon2.IDKey([]byte(secret), salt, p.Iterations, p.MemoryKiB, p.Parallelism, keyLen)
	ok = subtle.ConstantTimeCompare(got, key) == 1
	return ok, ok && p != h.p, nil
}

// VerifyDummy burns the same time as a real verification, for unknown users.
func (h *Hasher) VerifyDummy(secret string) {
	_, _, _ = h.Verify(secret, h.dummy)
}

func decodePHC(s string) (Argon2Params, []byte, []byte, error) {
	parts := strings.Split(s, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return Argon2Params{}, nil, nil, errMalformedHash
	}
	var p Argon2Params
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.MemoryKiB, &p.Iterations, &p.Parallelism); err != nil {
		return Argon2Params{}, nil, nil, errMalformedHash
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return Argon2Params{}, nil, nil, errMalformedHash
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(key) == 0 || len(key) > 1024 {
		return Argon2Params{}, nil, nil, errMalformedHash
	}
	return p, salt, key, nil
}

// BreachChecker reports whether a password appears in known breaches.
type BreachChecker interface {
	Breached(ctx context.Context, password string) (bool, error)
}

// HIBP queries Have I Been Pwned with k-anonymity: only the first 5 hex chars of
// the SHA-1 leave the server, and responses are padded.
type HIBP struct {
	Client  *http.Client
	BaseURL string
}

func NewHIBP() *HIBP {
	return &HIBP{Client: &http.Client{Timeout: 2 * time.Second}, BaseURL: "https://api.pwnedpasswords.com"}
}

func (h *HIBP) Breached(ctx context.Context, password string) (bool, error) {
	sum := sha1.Sum([]byte(password)) //nolint:gosec // see import
	digest := strings.ToUpper(hex.EncodeToString(sum[:]))
	prefix, suffix := digest[:5], digest[5:]
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.BaseURL+"/range/"+prefix, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Add-Padding", "true")
	req.Header.Set("User-Agent", "ecom-platform")
	resp, err := h.Client.Do(req)
	if err != nil {
		return false, fmt.Errorf("hibp: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("hibp: status %d", resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		hashSuffix, count, ok := strings.Cut(strings.TrimSpace(sc.Text()), ":")
		if ok && hashSuffix == suffix && count != "0" { // padding entries have count 0
			return true, nil
		}
	}
	return false, sc.Err()
}

// PasswordPolicy enforces specs 01 §2: min 10 chars, zxcvbn score >= 3, not in
// a known breach (fail-open with logging if the breach API is unavailable).
type PasswordPolicy struct {
	Breaches BreachChecker // nil disables the breach check
	Log      *slog.Logger
}

const (
	minPasswordLen = 10
	maxPasswordLen = 256 // bounds hashing cost of hostile input
	minZxcvbnScore = 3
)

// Check validates a new password. userInputs (email, name) lower the score of
// passwords derived from them.
func (p *PasswordPolicy) Check(ctx context.Context, password string, userInputs ...string) error {
	field := func(code, msg string) error {
		return errs.Invalid("password_rejected", msg, errs.FieldError{Field: "password", Code: code, Message: msg})
	}
	n := utf8.RuneCountInString(password)
	if n < minPasswordLen {
		return field("too_short", fmt.Sprintf("Password must be at least %d characters.", minPasswordLen))
	}
	if n > maxPasswordLen {
		return field("too_long", fmt.Sprintf("Password must be at most %d characters.", maxPasswordLen))
	}
	if zxcvbn.PasswordStrength(password, expandInputs(userInputs)).Score < minZxcvbnScore {
		return field("too_weak", "Password is too easy to guess. Try a longer phrase or add unrelated words.")
	}
	if p.Breaches != nil {
		breached, err := p.Breaches.Breached(ctx, password)
		if err != nil {
			p.Log.WarnContext(ctx, "breached-password check unavailable; allowing password", slog.Any("error", err))
		} else if breached {
			return field("breached", "This password has appeared in a data breach. Please choose a different one.")
		}
	}
	return nil
}

// expandInputs splits user inputs into the tokens zxcvbn can match: zxcvbn only
// matches whole dictionary entries, so "ahmad.k@shop.qa" must also contribute
// "ahmad.k", "ahmad", "k", "shop" and "qa".
func expandInputs(inputs []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		if len(s) >= 2 && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, in := range inputs {
		add(in)
		if local, _, ok := strings.Cut(in, "@"); ok {
			add(local)
		}
		for _, tok := range strings.FieldsFunc(in, func(r rune) bool { return !isWordRune(r) }) {
			add(tok)
		}
	}
	return out
}

func isWordRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r > 127
}
