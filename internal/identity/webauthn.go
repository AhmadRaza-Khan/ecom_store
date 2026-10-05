package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/ecom-platform/ecom/internal/identity/identitydb"
	"github.com/ecom-platform/ecom/internal/platform/cache"
	"github.com/ecom-platform/ecom/internal/platform/crypto"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
)

var errWebAuthnFailed = errs.Unauthenticated("webauthn_failed", "Security key verification failed. Please try again.")

// waUser adapts a user and their credentials to go-webauthn. The user handle is
// the user's UUID bytes (opaque, no PII).
type waUser struct {
	u     User
	creds []webauthn.Credential
}

func (w waUser) WebAuthnID() []byte                         { return w.u.ID[:] }
func (w waUser) WebAuthnName() string                       { return w.u.Email }
func (w waUser) WebAuthnCredentials() []webauthn.Credential { return w.creds }
func (w waUser) WebAuthnDisplayName() string {
	if w.u.Name != "" {
		return w.u.Name
	}
	return w.u.Email
}

func (s *Service) loadWAUser(ctx context.Context, u User) (waUser, error) {
	rows, err := s.q.ListWebAuthnCredentials(ctx, u.ID)
	if err != nil {
		return waUser{}, err
	}
	w := waUser{u: u}
	for _, r := range rows {
		var c webauthn.Credential
		if err := json.Unmarshal(r.Credential, &c); err != nil {
			return waUser{}, fmt.Errorf("identity: decode credential %s: %w", r.ID, err)
		}
		w.creds = append(w.creds, c)
	}
	return w, nil
}

// Ceremony state lives in Valkey for 5 minutes, keyed by a random ceremony id
// that the browser echoes back.
func ceremonyKey(kind, id string) string {
	return cache.GlobalKey("webauthn", kind, fmt.Sprintf("%x", crypto.HashToken(id)))
}

type ceremony struct {
	UserID  uuid.UUID            `json:"user_id,omitempty"`
	Passkey bool                 `json:"passkey,omitempty"`
	Session webauthn.SessionData `json:"session"`
}

func (s *Service) putCeremony(ctx context.Context, kind string, c ceremony) (string, error) {
	id := crypto.NewToken()
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return id, s.d.Cache.Set(ctx, ceremonyKey(kind, id), raw, s.cfg.MFAChallengeTTL).Err()
}

// takeCeremony loads and deletes ceremony state (single use).
func (s *Service) takeCeremony(ctx context.Context, kind, id string) (ceremony, error) {
	var c ceremony
	raw, err := s.d.Cache.GetDel(ctx, ceremonyKey(kind, id)).Bytes()
	if errors.Is(err, redis.Nil) {
		return c, ErrMFAExpired
	}
	if err != nil {
		return c, errs.Internal(err)
	}
	return c, json.Unmarshal(raw, &c)
}

// ---------- registration ----------

// BeginWebAuthnRegistration starts adding a passkey (discoverable, user-verified)
// or a security key used as a second factor. Requires step-up.
func (s *Service) BeginWebAuthnRegistration(ctx context.Context, sess Session, passkey bool) (*protocol.CredentialCreation, string, error) {
	if err := s.RequireRecentAuth(sess, false); err != nil {
		return nil, "", err
	}
	u, err := s.q.GetUserByID(ctx, sess.UserID)
	if err != nil {
		return nil, "", errs.Internal(err)
	}
	wu, err := s.loadWAUser(ctx, u)
	if err != nil {
		return nil, "", errs.Internal(err)
	}
	exclude := make([]protocol.CredentialDescriptor, 0, len(wu.creds))
	for _, c := range wu.creds {
		exclude = append(exclude, c.Descriptor())
	}
	sel := protocol.AuthenticatorSelection{UserVerification: protocol.VerificationPreferred}
	if passkey {
		sel.ResidentKey = protocol.ResidentKeyRequirementRequired
		sel.RequireResidentKey = protocol.ResidentKeyRequired()
		sel.UserVerification = protocol.VerificationRequired
	} else {
		sel.ResidentKey = protocol.ResidentKeyRequirementDiscouraged
	}
	opts, sd, err := s.webauthn.BeginRegistration(wu,
		webauthn.WithExclusions(exclude),
		webauthn.WithAuthenticatorSelection(sel),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
	)
	if err != nil {
		return nil, "", errs.Internal(err)
	}
	id, err := s.putCeremony(ctx, "reg", ceremony{UserID: u.ID, Passkey: passkey, Session: *sd})
	if err != nil {
		return nil, "", errs.Internal(err)
	}
	return opts, id, nil
}

type WebAuthnCredential = identitydb.UserWebauthnCredential

// FinishWebAuthnRegistration verifies the authenticator response and stores the
// credential. Returns recovery codes if this was the user's first second factor.
func (s *Service) FinishWebAuthnRegistration(ctx context.Context, sess Session, ceremonyID, nickname string, body io.Reader, c Client) ([]string, error) {
	cer, err := s.takeCeremony(ctx, "reg", ceremonyID)
	if err != nil {
		return nil, err
	}
	if cer.UserID != sess.UserID {
		return nil, ErrMFAExpired
	}
	parsed, err := protocol.ParseCredentialCreationResponseBody(body)
	if err != nil {
		return nil, errWebAuthnFailed
	}
	u, err := s.q.GetUserByID(ctx, sess.UserID)
	if err != nil {
		return nil, errs.Internal(err)
	}
	wu, err := s.loadWAUser(ctx, u)
	if err != nil {
		return nil, errs.Internal(err)
	}
	cred, err := s.webauthn.CreateCredential(wu, cer.Session, parsed)
	if err != nil {
		s.d.Log.InfoContext(ctx, "webauthn registration rejected", "error", err)
		return nil, errWebAuthnFailed
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return nil, errs.Internal(err)
	}
	nickname = strings.TrimSpace(nickname)
	if nickname == "" {
		nickname = summarizeUA(c.UserAgent)
	}
	err = s.q.CreateWebAuthnCredential(ctx, identitydb.CreateWebAuthnCredentialParams{
		ID: ids.New(), UserID: u.ID, CredentialID: cred.ID, Credential: raw,
		SignCount: int64(cred.Authenticator.SignCount), Nickname: truncate(nickname, 100), IsPasskey: cer.Passkey,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return nil, errs.Conflict("credential_exists", "This security key is already registered.")
		}
		return nil, errs.Internal(err)
	}
	codes, err := s.ensureRecoveryCodes(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	s.mfaChanged(ctx, u.ID, "auth.webauthn.added", "key_added", c)
	return codes, nil
}

func (s *Service) ListWebAuthnCredentials(ctx context.Context, userID uuid.UUID) ([]WebAuthnCredential, error) {
	return s.q.ListWebAuthnCredentials(ctx, userID)
}

func (s *Service) RenameWebAuthnCredential(ctx context.Context, userID, id uuid.UUID, nickname string) error {
	_, err := s.q.RenameWebAuthnCredential(ctx, identitydb.RenameWebAuthnCredentialParams{
		ID: id, UserID: userID, Nickname: truncate(strings.TrimSpace(nickname), 100)})
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("credential_not_found", "Security key not found.")
	}
	return err
}

// DeleteWebAuthnCredential requires a recent login that used a second factor.
func (s *Service) DeleteWebAuthnCredential(ctx context.Context, sess Session, id uuid.UUID, c Client) error {
	if err := s.RequireRecentAuth(sess, true); err != nil {
		return err
	}
	if _, err := s.q.DeleteWebAuthnCredential(ctx, identitydb.DeleteWebAuthnCredentialParams{ID: id, UserID: sess.UserID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("credential_not_found", "Security key not found.")
		}
		return errs.Internal(err)
	}
	if err := s.dropRecoveryCodesIfNoMFA(ctx, sess.UserID); err != nil {
		return err
	}
	s.mfaChanged(ctx, sess.UserID, "auth.webauthn.removed", "key_removed", c)
	return nil
}

// ---------- passkey sign-in (first factor) ----------

// BeginPasskeyLogin starts a discoverable-credential login ("Sign in with passkey").
func (s *Service) BeginPasskeyLogin(ctx context.Context) (*protocol.CredentialAssertion, string, error) {
	opts, sd, err := s.webauthn.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", errs.Internal(err)
	}
	id, err := s.putCeremony(ctx, "login", ceremony{Session: *sd})
	if err != nil {
		return nil, "", errs.Internal(err)
	}
	return opts, id, nil
}

// FinishPasskeyLogin verifies the assertion. A user-verified passkey is both
// factors (something you have + biometric/PIN), so no further MFA is asked.
func (s *Service) FinishPasskeyLogin(ctx context.Context, ceremonyID string, body io.Reader, c Client, current *Session) (LoginResult, error) {
	cer, err := s.takeCeremony(ctx, "login", ceremonyID)
	if err != nil {
		return LoginResult{}, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(body)
	if err != nil {
		return LoginResult{}, errWebAuthnFailed
	}
	var found waUser
	handler := func(_, userHandle []byte) (webauthn.User, error) {
		id, err := uuid.FromBytes(userHandle)
		if err != nil {
			return nil, err
		}
		u, err := s.q.GetUserByID(ctx, id)
		if err != nil {
			return nil, err
		}
		found, err = s.loadWAUser(ctx, u)
		return found, err
	}
	_, cred, err := s.webauthn.ValidatePasskeyLogin(handler, cer.Session, parsed)
	if err != nil {
		s.recordAttempt(ctx, found.u.Email, nilIfZero(found.u), c, false, "bad_passkey")
		return LoginResult{}, errWebAuthnFailed
	}
	if found.u.Status != identitydb.UserStatusActive {
		return LoginResult{}, ErrInvalidCredentials
	}
	if err := s.recordCredentialUse(ctx, cred); err != nil {
		return LoginResult{}, err
	}
	amr := []string{AMRHardware}
	if cred.Flags.UserVerified {
		amr = append(amr, AMRUser, AMRMFA)
	}
	if !isMFA(amr) {
		return s.afterFirstFactor(ctx, found.u, amr, c, current)
	}
	return s.completeLogin(ctx, found.u, amr, c, current)
}

// ---------- security key as second factor ----------

// BeginMFAWebAuthn starts the second-factor assertion for a pending login.
func (s *Service) BeginMFAWebAuthn(ctx context.Context, mfaToken string) (*protocol.CredentialAssertion, error) {
	ch, err := s.getChallenge(ctx, mfaToken)
	if err != nil {
		return nil, err
	}
	u, err := s.q.GetUserByID(ctx, ch.UserID)
	if err != nil {
		return nil, errs.Internal(err)
	}
	wu, err := s.loadWAUser(ctx, u)
	if err != nil {
		return nil, errs.Internal(err)
	}
	if len(wu.creds) == 0 {
		return nil, errs.Invalid("no_security_keys", "No security keys are registered.")
	}
	opts, sd, err := s.webauthn.BeginLogin(wu, webauthn.WithUserVerification(protocol.VerificationDiscouraged))
	if err != nil {
		return nil, errs.Internal(err)
	}
	if ch.WebAuthnSession, err = json.Marshal(sd); err != nil {
		return nil, errs.Internal(err)
	}
	if err := s.saveChallenge(ctx, mfaToken, ch); err != nil {
		return nil, errs.Internal(err)
	}
	return opts, nil
}

func (s *Service) FinishMFAWebAuthn(ctx context.Context, mfaToken string, body io.Reader, c Client, current *Session) (LoginResult, error) {
	ch, err := s.getChallenge(ctx, mfaToken)
	if err != nil {
		return LoginResult{}, err
	}
	if len(ch.WebAuthnSession) == 0 {
		return LoginResult{}, errs.Invalid("webauthn_not_started", "Start security key verification first.")
	}
	var sd webauthn.SessionData
	if err := json.Unmarshal(ch.WebAuthnSession, &sd); err != nil {
		return LoginResult{}, errs.Internal(err)
	}
	raw, err := io.ReadAll(io.LimitReader(body, 64<<10))
	if err != nil {
		return LoginResult{}, errWebAuthnFailed
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(bytes.NewReader(raw))
	if err != nil {
		return LoginResult{}, s.failChallenge(ctx, mfaToken, ch, c)
	}
	u, err := s.q.GetUserByID(ctx, ch.UserID)
	if err != nil {
		return LoginResult{}, errs.Internal(err)
	}
	wu, err := s.loadWAUser(ctx, u)
	if err != nil {
		return LoginResult{}, errs.Internal(err)
	}
	cred, err := s.webauthn.ValidateLogin(wu, sd, parsed)
	if err != nil {
		return LoginResult{}, s.failChallenge(ctx, mfaToken, ch, c)
	}
	if err := s.recordCredentialUse(ctx, cred); err != nil {
		return LoginResult{}, err
	}
	return s.finishChallenge(ctx, mfaToken, ch, AMRHardware, c, current)
}

// recordCredentialUse stores the new signature counter. A counter that went
// backwards (clone warning) is logged as a security alert but not blocked:
// many platform authenticators always report 0.
func (s *Service) recordCredentialUse(ctx context.Context, cred *webauthn.Credential) error {
	if cred.Authenticator.CloneWarning {
		s.d.Log.WarnContext(ctx, "webauthn clone warning: signature counter went backwards", "security_alert", true)
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return errs.Internal(err)
	}
	if err := s.q.UpdateWebAuthnCredentialUse(ctx, identitydb.UpdateWebAuthnCredentialUseParams{
		CredentialID: cred.ID, Credential: raw, SignCount: int64(cred.Authenticator.SignCount),
	}); err != nil {
		return errs.Internal(err)
	}
	return nil
}

func nilIfZero(u User) *User {
	if u.ID == uuid.Nil {
		return nil
	}
	return &u
}
