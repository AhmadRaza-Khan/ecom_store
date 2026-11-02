package identity

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/platform/clock"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/testutil/pgtest"
	"github.com/sooquna/sooquna/internal/testutil/valkeytest"
)

const goodPassword = "velvet-otter-sings-at-dawn"

type fakeRevoker struct {
	sessions []uuid.UUID
	users    []uuid.UUID
}

func (f *fakeRevoker) RevokeSessionTokens(_ context.Context, ids ...uuid.UUID) error {
	f.sessions = append(f.sessions, ids...)
	return nil
}
func (f *fakeRevoker) RevokeUserTokens(_ context.Context, id uuid.UUID) error {
	f.users = append(f.users, id)
	return nil
}

type env struct {
	svc     *Service
	owner   *pgx.Conn
	clock   *clock.Fake
	audit   *audit.Memory
	revoker *fakeRevoker
	client  Client
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	tdb := pgtest.New(t)
	pool, err := db.Connect(ctx, tdb.PlatformURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	owner, err := pgx.Connect(ctx, tdb.OwnerURL)
	require.NoError(t, err)
	t.Cleanup(func() { owner.Close(ctx) })

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	jc, err := jobs.NewInsertClient(pool, log)
	require.NoError(t, err)
	kr, err := crypto.ParseKeyring(crypto.GenerateKeyringSpec("test"))
	require.NoError(t, err)
	fc := clock.NewFake(time.Now())
	mem := &audit.Memory{}
	svc, err := New(Config{
		AccountsURL: "https://accounts.sooquna.test", Argon2: FastArgon2,
		WebAuthnRPID: "sooquna.test", WebAuthnOrigins: []string{"https://accounts.sooquna.test"},
	}, Deps{
		DB: db.NewPlatformDB(pool), Cache: valkeytest.New(t), Jobs: jc, Audit: mem, Keyring: kr,
		Breaches: fakeBreaches{}, Clock: fc, Log: log,
	})
	require.NoError(t, err)
	rev := &fakeRevoker{}
	svc.SetTokenRevoker(rev)
	return &env{svc: svc, owner: owner, clock: fc, audit: mem, revoker: rev,
		client: Client{IP: netip.MustParseAddr("203.0.113.7"), UserAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) Chrome/130.0", DeviceID: "dev-1"}}
}

func (e *env) signup(t *testing.T, email string) LoginResult {
	t.Helper()
	res, err := e.svc.Signup(context.Background(), SignupInput{Email: email, Password: goodPassword, Name: "Test User"}, e.client)
	require.NoError(t, err)
	return res
}

// lastEmail returns the most recent queued email of a template to an address.
func (e *env) lastEmail(t *testing.T, template, to string) (SendEmailArgs, bool) {
	t.Helper()
	var raw []byte
	err := e.owner.QueryRow(context.Background(), `
		SELECT args FROM river_job WHERE kind = 'identity.send_email'
		  AND args->>'template' = $1 AND args->>'to' = $2 ORDER BY id DESC LIMIT 1`, template, to).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return SendEmailArgs{}, false
	}
	require.NoError(t, err)
	var a SendEmailArgs
	require.NoError(t, json.Unmarshal(raw, &a))
	return a, true
}

func linkParam(t *testing.T, a SendEmailArgs, param string) string {
	t.Helper()
	u, err := url.Parse(a.Vars["link"])
	require.NoError(t, err)
	v := u.Query().Get(param)
	require.NotEmpty(t, v, "link %q has no %s", a.Vars["link"], param)
	return v
}

func codeOf(err error) string {
	var e *errs.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestSignupAndVerifyEmail(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	res := e.signup(t, "Owner@Example.com")
	assert.Equal(t, "owner@example.com", res.User.Email)
	assert.Nil(t, res.User.EmailVerifiedAt)
	assert.NotEmpty(t, res.Token)
	assert.Equal(t, []string{AMRPassword}, res.Session.Amr)

	_, err := e.svc.Signup(ctx, SignupInput{Email: "owner@example.com", Password: goodPassword}, e.client)
	assert.Equal(t, "email_taken", codeOf(err))
	_, err = e.svc.Signup(ctx, SignupInput{Email: "x@example.com", Password: "password123"}, e.client)
	assert.Equal(t, "password_rejected", codeOf(err))
	_, err = e.svc.Signup(ctx, SignupInput{Email: "not-an-email", Password: goodPassword}, e.client)
	assert.Equal(t, "invalid_email", codeOf(err))

	mail, ok := e.lastEmail(t, EmailVerify, "owner@example.com")
	require.True(t, ok, "verification email queued")
	token := linkParam(t, mail, "token")
	uid, err := e.svc.VerifyEmail(ctx, token, e.client)
	require.NoError(t, err)
	assert.Equal(t, res.User.ID, uid)
	u, err := e.svc.UserByID(ctx, uid)
	require.NoError(t, err)
	assert.NotNil(t, u.EmailVerifiedAt)

	_, err = e.svc.VerifyEmail(ctx, token, e.client)
	assert.Equal(t, "invalid_or_expired_token", codeOf(err), "tokens are single use")
	assert.True(t, e.audit.Has("auth.signup"))
	assert.True(t, e.audit.Has("auth.email.verified"))
}

func TestLoginAndThrottling(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.signup(t, "a@example.com")

	res, err := e.svc.LoginPassword(ctx, "A@example.com", goodPassword, e.client, nil)
	require.NoError(t, err)
	assert.False(t, res.MFARequired())
	assert.NotEmpty(t, res.Token)

	sess, u, err := e.svc.SessionByToken(ctx, res.Token, e.client)
	require.NoError(t, err)
	assert.Equal(t, res.Session.ID, sess.ID)
	assert.Equal(t, "a@example.com", u.Email)

	// Unknown email and wrong password give the same error.
	_, err = e.svc.LoginPassword(ctx, "nobody@example.com", goodPassword, e.client, nil)
	assert.Equal(t, "invalid_credentials", codeOf(err))

	other := e.client
	other.IP = netip.MustParseAddr("198.51.100.1")
	for i := 1; i <= 4; i++ {
		_, err = e.svc.LoginPassword(ctx, "a@example.com", "wrong-password-x", other, nil)
		assert.Equal(t, "invalid_credentials", codeOf(err), "attempt %d", i)
	}
	assert.True(t, e.svc.CaptchaRequired(ctx, other.IP), "captcha after 3 failures from an IP")
	assert.False(t, e.svc.CaptchaRequired(ctx, netip.MustParseAddr("192.0.2.200")))

	_, err = e.svc.LoginPassword(ctx, "a@example.com", "wrong-password-x", other, nil)
	var ee *errs.Error
	require.ErrorAs(t, err, &ee)
	assert.Equal(t, "login_throttled", ee.Code, "5th failure imposes a delay")
	assert.Equal(t, time.Second, ee.RetryAfter)

	// Even the correct password waits out the delay (never a permanent lock).
	_, err = e.svc.LoginPassword(ctx, "a@example.com", goodPassword, other, nil)
	assert.Equal(t, "login_throttled", codeOf(err))
	// A different IP is not affected.
	_, err = e.svc.LoginPassword(ctx, "a@example.com", goodPassword, e.client, nil)
	assert.NoError(t, err)

	time.Sleep(1100 * time.Millisecond)
	_, err = e.svc.LoginPassword(ctx, "a@example.com", goodPassword, other, nil)
	require.NoError(t, err)

	var n int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM login_attempts WHERE email = 'a@example.com' AND NOT success`).Scan(&n))
	assert.Equal(t, 5, n)
}

func TestDelayAfter(t *testing.T) {
	assert.Zero(t, DelayAfter(4))
	assert.Equal(t, time.Second, DelayAfter(5))
	assert.Equal(t, 2*time.Second, DelayAfter(6))
	assert.Equal(t, 512*time.Second, DelayAfter(14))
	assert.Equal(t, 15*time.Minute, DelayAfter(15))
	assert.Equal(t, 15*time.Minute, DelayAfter(1000))
}

func TestPasswordReset(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	s := e.signup(t, "r@example.com")
	other, err := e.svc.LoginPassword(ctx, "r@example.com", goodPassword, e.client, nil)
	require.NoError(t, err)

	require.NoError(t, e.svc.RequestPasswordReset(ctx, "nobody@example.com", e.client), "unknown email: silent success")
	_, ok := e.lastEmail(t, EmailResetPassword, "nobody@example.com")
	assert.False(t, ok)

	require.NoError(t, e.svc.RequestPasswordReset(ctx, "R@example.com", e.client))
	mail, ok := e.lastEmail(t, EmailResetPassword, "r@example.com")
	require.True(t, ok)
	token := linkParam(t, mail, "token")

	// A rejected password does not burn the link.
	err = e.svc.ResetPassword(ctx, token, "password123", e.client)
	assert.Equal(t, "password_rejected", codeOf(err))
	const newPassword = "copper-lantern-river-north"
	require.NoError(t, e.svc.ResetPassword(ctx, token, newPassword, e.client))
	assert.Equal(t, "invalid_or_expired_token", codeOf(e.svc.ResetPassword(ctx, token, newPassword, e.client)))

	// Every session is signed out and every refresh token revoked.
	for _, tok := range []string{s.Token, other.Token} {
		_, _, err := e.svc.SessionByToken(ctx, tok, e.client)
		assert.Equal(t, "session_not_found", codeOf(err))
	}
	assert.Contains(t, e.revoker.users, s.User.ID)
	_, ok = e.lastEmail(t, EmailPasswordChanged, "r@example.com")
	assert.True(t, ok, "user notified")

	_, err = e.svc.LoginPassword(ctx, "r@example.com", goodPassword, e.client, nil)
	assert.Equal(t, "invalid_credentials", codeOf(err))
	_, err = e.svc.LoginPassword(ctx, "r@example.com", newPassword, e.client, nil)
	assert.NoError(t, err)
}

// currentTOTP returns the code for the fake clock's time.
func currentTOTP(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	code, err := totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	require.NoError(t, err)
	return code
}

func TestTOTPAndRecoveryCodes(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	s := e.signup(t, "m@example.com")

	setup, err := e.svc.BeginTOTP(ctx, s.Session)
	require.NoError(t, err)
	assert.Contains(t, setup.OTPAuthURI, "otpauth://totp/Sooquna:m@example.com")
	assert.True(t, strings.HasPrefix(setup.QRSVG, "<svg"))

	_, err = e.svc.ConfirmTOTP(ctx, s.Session, "000000", e.client)
	assert.Equal(t, "invalid_mfa_code", codeOf(err))
	codes, err := e.svc.ConfirmTOTP(ctx, s.Session, currentTOTP(t, setup.Secret, e.clock.Now()), e.client)
	require.NoError(t, err)
	require.Len(t, codes, 10)
	assert.Regexp(t, `^[a-z2-9]{5}-[a-z2-9]{5}$`, codes[0])
	_, ok := e.lastEmail(t, EmailMFAChanged, "m@example.com")
	assert.True(t, ok)

	// Password alone is no longer enough.
	res, err := e.svc.LoginPassword(ctx, "m@example.com", goodPassword, e.client, nil)
	require.NoError(t, err)
	require.True(t, res.MFARequired())
	assert.Equal(t, []string{MethodTOTP, MethodRecovery}, res.MFAMethods)
	assert.Empty(t, res.Token)

	// The code used at confirmation cannot be replayed; the next step works.
	_, err = e.svc.CompleteMFA(ctx, res.MFAToken, MethodTOTP, currentTOTP(t, setup.Secret, e.clock.Now()), e.client, nil)
	assert.Equal(t, "invalid_mfa_code", codeOf(err), "replayed TOTP code rejected")
	e.clock.Advance(30 * time.Second)
	done, err := e.svc.CompleteMFA(ctx, res.MFAToken, MethodTOTP, currentTOTP(t, setup.Secret, e.clock.Now()), e.client, nil)
	require.NoError(t, err)
	assert.NotEmpty(t, done.Token)
	assert.Equal(t, []string{AMRPassword, AMROTP, AMRMFA}, done.Session.Amr)
	assert.NotNil(t, done.Session.MfaAt)
	_, err = e.svc.CompleteMFA(ctx, res.MFAToken, MethodTOTP, "123456", e.client, nil)
	assert.Equal(t, "mfa_challenge_expired", codeOf(err), "challenge is single use")

	// Recovery code: works once.
	res, err = e.svc.LoginPassword(ctx, "m@example.com", goodPassword, e.client, nil)
	require.NoError(t, err)
	done, err = e.svc.CompleteMFA(ctx, res.MFAToken, MethodRecovery, strings.ToUpper(codes[3]), e.client, nil)
	require.NoError(t, err)
	assert.Contains(t, done.Session.Amr, AMRRecovery)
	left, err := e.svc.RecoveryCodesRemaining(ctx, s.User.ID)
	require.NoError(t, err)
	assert.Equal(t, 9, left)
	res, err = e.svc.LoginPassword(ctx, "m@example.com", goodPassword, e.client, nil)
	require.NoError(t, err)
	_, err = e.svc.CompleteMFA(ctx, res.MFAToken, MethodRecovery, codes[3], e.client, nil)
	assert.Equal(t, "invalid_mfa_code", codeOf(err))

	// Five wrong codes kill the challenge (fresh challenge, so the count starts at 0).
	res, err = e.svc.LoginPassword(ctx, "m@example.com", goodPassword, e.client, nil)
	require.NoError(t, err)
	for range 4 {
		_, err = e.svc.CompleteMFA(ctx, res.MFAToken, MethodTOTP, "000000", e.client, nil)
		assert.Equal(t, "invalid_mfa_code", codeOf(err))
	}
	_, err = e.svc.CompleteMFA(ctx, res.MFAToken, MethodTOTP, "000000", e.client, nil)
	assert.Equal(t, "mfa_challenge_expired", codeOf(err))
}

func TestStepUp(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	s := e.signup(t, "step@example.com")
	require.NoError(t, e.svc.RequireRecentAuth(s.Session, false))
	assert.Equal(t, "step_up_required", codeOf(e.svc.RequireRecentAuth(s.Session, true)), "no MFA in amr")

	e.clock.Advance(6 * time.Minute)
	assert.Equal(t, "step_up_required", codeOf(e.svc.RequireRecentAuth(s.Session, false)))
	_, err := e.svc.BeginTOTP(ctx, s.Session)
	assert.Equal(t, "step_up_required", codeOf(err))

	// Re-entering the password on the same session refreshes auth_time without a new session.
	res, err := e.svc.LoginPassword(ctx, "step@example.com", goodPassword, e.client, &s.Session)
	require.NoError(t, err)
	assert.Equal(t, s.Session.ID, res.Session.ID)
	assert.Empty(t, res.Token, "existing cookie stays valid")
	e.clock.Set(res.Session.AuthTime)
	assert.NoError(t, e.svc.RequireRecentAuth(res.Session, false))
}

func TestSessionsAndEmailChange(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	s := e.signup(t, "old@example.com")
	second, err := e.svc.LoginPassword(ctx, "old@example.com", goodPassword, e.client, nil)
	require.NoError(t, err)

	list, err := e.svc.ListSessions(ctx, s.User.ID)
	require.NoError(t, err)
	assert.Len(t, list, 2)
	require.NoError(t, e.svc.RevokeOtherSessions(ctx, s.User.ID, s.Session.ID, "user", e.client))
	_, _, err = e.svc.SessionByToken(ctx, second.Token, e.client)
	assert.Equal(t, "session_not_found", codeOf(err))
	assert.Contains(t, e.revoker.sessions, second.Session.ID)

	require.NoError(t, e.svc.RequestEmailChange(ctx, s.Session, "new@example.com", e.client))
	confirm, ok := e.lastEmail(t, EmailChangeConfirm, "new@example.com")
	require.True(t, ok, "confirmation goes to the new address")
	require.NoError(t, e.svc.ConfirmEmailChange(ctx, linkParam(t, confirm, "change"), e.client))
	u, err := e.svc.UserByID(ctx, s.User.ID)
	require.NoError(t, err)
	assert.Equal(t, "new@example.com", u.Email)

	notice, ok := e.lastEmail(t, EmailChangeNotice, "old@example.com")
	require.True(t, ok, "old address gets a revert link")
	require.NoError(t, e.svc.RevertEmailChange(ctx, linkParam(t, notice, "revert"), e.client))
	u, err = e.svc.UserByID(ctx, s.User.ID)
	require.NoError(t, err)
	assert.Equal(t, "old@example.com", u.Email)
	_, _, err = e.svc.SessionByToken(ctx, s.Token, e.client)
	assert.Equal(t, "session_not_found", codeOf(err), "revert signs out everywhere")
}

func TestPasskeyAndSecurityKey(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	s := e.signup(t, "pk@example.com")
	rp := virtualwebauthn.RelyingParty{Name: "Sooquna", ID: "sooquna.test", Origin: "https://accounts.sooquna.test"}

	register := func(passkey bool, auth virtualwebauthn.Authenticator, cred virtualwebauthn.Credential) []string {
		t.Helper()
		opts, ceremony, err := e.svc.BeginWebAuthnRegistration(ctx, s.Session, passkey)
		require.NoError(t, err)
		raw, err := json.Marshal(opts)
		require.NoError(t, err)
		attOpts, err := virtualwebauthn.ParseAttestationOptions(string(raw))
		require.NoError(t, err)
		resp := virtualwebauthn.CreateAttestationResponse(rp, auth, cred, *attOpts)
		codes, err := e.svc.FinishWebAuthnRegistration(ctx, s.Session, ceremony, "", strings.NewReader(resp), e.client)
		require.NoError(t, err)
		return codes
	}

	// Passkey: discoverable + user verified.
	pkAuth := virtualwebauthn.NewAuthenticatorWithOptions(virtualwebauthn.AuthenticatorOptions{UserHandle: s.User.ID[:]})
	pkCred := virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)
	pkAuth.AddCredential(pkCred)
	codes := register(true, pkAuth, pkCred)
	assert.Len(t, codes, 10, "first second factor issues recovery codes")

	opts, ceremony, err := e.svc.BeginPasskeyLogin(ctx)
	require.NoError(t, err)
	raw, _ := json.Marshal(opts)
	asOpts, err := virtualwebauthn.ParseAssertionOptions(string(raw))
	require.NoError(t, err)
	resp := virtualwebauthn.CreateAssertionResponse(rp, pkAuth, pkCred, *asOpts)
	res, err := e.svc.FinishPasskeyLogin(ctx, ceremony, strings.NewReader(resp), e.client, nil)
	require.NoError(t, err)
	assert.False(t, res.MFARequired(), "a verified passkey is both factors")
	assert.Equal(t, []string{AMRHardware, AMRUser, AMRMFA}, res.Session.Amr)
	_, err = e.svc.FinishPasskeyLogin(ctx, ceremony, strings.NewReader(resp), e.client, nil)
	assert.Equal(t, "mfa_challenge_expired", codeOf(err), "ceremony is single use")

	// Security key as second factor after the password.
	keyAuth := virtualwebauthn.NewAuthenticatorWithOptions(virtualwebauthn.AuthenticatorOptions{UserNotVerified: true})
	keyCred := virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)
	keyAuth.AddCredential(keyCred)
	assert.Nil(t, register(false, keyAuth, keyCred), "recovery codes already exist")

	login, err := e.svc.LoginPassword(ctx, "pk@example.com", goodPassword, e.client, nil)
	require.NoError(t, err)
	require.True(t, login.MFARequired())
	assert.Contains(t, login.MFAMethods, MethodWebAuthn)
	mfaOpts, err := e.svc.BeginMFAWebAuthn(ctx, login.MFAToken)
	require.NoError(t, err)
	raw, _ = json.Marshal(mfaOpts)
	asOpts, err = virtualwebauthn.ParseAssertionOptions(string(raw))
	require.NoError(t, err)
	resp = virtualwebauthn.CreateAssertionResponse(rp, keyAuth, keyCred, *asOpts)
	done, err := e.svc.FinishMFAWebAuthn(ctx, login.MFAToken, strings.NewReader(resp), e.client, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{AMRPassword, AMRHardware, AMRMFA}, done.Session.Amr)

	creds, err := e.svc.ListWebAuthnCredentials(ctx, s.User.ID)
	require.NoError(t, err)
	require.Len(t, creds, 2)
	assert.True(t, creds[0].IsPasskey)
	assert.False(t, creds[1].IsPasskey)
	assert.Equal(t, "Chrome on macOS", creds[0].Nickname)

	// Removing a key needs a recent MFA login: the passkey session qualifies.
	require.NoError(t, e.svc.DeleteWebAuthnCredential(ctx, res.Session, creds[1].ID, e.client))
	assert.Equal(t, "step_up_required", codeOf(e.svc.DeleteWebAuthnCredential(ctx, s.Session, creds[0].ID, e.client)))
}

func TestRenderEmail(t *testing.T) {
	for _, locale := range []string{"en", "ar"} {
		m, err := RenderEmail(SendEmailArgs{Template: EmailMFAChanged, To: "x@example.com", Locale: locale,
			Vars: map[string]string{"name": "Sara", "change_key": "mfa_change.totp_added"}}, "")
		require.NoError(t, err)
		assert.NotEmpty(t, m.Subject)
		assert.NotContains(t, m.Text, "{change}")
		assert.NotContains(t, m.Text, "mfa_change.")
		if locale == "ar" {
			assert.Contains(t, m.HTML, `dir="rtl"`)
			assert.Contains(t, m.Text, "تطبيق المصادقة")
		}
	}
	_, err := RenderEmail(SendEmailArgs{Template: "nope", Locale: "en"}, "")
	assert.Error(t, err)

	m, err := RenderEmail(SendEmailArgs{Template: EmailVerify, To: "x@example.com", Locale: "en",
		Vars: map[string]string{"email": "<b>x</b>", "link": "https://accounts.sooquna.test/verify-email?token=abc"}}, "https://api.sooquna.test")
	require.NoError(t, err)
	assert.NotContains(t, m.HTML, "<b>x</b>", "variables are HTML-escaped")
	assert.Contains(t, m.HTML, "https://accounts.sooquna.test/verify-email?token=abc")
	assert.Contains(t, m.HTML, `src="https://api.sooquna.test/email-art/sooquna-logo.png?v=`, "Sooquna's logo")
	assert.Contains(t, m.HTML, `src="https://api.sooquna.test/email-art/envelope-light.png?v=`, "white art on Sooquna's colour")
}

func TestFederatedLoginAndLinking(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)

	// New user via Google (verified email): account created without a password.
	res, err := e.svc.LoginFederated(ctx, FederatedClaims{Provider: "google", Subject: "g-1", Email: "Fed@Example.com",
		EmailVerified: true, Name: "Fed User"}, "ar", e.client, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{AMRFederated}, res.Session.Amr)
	assert.NotNil(t, res.User.EmailVerifiedAt)
	assert.Equal(t, "ar", res.User.Locale)
	_, err = e.svc.LoginPassword(ctx, "fed@example.com", goodPassword, e.client, nil)
	assert.Equal(t, "invalid_credentials", codeOf(err), "no password set")

	// Same identity again: signs in to the same user.
	again, err := e.svc.LoginFederated(ctx, FederatedClaims{Provider: "google", Subject: "g-1", Email: "fed@example.com", EmailVerified: true}, "", e.client, nil)
	require.NoError(t, err)
	assert.Equal(t, res.User.ID, again.User.ID)

	// Existing password user with an UNVERIFIED email: no automatic linking.
	pw := e.signup(t, "pw@example.com")
	_, err = e.svc.LoginFederated(ctx, FederatedClaims{Provider: "apple", Subject: "a-1", Email: "pw@example.com", EmailVerified: true}, "", e.client, nil)
	assert.Equal(t, "account_exists_link_required", codeOf(err))

	// Once verified on both sides, Apple links to the existing account.
	mail, ok := e.lastEmail(t, EmailVerify, "pw@example.com")
	require.True(t, ok)
	_, err = e.svc.VerifyEmail(ctx, linkParam(t, mail, "token"), e.client)
	require.NoError(t, err)
	_, err = e.svc.LoginFederated(ctx, FederatedClaims{Provider: "apple", Subject: "a-1", Email: "pw@example.com", EmailVerified: false}, "", e.client, nil)
	assert.Equal(t, "account_exists_link_required", codeOf(err), "provider must assert the email is verified")
	linked, err := e.svc.LoginFederated(ctx, FederatedClaims{Provider: "apple", Subject: "a-1", Email: "pw@example.com", EmailVerified: true}, "", e.client, nil)
	require.NoError(t, err)
	assert.Equal(t, pw.User.ID, linked.User.ID)
	assert.True(t, e.audit.Has("auth.identity.linked"))

	// Social login still requires the second factor when MFA is on.
	setup, err := e.svc.BeginTOTP(ctx, pw.Session)
	require.NoError(t, err)
	_, err = e.svc.ConfirmTOTP(ctx, pw.Session, currentTOTP(t, setup.Secret, e.clock.Now()), e.client)
	require.NoError(t, err)
	mfa, err := e.svc.LoginFederated(ctx, FederatedClaims{Provider: "apple", Subject: "a-1", Email: "pw@example.com", EmailVerified: true}, "", e.client, nil)
	require.NoError(t, err)
	assert.True(t, mfa.MFARequired())
}
