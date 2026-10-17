// Package identity is the platform identity realm (specs 01): merchants, staff,
// partners and ops users. It owns users, credentials, MFA and login sessions on
// accounts.sooquna.com. OAuth token issuance lives in package oauth.
package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/identity/identitydb"
	"github.com/sooquna/sooquna/internal/platform/clock"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
)

type (
	User    = identitydb.User
	Session = identitydb.UserSession
)

// Authentication method references (RFC 8176) recorded on sessions and tokens.
const (
	AMRPassword  = "pwd"
	AMROTP       = "otp"  // TOTP
	AMRHardware  = "hwk"  // WebAuthn authenticator
	AMRUser      = "user" // user verification (biometric / PIN) performed by the authenticator
	AMRRecovery  = "rc"   // recovery code (non-standard)
	AMRFederated = "fed"  // Google / Apple (non-standard)
	AMRMFA       = "mfa"
)

const realmPlatform = "platform"

var (
	ErrInvalidCredentials = errs.Unauthenticated("invalid_credentials", "Email or password is incorrect.")
	ErrEmailTaken         = errs.Conflict("email_taken", "An account with this email already exists.")
	ErrInvalidToken       = errs.Invalid("invalid_or_expired_token", "This link is invalid or has expired.")
	ErrInvalidMFA         = errs.Unauthenticated("invalid_mfa_code", "The verification code is incorrect.")
	ErrMFAExpired         = errs.Unauthenticated("mfa_challenge_expired", "Your sign-in attempt expired. Please sign in again.")
	ErrStepUpRequired     = errs.Forbidden("step_up_required", "Please confirm your identity to continue.")
	ErrAccountSuspended   = errs.Forbidden("account_suspended", "This account is suspended. Contact support.")
	ErrOwnsStores         = errs.Conflict("account_owns_stores", "Transfer or close your stores before deleting your account.")
	ErrSessionNotFound    = errs.NotFound("session_not_found", "Session not found.")
)

type Config struct {
	AccountsURL     string        // https://accounts.sooquna.com, for links in emails
	SessionIdle     time.Duration // sliding expiry
	SessionAbsolute time.Duration
	MFAChallengeTTL time.Duration
	StepUpMaxAge    time.Duration // specs 01 §2: re-auth within the last 5 minutes
	Argon2          Argon2Params
	WebAuthnRPID    string
	WebAuthnOrigins []string
}

func (c *Config) defaults() {
	if c.Argon2.MemoryKiB == 0 || c.Argon2.Iterations == 0 || c.Argon2.Parallelism == 0 {
		c.Argon2 = Argon2Params{MemoryKiB: 65536, Iterations: 3, Parallelism: 2} // production defaults
	}
	if c.SessionIdle == 0 {
		c.SessionIdle = 30 * 24 * time.Hour
	}
	if c.SessionAbsolute == 0 {
		c.SessionAbsolute = 90 * 24 * time.Hour
	}
	if c.MFAChallengeTTL == 0 {
		c.MFAChallengeTTL = 5 * time.Minute
	}
	if c.StepUpMaxAge == 0 {
		c.StepUpMaxAge = 5 * time.Minute
	}
}

// StoreOwnership answers whether a user still owns stores (account deletion).
// Implemented by the partner module (05).
type StoreOwnership interface {
	OwnsStores(ctx context.Context, userID uuid.UUID) (bool, error)
}

// TokenRevoker revokes OAuth tokens bound to sessions or users. Implemented by
// package oauth; identity calls it whenever sessions end.
type TokenRevoker interface {
	RevokeSessionTokens(ctx context.Context, sessionIDs ...uuid.UUID) error
	RevokeUserTokens(ctx context.Context, userID uuid.UUID) error
}

type Deps struct {
	DB       *db.PlatformDB
	Cache    redis.Cmdable
	Jobs     *jobs.Client
	Audit    audit.Recorder
	Keyring  crypto.Keyring
	Breaches BreachChecker
	Clock    clock.Clock
	Log      *slog.Logger
	Stores   StoreOwnership
}

type Service struct {
	cfg      Config
	d        Deps
	q        *identitydb.Queries
	hasher   *Hasher
	rcHasher *Hasher // recovery codes: high-entropy, so a cheaper argon2id is enough
	policy   *PasswordPolicy
	throttle *Throttle
	webauthn *webauthn.WebAuthn
	revoker  TokenRevoker
	screen   Screener
}

// Screener refuses signups from blocklisted emails, domains and IPs (31).
type Screener interface {
	CheckSignup(ctx context.Context, email string, ip netip.Addr) error
}

func (s *Service) SetScreener(sc Screener) { s.screen = sc }

func (s *Service) screenSignup(ctx context.Context, email string, c Client) error {
	if s.screen == nil {
		return nil
	}
	if err := s.screen.CheckSignup(ctx, email, c.IP); err != nil {
		s.d.Audit.Record(ctx, audit.Event{Action: "auth.signup.blocked", ActorType: "user", Resource: "email:" + email,
			IP: c.IP.String(), UserAgent: c.UserAgent, SecurityAlert: true})
		return err
	}
	return nil
}

func New(cfg Config, d Deps) (*Service, error) {
	cfg.defaults()
	if d.Clock == nil {
		d.Clock = clock.Real{}
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          cfg.WebAuthnRPID,
		RPDisplayName: "Sooquna",
		RPOrigins:     cfg.WebAuthnOrigins,
	})
	if err != nil {
		return nil, fmt.Errorf("identity: webauthn: %w", err)
	}
	return &Service{
		cfg:      cfg,
		d:        d,
		q:        identitydb.New(d.DB.Pool()),
		hasher:   NewHasher(cfg.Argon2),
		rcHasher: NewHasher(Argon2Params{MemoryKiB: 8 * 1024, Iterations: 1, Parallelism: 1}),
		policy:   &PasswordPolicy{Breaches: d.Breaches, Log: d.Log},
		throttle: NewThrottle(d.Cache),
		webauthn: wa,
		revoker:  noRevoker{},
	}, nil
}

// SetTokenRevoker wires the OAuth module (constructed after identity).
func (s *Service) SetTokenRevoker(r TokenRevoker) { s.revoker = r }

type noRevoker struct{}

func (noRevoker) RevokeSessionTokens(context.Context, ...uuid.UUID) error { return nil }
func (noRevoker) RevokeUserTokens(context.Context, uuid.UUID) error       { return nil }

// Client describes the browser making a request.
type Client struct {
	IP        netip.Addr
	UserAgent string
	DeviceID  string // long-lived random cookie, for new-device alerts
}

func (c Client) ipPtr() *netip.Addr {
	if !c.IP.IsValid() {
		return nil
	}
	ip := c.IP
	return &ip
}

func (c Client) ipString() string {
	if !c.IP.IsValid() {
		return ""
	}
	return c.IP.String()
}

// NormalizeEmail trims and lowercases an address and validates its syntax.
func NormalizeEmail(email string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(email))
	addr, err := mail.ParseAddress(e)
	if err != nil || addr.Address != e || len(e) > 254 || !strings.Contains(e[strings.LastIndexByte(e, '@'):], ".") {
		return "", errs.Invalid("invalid_email", "Enter a valid email address.",
			errs.FieldError{Field: "email", Code: "invalid", Message: "Enter a valid email address."})
	}
	return e, nil
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func (s *Service) audit(ctx context.Context, action string, userID uuid.UUID, c Client, data map[string]any) {
	s.d.Audit.Record(ctx, audit.Event{
		Action: action, ActorType: "user", ActorID: userID.String(), Resource: "user:" + userID.String(),
		Data: data, IP: c.ipString(), UserAgent: c.UserAgent,
	})
}

func (s *Service) link(path string, q url.Values) string {
	u := strings.TrimRight(s.cfg.AccountsURL, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

// enqueueEmail inserts an email job in tx (the outbox): it is sent iff tx commits.
func (s *Service) enqueueEmail(ctx context.Context, tx pgx.Tx, u User, template string, to string, vars map[string]string) error {
	if vars == nil {
		vars = map[string]string{}
	}
	if _, ok := vars["name"]; !ok {
		vars["name"] = u.Name
	}
	if to == "" {
		to = u.Email
	}
	_, err := s.d.Jobs.InsertTx(ctx, tx, SendEmailArgs{
		Template: template, To: to, Locale: i18n.Negotiate(u.Locale, ""), Vars: vars,
	}, nil)
	return err
}

// ---------- signup & login ----------

type SignupInput struct {
	Email    string
	Password string
	Name     string
	Locale   string
}

// LoginResult is either a completed login (Session, plus Token when a new
// session cookie must be set) or a pending second factor (MFAToken).
type LoginResult struct {
	Session    Session
	Token      string
	MFAToken   string
	MFAMethods []string
	User       User
}

func (r LoginResult) MFARequired() bool { return r.MFAToken != "" }

func (s *Service) Signup(ctx context.Context, in SignupInput, c Client) (LoginResult, error) {
	email, err := NormalizeEmail(in.Email)
	if err != nil {
		return LoginResult{}, err
	}
	name := strings.TrimSpace(in.Name)
	if len(name) > 255 {
		return LoginResult{}, errs.Invalid("invalid_name", "Name is too long.",
			errs.FieldError{Field: "name", Code: "too_long", Message: "Name is too long."})
	}
	if err := s.screenSignup(ctx, email, c); err != nil {
		return LoginResult{}, err
	}
	if err := s.policy.Check(ctx, in.Password, email, name); err != nil {
		return LoginResult{}, err
	}
	hash := s.hasher.Hash(in.Password)
	locale := i18n.Negotiate(in.Locale, "")

	var res LoginResult
	err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		u, err := q.CreateUser(ctx, identitydb.CreateUserParams{
			ID: ids.New(), Email: email, Name: name, Locale: locale, Timezone: "UTC",
		})
		if err != nil {
			if isUniqueViolation(err) {
				return ErrEmailTaken
			}
			return err
		}
		if err := q.UpsertPassword(ctx, identitydb.UpsertPasswordParams{UserID: u.ID, Hash: hash}); err != nil {
			return err
		}
		if err := s.sendVerification(ctx, tx, u); err != nil {
			return err
		}
		res.User = u
		res.Session, res.Token, err = s.createSession(ctx, tx, u, []string{AMRPassword}, c, false)
		return err
	})
	if err != nil {
		return LoginResult{}, err
	}
	s.audit(ctx, "auth.signup", res.User.ID, c, nil)
	return res, nil
}

// CaptchaRequired reports whether logins from ip must present a CAPTCHA.
func (s *Service) CaptchaRequired(ctx context.Context, ip netip.Addr) bool {
	need, err := s.throttle.CaptchaRequired(ctx, realmPlatform, ip.String())
	if err != nil {
		s.d.Log.WarnContext(ctx, "captcha check failed; requiring captcha", slog.Any("error", err))
		return true
	}
	return need
}

// LoginPassword verifies email+password. When current is a live session of the
// same user, it is re-authenticated (step-up) instead of creating a new one.
func (s *Service) LoginPassword(ctx context.Context, email, password string, c Client, current *Session) (LoginResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	ip := c.ipString()
	if wait, err := s.throttle.Wait(ctx, realmPlatform, email, ip); err != nil {
		return LoginResult{}, errs.Internal(err)
	} else if wait > 0 {
		return LoginResult{}, errs.RateLimited("login_throttled", "Too many attempts. Please wait and try again.", wait)
	}

	fail := func(u *User, reason string) (LoginResult, error) {
		delay, err := s.throttle.Failure(ctx, realmPlatform, email, ip)
		if err != nil {
			s.d.Log.WarnContext(ctx, "throttle record failed", slog.Any("error", err))
		}
		s.recordAttempt(ctx, email, u, c, false, reason)
		if delay > 0 {
			return LoginResult{}, errs.RateLimited("login_throttled", "Too many attempts. Please wait and try again.", delay)
		}
		return LoginResult{}, ErrInvalidCredentials
	}

	u, err := s.q.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		s.hasher.VerifyDummy(password)
		return fail(nil, "unknown_email")
	}
	if err != nil {
		return LoginResult{}, errs.Internal(err)
	}
	pw, err := s.q.GetPassword(ctx, u.ID)
	if errors.Is(err, pgx.ErrNoRows) { // social-only account
		s.hasher.VerifyDummy(password)
		return fail(&u, "no_password")
	}
	if err != nil {
		return LoginResult{}, errs.Internal(err)
	}
	ok, rehash, err := s.hasher.Verify(password, pw.Hash)
	if err != nil {
		return LoginResult{}, errs.Internal(err)
	}
	if !ok {
		return fail(&u, "bad_password")
	}
	if u.Status != identitydb.UserStatusActive {
		s.recordAttempt(ctx, email, &u, c, false, "status_"+string(u.Status))
		if u.Status == identitydb.UserStatusSuspended {
			return LoginResult{}, ErrAccountSuspended
		}
		return LoginResult{}, ErrInvalidCredentials
	}
	if rehash {
		if err := s.q.UpsertPassword(ctx, identitydb.UpsertPasswordParams{UserID: u.ID, Hash: s.hasher.Hash(password)}); err != nil {
			s.d.Log.WarnContext(ctx, "password rehash failed", slog.Any("error", err))
		}
	}
	if err := s.throttle.Success(ctx, realmPlatform, email, ip); err != nil {
		s.d.Log.WarnContext(ctx, "throttle reset failed", slog.Any("error", err))
	}
	return s.afterFirstFactor(ctx, u, []string{AMRPassword}, c, current)
}

// afterFirstFactor asks for a second factor if the user has one, otherwise
// completes the login.
func (s *Service) afterFirstFactor(ctx context.Context, u User, amr []string, c Client, current *Session) (LoginResult, error) {
	methods, err := s.mfaMethods(ctx, u.ID)
	if err != nil {
		return LoginResult{}, errs.Internal(err)
	}
	if len(methods) == 0 {
		return s.completeLogin(ctx, u, amr, c, current)
	}
	ch := mfaChallenge{UserID: u.ID, AMR: amr}
	if current != nil {
		ch.CurrentSessionID = current.ID
	}
	token, err := s.putChallenge(ctx, ch)
	if err != nil {
		return LoginResult{}, errs.Internal(err)
	}
	return LoginResult{MFAToken: token, MFAMethods: methods, User: u}, nil
}

// completeLogin creates (or re-authenticates) the session after all factors.
func (s *Service) completeLogin(ctx context.Context, u User, amr []string, c Client, current *Session) (LoginResult, error) {
	mfa := isMFA(amr)
	res := LoginResult{User: u}
	if current != nil && current.UserID == u.ID {
		var mfaAt *time.Time
		if mfa {
			now := s.d.Clock.Now()
			mfaAt = &now
		}
		sess, err := s.q.ReauthenticateSession(ctx, identitydb.ReauthenticateSessionParams{ID: current.ID, Amr: amr, MfaAt: mfaAt})
		if err == nil {
			res.Session = sess
			s.recordAttempt(ctx, u.Email, &u, c, true, "reauthenticated")
			s.audit(ctx, "auth.reauthenticated", u.ID, c, map[string]any{"amr": amr})
			return res, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return LoginResult{}, errs.Internal(err)
		}
		// current session was revoked meanwhile: fall through to a new session
	}
	err := s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		var err error
		res.Session, res.Token, err = s.createSession(ctx, tx, u, amr, c, true)
		return err
	})
	if err != nil {
		return LoginResult{}, errs.Internal(err)
	}
	s.recordAttempt(ctx, u.Email, &u, c, true, "ok")
	s.audit(ctx, "auth.login.succeeded", u.ID, c, map[string]any{"amr": amr, "session_id": res.Session.ID.String()})
	return res, nil
}

func (s *Service) createSession(ctx context.Context, tx pgx.Tx, u User, amr []string, c Client, alertNewDevice bool) (Session, string, error) {
	q := s.q.WithTx(tx)
	now := s.d.Clock.Now()
	token := crypto.NewToken()
	var deviceHash []byte
	if c.DeviceID != "" {
		deviceHash = crypto.HashToken(c.DeviceID)
	}
	if alertNewDevice && deviceHash != nil {
		seen, err := q.DeviceSeenRecently(ctx, identitydb.DeviceSeenRecentlyParams{UserID: u.ID, DeviceHash: deviceHash})
		if err != nil {
			return Session{}, "", err
		}
		if !seen {
			if err := s.enqueueEmail(ctx, tx, u, EmailNewDevice, "", map[string]string{
				"device": summarizeUA(c.UserAgent), "ip": c.ipString(), "time": now.Format("2006-01-02 15:04"),
				"link": s.link("/account", url.Values{"tab": {"sessions"}}),
			}); err != nil {
				return Session{}, "", err
			}
		}
	}
	var mfaAt *time.Time
	if isMFA(amr) {
		mfaAt = &now
	}
	sess, err := q.CreateSession(ctx, identitydb.CreateSessionParams{
		ID: ids.New(), UserID: u.ID, TokenHash: crypto.HashToken(token), Ip: c.ipPtr(),
		UserAgent: truncate(c.UserAgent, 512), DeviceHash: deviceHash, Amr: amr, AuthTime: now, MfaAt: mfaAt,
		IdleExpiresAt: now.Add(s.cfg.SessionIdle), AbsoluteExpiresAt: now.Add(s.cfg.SessionAbsolute),
	})
	return sess, token, err
}

func (s *Service) recordAttempt(ctx context.Context, email string, u *User, c Client, success bool, reason string) {
	var uid *uuid.UUID
	if u != nil {
		uid = &u.ID
	}
	if err := s.q.InsertLoginAttempt(ctx, identitydb.InsertLoginAttemptParams{
		ID: ids.New(), Email: truncate(email, 254), UserID: uid, Ip: c.ipPtr(), Success: success, Reason: reason,
	}); err != nil {
		s.d.Log.WarnContext(ctx, "record login attempt failed", slog.Any("error", err))
	}
	if !success {
		var actor uuid.UUID
		if u != nil {
			actor = u.ID
		}
		s.audit(ctx, "auth.login.failed", actor, c, map[string]any{"reason": reason})
	}
}

// ---------- sessions ----------

// SessionByToken resolves a session cookie. Sliding expiry is extended at most
// every 5 minutes to keep writes low.
func (s *Service) SessionByToken(ctx context.Context, token string, c Client) (Session, User, error) {
	if token == "" {
		return Session{}, User{}, ErrSessionNotFound
	}
	sess, err := s.q.GetActiveSessionByTokenHash(ctx, crypto.HashToken(token))
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, User{}, ErrSessionNotFound
	}
	if err != nil {
		return Session{}, User{}, errs.Internal(err)
	}
	u, err := s.q.GetUserByID(ctx, sess.UserID)
	if err != nil {
		return Session{}, User{}, errs.Internal(err)
	}
	if u.Status != identitydb.UserStatusActive {
		return Session{}, User{}, ErrSessionNotFound
	}
	now := s.d.Clock.Now()
	if now.Sub(sess.LastSeenAt) > 5*time.Minute {
		if err := s.q.TouchSession(ctx, identitydb.TouchSessionParams{
			ID: sess.ID, IdleExpiresAt: now.Add(s.cfg.SessionIdle), Ip: c.ipPtr(), UserAgent: truncate(c.UserAgent, 512),
		}); err != nil {
			s.d.Log.WarnContext(ctx, "touch session failed", slog.Any("error", err))
		}
	}
	return sess, u, nil
}

// ActiveSession returns a live session by id (OAuth refresh checks).
func (s *Service) ActiveSession(ctx context.Context, id uuid.UUID) (Session, error) {
	sess, err := s.q.GetActiveSession(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrSessionNotFound
	}
	return sess, err
}

func (s *Service) UserByID(ctx context.Context, id uuid.UUID) (User, error) {
	u, err := s.q.GetUserByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, errs.NotFound("user_not_found", "User not found.")
	}
	return u, err
}

func (s *Service) ListSessions(ctx context.Context, userID uuid.UUID) ([]Session, error) {
	return s.q.ListActiveSessions(ctx, userID)
}

func (s *Service) Logout(ctx context.Context, sess Session, c Client) error {
	return s.RevokeSession(ctx, sess.UserID, sess.ID, "logout", c)
}

func (s *Service) RevokeSession(ctx context.Context, userID, sessionID uuid.UUID, reason string, c Client) error {
	_, err := s.q.RevokeSession(ctx, identitydb.RevokeSessionParams{ID: sessionID, UserID: userID, RevokeReason: &reason})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSessionNotFound
	}
	if err != nil {
		return errs.Internal(err)
	}
	if err := s.revoker.RevokeSessionTokens(ctx, sessionID); err != nil {
		return errs.Internal(err)
	}
	s.audit(ctx, "auth.session.revoked", userID, c, map[string]any{"session_id": sessionID.String(), "reason": reason})
	return nil
}

// RevokeOtherSessions signs out everywhere except keep (uuid.Nil = everywhere).
func (s *Service) RevokeOtherSessions(ctx context.Context, userID, keep uuid.UUID, reason string, c Client) error {
	revoked, err := s.q.RevokeOtherSessions(ctx, identitydb.RevokeOtherSessionsParams{UserID: userID, ID: keep, RevokeReason: &reason})
	if err != nil {
		return errs.Internal(err)
	}
	if err := s.revoker.RevokeSessionTokens(ctx, revoked...); err != nil {
		return errs.Internal(err)
	}
	if len(revoked) > 0 {
		s.audit(ctx, "auth.session.revoked", userID, c, map[string]any{"count": len(revoked), "reason": reason})
	}
	return nil
}

// RequireRecentAuth enforces step-up: the session (re-)authenticated within
// StepUpMaxAge, with a second factor when requireMFA.
func (s *Service) RequireRecentAuth(sess Session, requireMFA bool) error {
	if s.d.Clock.Now().Sub(sess.AuthTime) > s.cfg.StepUpMaxAge {
		return ErrStepUpRequired
	}
	if requireMFA && !isMFA(sess.Amr) {
		return ErrStepUpRequired
	}
	return nil
}

// ---------- email verification ----------

func (s *Service) newAuthToken(ctx context.Context, tx pgx.Tx, userID uuid.UUID, purpose identitydb.AuthTokenPurpose, ttl time.Duration, payload map[string]string) (string, error) {
	token := crypto.NewToken()
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	if payload == nil {
		raw = []byte("{}")
	}
	err = s.q.WithTx(tx).CreateAuthToken(ctx, identitydb.CreateAuthTokenParams{
		ID: ids.New(), UserID: &userID, Purpose: purpose, TokenHash: crypto.HashToken(token),
		Payload: raw, ExpiresAt: s.d.Clock.Now().Add(ttl),
	})
	return token, err
}

func (s *Service) sendVerification(ctx context.Context, tx pgx.Tx, u User) error {
	if err := s.q.WithTx(tx).InvalidateAuthTokens(ctx, identitydb.InvalidateAuthTokensParams{
		UserID: &u.ID, Purpose: identitydb.AuthTokenPurposeVerifyEmail}); err != nil {
		return err
	}
	token, err := s.newAuthToken(ctx, tx, u.ID, identitydb.AuthTokenPurposeVerifyEmail, 24*time.Hour, nil)
	if err != nil {
		return err
	}
	return s.enqueueEmail(ctx, tx, u, EmailVerify, "", map[string]string{
		"email": u.Email, "link": s.link("/verify-email", url.Values{"token": {token}}),
	})
}

// ResendVerification sends a fresh verification link (no-op if verified).
func (s *Service) ResendVerification(ctx context.Context, u User) error {
	if u.EmailVerifiedAt != nil {
		return nil
	}
	return s.d.DB.Tx(ctx, func(tx pgx.Tx) error { return s.sendVerification(ctx, tx, u) })
}

func (s *Service) consumeToken(ctx context.Context, q *identitydb.Queries, token string, purpose identitydb.AuthTokenPurpose) (identitydb.AuthToken, error) {
	t, err := q.ConsumeAuthToken(ctx, identitydb.ConsumeAuthTokenParams{TokenHash: crypto.HashToken(token), Purpose: purpose})
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrInvalidToken
	}
	return t, err
}

func (s *Service) VerifyEmail(ctx context.Context, token string, c Client) (uuid.UUID, error) {
	t, err := s.consumeToken(ctx, s.q, token, identitydb.AuthTokenPurposeVerifyEmail)
	if err != nil {
		return uuid.Nil, err
	}
	if err := s.q.MarkEmailVerified(ctx, *t.UserID); err != nil {
		return uuid.Nil, errs.Internal(err)
	}
	s.audit(ctx, "auth.email.verified", *t.UserID, c, nil)
	return *t.UserID, nil
}

// ---------- password reset / change ----------

// RequestPasswordReset always succeeds from the caller's view, so it cannot be
// used to discover which emails have accounts.
func (s *Service) RequestPasswordReset(ctx context.Context, email string, c Client) error {
	email = strings.ToLower(strings.TrimSpace(email))
	u, err := s.q.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return errs.Internal(err)
	}
	if u.Status != identitydb.UserStatusActive {
		return nil
	}
	err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		if err := s.q.WithTx(tx).InvalidateAuthTokens(ctx, identitydb.InvalidateAuthTokensParams{
			UserID: &u.ID, Purpose: identitydb.AuthTokenPurposeResetPassword}); err != nil {
			return err
		}
		token, err := s.newAuthToken(ctx, tx, u.ID, identitydb.AuthTokenPurposeResetPassword, 30*time.Minute, nil)
		if err != nil {
			return err
		}
		return s.enqueueEmail(ctx, tx, u, EmailResetPassword, "", map[string]string{
			"link": s.link("/reset", url.Values{"token": {token}}),
		})
	})
	if err != nil {
		return errs.Internal(err)
	}
	s.audit(ctx, "auth.password.reset_requested", u.ID, c, nil)
	return nil
}

// ResetPassword sets a new password from a reset link, signs out every session,
// revokes all refresh tokens, and notifies the user.
func (s *Service) ResetPassword(ctx context.Context, token, newPassword string, c Client) error {
	// The token is consumed inside the transaction; if the new password is
	// rejected the transaction rolls back and the link stays usable.
	var u User
	err := s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		t, err := s.consumeToken(ctx, q, token, identitydb.AuthTokenPurposeResetPassword)
		if err != nil {
			return err
		}
		if u, err = q.GetUserByID(ctx, *t.UserID); err != nil {
			return err
		}
		if err := s.policy.Check(ctx, newPassword, u.Email, u.Name); err != nil {
			return err // rolls back: the link stays usable
		}
		if err := q.UpsertPassword(ctx, identitydb.UpsertPasswordParams{UserID: u.ID, Hash: s.hasher.Hash(newPassword)}); err != nil {
			return err
		}
		reason := "password_reset"
		if _, err := q.RevokeOtherSessions(ctx, identitydb.RevokeOtherSessionsParams{UserID: u.ID, ID: uuid.Nil, RevokeReason: &reason}); err != nil {
			return err
		}
		if err := q.MarkEmailVerified(ctx, u.ID); err != nil { // the reset link proved ownership
			return err
		}
		return s.enqueueEmail(ctx, tx, u, EmailPasswordChanged, "", nil)
	})
	if err != nil {
		return mapErr(err)
	}
	if err := s.revoker.RevokeUserTokens(ctx, u.ID); err != nil {
		return errs.Internal(err)
	}
	s.audit(ctx, "auth.password.reset", u.ID, c, nil)
	return nil
}

// ChangePassword (signed in) requires the current password and signs out all
// other sessions.
func (s *Service) ChangePassword(ctx context.Context, sess Session, current, next string, c Client) error {
	u, err := s.q.GetUserByID(ctx, sess.UserID)
	if err != nil {
		return errs.Internal(err)
	}
	if pw, err := s.q.GetPassword(ctx, u.ID); err == nil {
		ok, _, err := s.hasher.Verify(current, pw.Hash)
		if err != nil {
			return errs.Internal(err)
		}
		if !ok {
			return errs.Invalid("invalid_current_password", "Current password is incorrect.",
				errs.FieldError{Field: "current_password", Code: "incorrect", Message: "Current password is incorrect."})
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return errs.Internal(err)
	} else if err := s.RequireRecentAuth(sess, false); err != nil {
		return err // social-only account setting a first password: needs recent login
	}
	if err := s.policy.Check(ctx, next, u.Email, u.Name); err != nil {
		return err
	}
	var revoked []uuid.UUID
	err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := q.UpsertPassword(ctx, identitydb.UpsertPasswordParams{UserID: u.ID, Hash: s.hasher.Hash(next)}); err != nil {
			return err
		}
		reason := "password_changed"
		var err error
		if revoked, err = q.RevokeOtherSessions(ctx, identitydb.RevokeOtherSessionsParams{UserID: u.ID, ID: sess.ID, RevokeReason: &reason}); err != nil {
			return err
		}
		return s.enqueueEmail(ctx, tx, u, EmailPasswordChanged, "", nil)
	})
	if err != nil {
		return errs.Internal(err)
	}
	if err := s.revoker.RevokeSessionTokens(ctx, revoked...); err != nil {
		return errs.Internal(err)
	}
	s.audit(ctx, "auth.password.changed", u.ID, c, nil)
	return nil
}

// ---------- email change ----------

// RequestEmailChange sends a confirmation link to the new address. Requires
// step-up.
func (s *Service) RequestEmailChange(ctx context.Context, sess Session, newEmail string, c Client) error {
	if err := s.RequireRecentAuth(sess, false); err != nil {
		return err
	}
	email, err := NormalizeEmail(newEmail)
	if err != nil {
		return err
	}
	u, err := s.q.GetUserByID(ctx, sess.UserID)
	if err != nil {
		return errs.Internal(err)
	}
	if email == u.Email {
		return errs.Invalid("same_email", "This is already your email address.")
	}
	if _, err := s.q.GetUserByEmail(ctx, email); err == nil {
		return ErrEmailTaken
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return errs.Internal(err)
	}
	err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		if err := s.q.WithTx(tx).InvalidateAuthTokens(ctx, identitydb.InvalidateAuthTokensParams{
			UserID: &u.ID, Purpose: identitydb.AuthTokenPurposeChangeEmail}); err != nil {
			return err
		}
		token, err := s.newAuthToken(ctx, tx, u.ID, identitydb.AuthTokenPurposeChangeEmail, 24*time.Hour,
			map[string]string{"new_email": email})
		if err != nil {
			return err
		}
		return s.enqueueEmail(ctx, tx, u, EmailChangeConfirm, email, map[string]string{
			"email": email, "link": s.link("/verify-email", url.Values{"change": {token}}),
		})
	})
	if err != nil {
		return errs.Internal(err)
	}
	s.audit(ctx, "auth.email.change_requested", u.ID, c, nil)
	return nil
}

// ConfirmEmailChange applies the change and sends the old address a 72h revert link.
func (s *Service) ConfirmEmailChange(ctx context.Context, token string, c Client) error {
	var u User
	err := s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		t, err := s.consumeToken(ctx, q, token, identitydb.AuthTokenPurposeChangeEmail)
		if err != nil {
			return err
		}
		var p map[string]string
		if err := json.Unmarshal(t.Payload, &p); err != nil || p["new_email"] == "" {
			return ErrInvalidToken
		}
		if u, err = q.GetUserByID(ctx, *t.UserID); err != nil {
			return err
		}
		old := u.Email
		if err := q.ChangeUserEmail(ctx, identitydb.ChangeUserEmailParams{ID: u.ID, Email: p["new_email"]}); err != nil {
			if isUniqueViolation(err) {
				return ErrEmailTaken
			}
			return err
		}
		revert, err := s.newAuthToken(ctx, tx, u.ID, identitydb.AuthTokenPurposeRevertEmailChange, 72*time.Hour,
			map[string]string{"old_email": old})
		if err != nil {
			return err
		}
		return s.enqueueEmail(ctx, tx, u, EmailChangeNotice, old, map[string]string{
			"email": p["new_email"], "link": s.link("/verify-email", url.Values{"revert": {revert}}),
		})
	})
	if err != nil {
		return mapErr(err)
	}
	s.audit(ctx, "auth.email.changed", u.ID, c, nil)
	return nil
}

// RevertEmailChange ("this wasn't me") restores the old address and signs out
// everywhere; the user should then reset their password.
func (s *Service) RevertEmailChange(ctx context.Context, token string, c Client) error {
	var userID uuid.UUID
	err := s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		t, err := s.consumeToken(ctx, q, token, identitydb.AuthTokenPurposeRevertEmailChange)
		if err != nil {
			return err
		}
		var p map[string]string
		if err := json.Unmarshal(t.Payload, &p); err != nil || p["old_email"] == "" {
			return ErrInvalidToken
		}
		userID = *t.UserID
		if err := q.ChangeUserEmail(ctx, identitydb.ChangeUserEmailParams{ID: userID, Email: p["old_email"]}); err != nil {
			if isUniqueViolation(err) {
				return ErrEmailTaken
			}
			return err
		}
		reason := "email_change_reverted"
		_, err = q.RevokeOtherSessions(ctx, identitydb.RevokeOtherSessionsParams{UserID: userID, ID: uuid.Nil, RevokeReason: &reason})
		return err
	})
	if err != nil {
		return mapErr(err)
	}
	if err := s.revoker.RevokeUserTokens(ctx, userID); err != nil {
		return errs.Internal(err)
	}
	s.d.Audit.Record(ctx, audit.Event{Action: "auth.email.change_reverted", ActorType: "user", ActorID: userID.String(),
		Resource: "user:" + userID.String(), IP: c.ipString(), SecurityAlert: true})
	return nil
}

// ---------- profile & deletion ----------

type ProfileInput struct {
	Name     string
	Locale   string
	Timezone string
	Version  int32
}

func (s *Service) UpdateProfile(ctx context.Context, userID uuid.UUID, in ProfileInput) (User, error) {
	if _, err := time.LoadLocation(in.Timezone); err != nil || in.Timezone == "" {
		return User{}, errs.Invalid("invalid_timezone", "Unknown time zone.",
			errs.FieldError{Field: "timezone", Code: "invalid", Message: "Unknown time zone."})
	}
	u, err := s.q.UpdateUserProfile(ctx, identitydb.UpdateUserProfileParams{
		ID: userID, Name: truncate(strings.TrimSpace(in.Name), 255), Locale: i18n.Negotiate(in.Locale, ""),
		Timezone: in.Timezone, Version: in.Version,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, errs.Conflict("version_conflict", "Your profile was changed elsewhere. Reload and try again.")
	}
	return u, err
}

// DeleteAccount is allowed only for users who own no stores (specs 01 §2).
func (s *Service) DeleteAccount(ctx context.Context, sess Session, c Client) error {
	if err := s.RequireRecentAuth(sess, false); err != nil {
		return err
	}
	if s.d.Stores != nil {
		owns, err := s.d.Stores.OwnsStores(ctx, sess.UserID)
		if err != nil {
			return errs.Internal(err)
		}
		if owns {
			return ErrOwnsStores
		}
	}
	err := s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		// Free the address and drop PII now; the row stays for audit references.
		if err := q.ChangeUserEmail(ctx, identitydb.ChangeUserEmailParams{
			ID: sess.UserID, Email: "deleted+" + sess.UserID.String() + "@deleted.invalid"}); err != nil {
			return err
		}
		if err := q.SetUserStatus(ctx, identitydb.SetUserStatusParams{ID: sess.UserID, Status: identitydb.UserStatusDeleted}); err != nil {
			return err
		}
		reason := "account_deleted"
		_, err := q.RevokeOtherSessions(ctx, identitydb.RevokeOtherSessionsParams{UserID: sess.UserID, ID: uuid.Nil, RevokeReason: &reason})
		return err
	})
	if err != nil {
		return errs.Internal(err)
	}
	if err := s.revoker.RevokeUserTokens(ctx, sess.UserID); err != nil {
		return errs.Internal(err)
	}
	s.audit(ctx, "auth.account.deleted", sess.UserID, c, nil)
	return nil
}

// ---------- helpers ----------

func mapErr(err error) error {
	var e *errs.Error
	if errors.As(err, &e) {
		return err
	}
	return errs.Internal(err)
}

// isMFA reports whether the authentication methods include a second factor.
func isMFA(amr []string) bool {
	for _, a := range amr {
		if a == AMRMFA {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// summarizeUA turns a User-Agent into "Browser on OS" for emails and the
// sessions page. Deliberately coarse; unknown agents are shown as-is (truncated).
func summarizeUA(ua string) string {
	browser, os := "", ""
	switch {
	case strings.Contains(ua, "Edg/"):
		browser = "Edge"
	case strings.Contains(ua, "OPR/"):
		browser = "Opera"
	case strings.Contains(ua, "Firefox/"):
		browser = "Firefox"
	case strings.Contains(ua, "Chrome/"):
		browser = "Chrome"
	case strings.Contains(ua, "Safari/"):
		browser = "Safari"
	}
	switch {
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPad"):
		os = "iOS"
	case strings.Contains(ua, "Android"):
		os = "Android"
	case strings.Contains(ua, "Mac OS X"):
		os = "macOS"
	case strings.Contains(ua, "Windows"):
		os = "Windows"
	case strings.Contains(ua, "Linux"):
		os = "Linux"
	}
	switch {
	case browser != "" && os != "":
		return browser + " on " + os
	case browser != "" || os != "":
		return browser + os
	case ua == "":
		return "Unknown device"
	}
	return truncate(ua, 60)
}

// SummarizeUserAgent is exported for the sessions page.
func SummarizeUserAgent(ua string) string { return summarizeUA(ua) }

// HandleTokenReuse ends the login session whose refresh token was replayed and
// warns the user (the OAuth layer has already revoked the token family).
func (s *Service) HandleTokenReuse(ctx context.Context, userID, sessionID uuid.UUID) error {
	if sessionID != uuid.Nil {
		reason := "refresh_token_reuse"
		if _, err := s.q.RevokeSession(ctx, identitydb.RevokeSessionParams{ID: sessionID, UserID: userID, RevokeReason: &reason}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := s.revoker.RevokeSessionTokens(ctx, sessionID); err != nil {
			return err
		}
	}
	u, err := s.q.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	return s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		return s.enqueueEmail(ctx, tx, u, EmailTokenReuse, "", nil)
	})
}

// HasPassword reports whether the user can sign in with a password (social-only
// accounts cannot until they set one).
func (s *Service) HasPassword(ctx context.Context, userID uuid.UUID) (bool, error) {
	_, err := s.q.GetPassword(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) UserByEmail(ctx context.Context, email string) (User, error) {
	u, err := s.q.GetUserByEmail(ctx, strings.ToLower(strings.TrimSpace(email)))
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, errs.NotFound("user_not_found", "User not found.")
	}
	return u, err
}

type OnboardingInput struct {
	Name    string
	Country string // ISO 3166-1 alpha-2
	Phone   string // E.164, optional
	Locale  string
}

// UpdateOnboarding stores the join-flow profile (specs 05 §2 step 2).
func (s *Service) UpdateOnboarding(ctx context.Context, userID uuid.UUID, in OnboardingInput) (User, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 255 {
		return User{}, errs.Invalid("invalid_name", "Enter your name.", errs.FieldError{Field: "name", Code: "required", Message: "Enter your name."})
	}
	country := strings.ToUpper(strings.TrimSpace(in.Country))
	if len(country) != 2 {
		return User{}, errs.Invalid("invalid_country", "Choose your country.", errs.FieldError{Field: "country", Code: "invalid"})
	}
	var phone *string
	if p := strings.ReplaceAll(strings.TrimSpace(in.Phone), " ", ""); p != "" {
		if !e164.MatchString(p) {
			return User{}, errs.Invalid("invalid_phone", "Enter the phone number in international format, e.g. +97455551234.",
				errs.FieldError{Field: "phone", Code: "invalid"})
		}
		phone = &p
	}
	return s.q.UpdateOnboarding(ctx, identitydb.UpdateOnboardingParams{ID: userID, Name: name, Country: &country,
		Phone: phone, Locale: i18n.Negotiate(in.Locale, "")})
}

var e164 = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
