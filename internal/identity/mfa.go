package identity

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/redis/go-redis/v9"
	"rsc.io/qr"

	"github.com/ecom-platform/ecom/internal/identity/identitydb"
	"github.com/ecom-platform/ecom/internal/platform/cache"
	"github.com/ecom-platform/ecom/internal/platform/crypto"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
)

// MFA methods offered at the second-factor step.
const (
	MethodTOTP     = "totp"
	MethodWebAuthn = "webauthn"
	MethodRecovery = "recovery"
)

const (
	recoveryCodeCount    = 10
	maxChallengeAttempts = 5
	totpPeriod           = 30
)

// ---------- pending second-factor challenges ----------

type mfaChallenge struct {
	UserID           uuid.UUID `json:"user_id"`
	AMR              []string  `json:"amr"` // first-factor methods
	CurrentSessionID uuid.UUID `json:"current_session_id,omitempty"`
	Attempts         int       `json:"attempts"`
	WebAuthnSession  []byte    `json:"webauthn_session,omitempty"`
}

func challengeKey(token string) string {
	return cache.GlobalKey("mfa", fmt.Sprintf("%x", crypto.HashToken(token)))
}

func (s *Service) putChallenge(ctx context.Context, ch mfaChallenge) (string, error) {
	token := crypto.NewToken()
	raw, err := json.Marshal(ch)
	if err != nil {
		return "", err
	}
	return token, s.d.Cache.Set(ctx, challengeKey(token), raw, s.cfg.MFAChallengeTTL).Err()
}

func (s *Service) getChallenge(ctx context.Context, token string) (mfaChallenge, error) {
	var ch mfaChallenge
	raw, err := s.d.Cache.Get(ctx, challengeKey(token)).Bytes()
	if errors.Is(err, redis.Nil) {
		return ch, ErrMFAExpired
	}
	if err != nil {
		return ch, errs.Internal(err)
	}
	if err := json.Unmarshal(raw, &ch); err != nil {
		return ch, errs.Internal(err)
	}
	return ch, nil
}

func (s *Service) saveChallenge(ctx context.Context, token string, ch mfaChallenge) error {
	raw, err := json.Marshal(ch)
	if err != nil {
		return err
	}
	return s.d.Cache.Set(ctx, challengeKey(token), raw, redis.KeepTTL).Err()
}

// failChallenge counts a wrong code; the challenge dies after 5 attempts so the
// password step must be repeated (and is itself throttled).
func (s *Service) failChallenge(ctx context.Context, token string, ch mfaChallenge, c Client) error {
	ch.Attempts++
	s.recordAttempt(ctx, "", &User{ID: ch.UserID}, c, false, "bad_mfa")
	if ch.Attempts >= maxChallengeAttempts {
		_ = s.d.Cache.Del(ctx, challengeKey(token)).Err()
		return ErrMFAExpired
	}
	if err := s.saveChallenge(ctx, token, ch); err != nil {
		return errs.Internal(err)
	}
	return ErrInvalidMFA
}

func (s *Service) mfaMethods(ctx context.Context, userID uuid.UUID) ([]string, error) {
	var methods []string
	t, err := s.q.GetTOTP(ctx, userID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err == nil && t.ConfirmedAt != nil {
		methods = append(methods, MethodTOTP)
	}
	creds, err := s.q.ListWebAuthnCredentials(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(creds) > 0 {
		methods = append(methods, MethodWebAuthn)
	}
	if len(methods) > 0 {
		methods = append(methods, MethodRecovery)
	}
	return methods, nil
}

// MFAEnabled reports whether the user has any second factor (used by authz to
// enforce mandatory MFA for sensitive roles).
func (s *Service) MFAEnabled(ctx context.Context, userID uuid.UUID) (bool, error) {
	m, err := s.mfaMethods(ctx, userID)
	return len(m) > 0, err
}

// CompleteMFA finishes a login with a TOTP or recovery code.
func (s *Service) CompleteMFA(ctx context.Context, mfaToken, method, code string, c Client, current *Session) (LoginResult, error) {
	ch, err := s.getChallenge(ctx, mfaToken)
	if err != nil {
		return LoginResult{}, err
	}
	var factor string
	switch method {
	case MethodTOTP:
		ok, err := s.verifyTOTP(ctx, ch.UserID, code, true)
		if err != nil {
			return LoginResult{}, errs.Internal(err)
		}
		if !ok {
			return LoginResult{}, s.failChallenge(ctx, mfaToken, ch, c)
		}
		factor = AMROTP
	case MethodRecovery:
		ok, err := s.useRecoveryCode(ctx, ch.UserID, code)
		if err != nil {
			return LoginResult{}, errs.Internal(err)
		}
		if !ok {
			return LoginResult{}, s.failChallenge(ctx, mfaToken, ch, c)
		}
		factor = AMRRecovery
		s.audit(ctx, "auth.mfa.recovery_code_used", ch.UserID, c, nil)
	default:
		return LoginResult{}, errs.Invalid("invalid_mfa_method", "Unsupported verification method.")
	}
	return s.finishChallenge(ctx, mfaToken, ch, factor, c, current)
}

func (s *Service) finishChallenge(ctx context.Context, token string, ch mfaChallenge, factor string, c Client, current *Session) (LoginResult, error) {
	// Single use: deleting first means a concurrent second submission fails.
	n, err := s.d.Cache.Del(ctx, challengeKey(token)).Result()
	if err != nil {
		return LoginResult{}, errs.Internal(err)
	}
	if n == 0 {
		return LoginResult{}, ErrMFAExpired
	}
	u, err := s.q.GetUserByID(ctx, ch.UserID)
	if err != nil {
		return LoginResult{}, errs.Internal(err)
	}
	if u.Status != identitydb.UserStatusActive {
		return LoginResult{}, ErrInvalidCredentials
	}
	if current != nil && current.ID != ch.CurrentSessionID {
		current = nil
	}
	return s.completeLogin(ctx, u, append(ch.AMR, factor, AMRMFA), c, current)
}

// ---------- TOTP ----------

type TOTPSetup struct {
	Secret     string // base32, for manual entry
	OTPAuthURI string
	QRSVG      string
}

// BeginTOTP generates a new (unconfirmed) secret. Requires step-up.
func (s *Service) BeginTOTP(ctx context.Context, sess Session) (TOTPSetup, error) {
	if err := s.RequireRecentAuth(sess, false); err != nil {
		return TOTPSetup{}, err
	}
	u, err := s.q.GetUserByID(ctx, sess.UserID)
	if err != nil {
		return TOTPSetup{}, errs.Internal(err)
	}
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer: "ecom", AccountName: u.Email, Period: totpPeriod, Digits: otp.DigitsSix,
		Algorithm: otp.AlgorithmSHA1, SecretSize: 20,
	})
	if err != nil {
		return TOTPSetup{}, errs.Internal(err)
	}
	enc, err := s.d.Keyring.Encrypt([]byte(key.Secret()), totpAAD(u.ID))
	if err != nil {
		return TOTPSetup{}, errs.Internal(err)
	}
	if err := s.q.UpsertTOTP(ctx, identitydb.UpsertTOTPParams{UserID: u.ID, SecretEncrypted: enc}); err != nil {
		return TOTPSetup{}, errs.Internal(err)
	}
	svg, err := qrSVG(key.URL())
	if err != nil {
		return TOTPSetup{}, errs.Internal(err)
	}
	return TOTPSetup{Secret: key.Secret(), OTPAuthURI: key.URL(), QRSVG: svg}, nil
}

// ConfirmTOTP activates the secret after the user proves their app works. It
// returns fresh recovery codes if the user had none (shown once).
func (s *Service) ConfirmTOTP(ctx context.Context, sess Session, code string, c Client) ([]string, error) {
	t, err := s.q.GetTOTP(ctx, sess.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errs.Invalid("totp_not_started", "Start two-step setup first.")
	}
	if err != nil {
		return nil, errs.Internal(err)
	}
	if t.ConfirmedAt != nil {
		return nil, errs.Conflict("totp_already_enabled", "Authenticator app is already set up.")
	}
	ok, err := s.verifyTOTP(ctx, sess.UserID, code, false)
	if err != nil {
		return nil, errs.Internal(err)
	}
	if !ok {
		return nil, ErrInvalidMFA
	}
	if err := s.q.ConfirmTOTP(ctx, sess.UserID); err != nil {
		return nil, errs.Internal(err)
	}
	codes, err := s.ensureRecoveryCodes(ctx, sess.UserID)
	if err != nil {
		return nil, err
	}
	s.mfaChanged(ctx, sess.UserID, "auth.mfa.totp_enabled", "totp_added", c)
	return codes, nil
}

// DisableTOTP requires a recent login that itself used a second factor.
func (s *Service) DisableTOTP(ctx context.Context, sess Session, c Client) error {
	if err := s.RequireRecentAuth(sess, true); err != nil {
		return err
	}
	if err := s.q.DeleteTOTP(ctx, sess.UserID); err != nil {
		return errs.Internal(err)
	}
	if err := s.dropRecoveryCodesIfNoMFA(ctx, sess.UserID); err != nil {
		return err
	}
	s.mfaChanged(ctx, sess.UserID, "auth.mfa.totp_disabled", "totp_removed", c)
	return nil
}

func totpAAD(userID uuid.UUID) []byte { return []byte("totp:" + userID.String()) }

// verifyTOTP checks code against the current step ±1. With requireConfirmed it
// only accepts an active secret, and each step is usable once (replay-proof).
func (s *Service) verifyTOTP(ctx context.Context, userID uuid.UUID, code string, requireConfirmed bool) (bool, error) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != 6 {
		return false, nil
	}
	t, err := s.q.GetTOTP(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if requireConfirmed && t.ConfirmedAt == nil {
		return false, nil
	}
	secret, err := s.d.Keyring.Decrypt(t.SecretEncrypted, totpAAD(userID))
	if err != nil {
		return false, err
	}
	now := s.d.Clock.Now()
	current := now.Unix() / totpPeriod
	for _, step := range []int64{current, current - 1, current + 1} {
		want, err := totp.GenerateCodeCustom(string(secret), time.Unix(step*totpPeriod, 0), totp.ValidateOpts{
			Period: totpPeriod, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
		})
		if err != nil {
			return false, err
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) != 1 {
			continue
		}
		if step <= t.LastUsedStep {
			return false, nil // replay of an already used (or older) code
		}
		_, err = s.q.UseTOTPStep(ctx, identitydb.UseTOTPStepParams{UserID: userID, LastUsedStep: step})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil // lost a race with a concurrent use of the same code
		}
		return err == nil, err
	}
	return false, nil
}

// qrSVG renders a QR code as a compact SVG (no inline script; CSP-safe).
func qrSVG(text string) (string, error) {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return "", err
	}
	const quiet = 4
	n := code.Size + 2*quiet
	var b bytes.Buffer
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges" role="img" aria-label="QR code"><rect width="100%%" height="100%%" fill="#fff"/><path fill="#000" d="`, n, n)
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if code.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+quiet, y+quiet)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String(), nil
}

// ---------- recovery codes ----------

var recoveryEncoding = base32.NewEncoding("abcdefghijkmnpqrstuvwxyz23456789").WithPadding(base32.NoPadding)

func newRecoveryCode() string {
	raw := recoveryEncoding.EncodeToString(crypto.RandomBytes(7))[:10] // 50 bits
	return raw[:5] + "-" + raw[5:]
}

func normalizeRecoveryCode(c string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(c)), "-", "")
}

// RegenerateRecoveryCodes replaces all codes. Requires step-up with MFA.
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, sess Session, c Client) ([]string, error) {
	if err := s.RequireRecentAuth(sess, true); err != nil {
		return nil, err
	}
	codes, err := s.replaceRecoveryCodes(ctx, sess.UserID)
	if err != nil {
		return nil, err
	}
	s.mfaChanged(ctx, sess.UserID, "auth.mfa.recovery_codes_regenerated", "recovery_regenerated", c)
	return codes, nil
}

func (s *Service) RecoveryCodesRemaining(ctx context.Context, userID uuid.UUID) (int, error) {
	codes, err := s.q.ListUnusedRecoveryCodes(ctx, userID)
	return len(codes), err
}

func (s *Service) ensureRecoveryCodes(ctx context.Context, userID uuid.UUID) ([]string, error) {
	existing, err := s.q.ListUnusedRecoveryCodes(ctx, userID)
	if err != nil {
		return nil, errs.Internal(err)
	}
	if len(existing) > 0 {
		return nil, nil
	}
	return s.replaceRecoveryCodes(ctx, userID)
}

func (s *Service) replaceRecoveryCodes(ctx context.Context, userID uuid.UUID) ([]string, error) {
	codes := make([]string, recoveryCodeCount)
	hashes := make([]string, recoveryCodeCount)
	for i := range codes {
		codes[i] = newRecoveryCode()
		hashes[i] = s.rcHasher.Hash(normalizeRecoveryCode(codes[i]))
	}
	err := s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := q.DeleteRecoveryCodes(ctx, userID); err != nil {
			return err
		}
		for _, h := range hashes {
			if err := q.CreateRecoveryCode(ctx, identitydb.CreateRecoveryCodeParams{ID: ids.New(), UserID: userID, CodeHash: h}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, errs.Internal(err)
	}
	return codes, nil
}

func (s *Service) useRecoveryCode(ctx context.Context, userID uuid.UUID, code string) (bool, error) {
	norm := normalizeRecoveryCode(code)
	if len(norm) != 10 {
		return false, nil
	}
	codes, err := s.q.ListUnusedRecoveryCodes(ctx, userID)
	if err != nil {
		return false, err
	}
	for _, rc := range codes {
		ok, _, err := s.rcHasher.Verify(norm, rc.CodeHash)
		if err != nil {
			return false, err
		}
		if ok {
			_, err := s.q.UseRecoveryCode(ctx, rc.ID)
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil // used concurrently
			}
			return err == nil, err
		}
	}
	return false, nil
}

func (s *Service) dropRecoveryCodesIfNoMFA(ctx context.Context, userID uuid.UUID) error {
	m, err := s.mfaMethods(ctx, userID)
	if err != nil {
		return errs.Internal(err)
	}
	if len(m) == 0 {
		if err := s.q.DeleteRecoveryCodes(ctx, userID); err != nil {
			return errs.Internal(err)
		}
	}
	return nil
}

// mfaChanged audits and emails the user about any second-factor change.
func (s *Service) mfaChanged(ctx context.Context, userID uuid.UUID, action, changeKey string, c Client) {
	s.audit(ctx, action, userID, c, nil)
	u, err := s.q.GetUserByID(ctx, userID)
	if err != nil {
		return
	}
	if err := s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		return s.enqueueEmail(ctx, tx, u, EmailMFAChanged, "", map[string]string{"change_key": "mfa_change." + changeKey})
	}); err != nil {
		s.d.Log.WarnContext(ctx, "mfa change email failed", "error", err)
	}
}

// ChallengeMethods returns the second-factor methods offered for a pending login.
func (s *Service) ChallengeMethods(ctx context.Context, mfaToken string) ([]string, error) {
	ch, err := s.getChallenge(ctx, mfaToken)
	if err != nil {
		return nil, err
	}
	return s.mfaMethods(ctx, ch.UserID)
}

// TOTPEnabled reports whether the user has a confirmed authenticator app.
func (s *Service) TOTPEnabled(ctx context.Context, userID uuid.UUID) (bool, error) {
	t, err := s.q.GetTOTP(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil && t.ConfirmedAt != nil, err
}
