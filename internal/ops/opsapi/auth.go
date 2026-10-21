package opsapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

var (
	errAuth          = errs.Unauthenticated("ops_auth_required", "Sign in with your security key.")
	errKeyFailed     = errs.Unauthenticated("ops_key_failed", "Security key verification failed.")
	errReauth        = errs.Forbidden("ops_reauth_required", "Touch your security key to confirm this action.")
	errSetupCode     = errs.Unauthenticated("ops_setup_invalid", "This setup code is invalid or expired.")
	errOperatorState = errs.Forbidden("ops_operator_disabled", "This operator account is disabled.")
	errSoftwareKeys  = errs.Forbidden("ops_software_keys_disabled", "Software keys are turned off: register a USB security key.")
)

// Credential kinds (ops_webauthn_credentials.kind).
const (
	keyHardware = "security_key"
	keySoftware = "software"
)

func protocolSelection(allowSoftware bool) protocol.AuthenticatorSelection {
	sel := protocol.AuthenticatorSelection{
		AuthenticatorAttachment: protocol.CrossPlatform, // hardware keys
		UserVerification:        protocol.VerificationRequired,
		ResidentKey:             protocol.ResidentKeyRequirementDiscouraged,
	}
	if allowSoftware {
		sel.AuthenticatorAttachment = ""
	}
	return sel
}

// opsUser adapts an operator to go-webauthn.
type opsUser struct {
	id    uuid.UUID
	email string
	name  string
	creds []webauthn.Credential
}

func (u opsUser) WebAuthnID() []byte                         { return u.id[:] }
func (u opsUser) WebAuthnName() string                       { return u.email }
func (u opsUser) WebAuthnDisplayName() string                { return u.name }
func (u opsUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (s *Service) loadOpsUser(ctx context.Context, id uuid.UUID) (opsUser, string, string, error) {
	var u opsUser
	var role, status string
	err := s.d.Platform.QueryRow(ctx, `SELECT id, email::text, name, role, status FROM ops_users WHERE id = $1`, id).
		Scan(&u.id, &u.email, &u.name, &role, &status)
	if err != nil {
		return u, "", "", err
	}
	// Software credentials only count while they're allowed.
	rows, err := s.d.Platform.Query(ctx, `SELECT credential FROM ops_webauthn_credentials WHERE ops_user_id = $1 AND (kind = $2 OR $3)`,
		id, keyHardware, s.cfg.AllowSoftwareKeys)
	if err != nil {
		return u, "", "", err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var c webauthn.Credential
		if err := rows.Scan(&raw); err != nil {
			return u, "", "", err
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return u, "", "", err
		}
		u.creds = append(u.creds, c)
	}
	return u, role, status, rows.Err()
}

// ---------- ceremonies (state in Valkey for 5 minutes) ----------

type ceremony struct {
	Kind     string               `json:"kind"` // login | register | reauth
	UserID   uuid.UUID            `json:"user_id"`
	DeviceID uuid.UUID            `json:"device_id"`
	Action   string               `json:"action,omitempty"`
	Session  webauthn.SessionData `json:"session"`
}

func ceremonyKey(id string) string {
	return cache.GlobalKey("ops", "ceremony", fmt.Sprintf("%x", crypto.HashToken(id)))
}

func (s *Service) putCeremony(ctx context.Context, c ceremony) (string, error) {
	id := crypto.NewToken()
	raw, _ := json.Marshal(c)
	return id, s.d.Cache.Set(ctx, ceremonyKey(id), raw, 5*time.Minute).Err()
}

func (s *Service) takeCeremony(ctx context.Context, id, kind string, dev Device) (ceremony, error) {
	raw, err := s.d.Cache.GetDel(ctx, ceremonyKey(id)).Bytes()
	if err != nil {
		return ceremony{}, errKeyFailed
	}
	var c ceremony
	if json.Unmarshal(raw, &c) != nil || c.Kind != kind || c.DeviceID != dev.ID {
		return ceremony{}, errKeyFailed
	}
	return c, nil
}

// parseAssertion reads a credential assertion JSON (navigator.credentials.get
// shape, which the desktop builds from its CTAP2 response).
func parseAssertion(raw json.RawMessage) (*protocol.ParsedCredentialAssertionData, error) {
	return protocol.ParseCredentialRequestResponseBody(io.NopCloser(bytes.NewReader(raw)))
}

func parseAttestation(raw json.RawMessage) (*protocol.ParsedCredentialCreationData, error) {
	return protocol.ParseCredentialCreationResponseBody(io.NopCloser(bytes.NewReader(raw)))
}

// ---------- login ----------

// BeginLogin starts a security-key sign-in for the device's operator.
func (s *Service) BeginLogin(ctx context.Context, dev Device) (*protocol.CredentialAssertion, string, error) {
	u, _, status, err := s.loadOpsUser(ctx, dev.UserID)
	if err != nil {
		return nil, "", err
	}
	if status != "active" || len(u.creds) == 0 {
		return nil, "", errOperatorState
	}
	opts, sess, err := s.wa.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", err
	}
	id, err := s.putCeremony(ctx, ceremony{Kind: "login", UserID: u.id, DeviceID: dev.ID, Session: *sess})
	return opts, id, err
}

// FinishLogin verifies the assertion and starts a device-bound session.
func (s *Service) FinishLogin(ctx context.Context, dev Device, ceremonyID string, assertion json.RawMessage, ip string) (string, Operator, error) {
	c, err := s.takeCeremony(ctx, ceremonyID, "login", dev)
	if err != nil {
		return "", Operator{}, err
	}
	u, role, status, err := s.loadOpsUser(ctx, c.UserID)
	if err != nil {
		return "", Operator{}, err
	}
	if status != "active" {
		return "", Operator{}, errOperatorState
	}
	parsed, err := parseAssertion(assertion)
	if err != nil {
		return "", Operator{}, errKeyFailed
	}
	cred, err := s.wa.ValidateLogin(u, c.Session, parsed)
	if err != nil {
		return "", Operator{}, errKeyFailed
	}
	if err := s.saveCredentialUse(ctx, u.id, cred); err != nil {
		return "", Operator{}, err
	}
	token := "opss_" + crypto.NewToken()
	sid := ids.New()
	if _, err := s.d.Platform.Exec(ctx, `INSERT INTO ops_sessions (id, token_hash, ops_user_id, device_id, expires_at) VALUES ($1, $2, $3, $4, $5)`,
		sid, crypto.HashToken(token), u.id, dev.ID, s.now().Add(s.cfg.SessionTTL)); err != nil {
		return "", Operator{}, err
	}
	if _, err := s.d.Platform.Exec(ctx, `UPDATE ops_users SET last_login_at = now() WHERE id = $1`, u.id); err != nil {
		return "", Operator{}, err
	}
	return token, Operator{UserID: u.id, Email: u.email, Name: u.name, Role: role, DeviceID: dev.ID, SessionID: sid}, nil
}

func (s *Service) saveCredentialUse(ctx context.Context, userID uuid.UUID, cred *webauthn.Credential) error {
	if cred.Authenticator.CloneWarning {
		return errs.Forbidden("ops_key_cloned", "This security key's signature counter went backwards: it may be cloned. Contact a superadmin.")
	}
	raw, _ := json.Marshal(cred)
	_, err := s.d.Platform.Exec(ctx, `UPDATE ops_webauthn_credentials SET credential = $3, last_used_at = now() WHERE id = $1 AND ops_user_id = $2`,
		base64.RawURLEncoding.EncodeToString(cred.ID), userID, raw)
	return err
}

// Session resolves a bearer token for the device presenting it.
func (s *Service) Session(ctx context.Context, dev Device, token string) (Operator, error) {
	if !strings.HasPrefix(token, "opss_") {
		return Operator{}, errAuth
	}
	var o Operator
	var status string
	var lastSeen time.Time
	err := s.d.Platform.QueryRow(ctx, `SELECT se.id, se.device_id, se.last_seen_at, u.id, u.email::text, u.name, u.role, u.status
		FROM ops_sessions se JOIN ops_users u ON u.id = se.ops_user_id
		WHERE se.token_hash = $1 AND se.revoked_at IS NULL AND se.expires_at > now()`, crypto.HashToken(token)).
		Scan(&o.SessionID, &o.DeviceID, &lastSeen, &o.UserID, &o.Email, &o.Name, &o.Role, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return Operator{}, errAuth
	}
	if err != nil {
		return Operator{}, err
	}
	// Bound to the device it was created on: a stolen token is useless elsewhere.
	if o.DeviceID != dev.ID || status != "active" || s.now().Sub(lastSeen) > s.cfg.IdleTTL {
		return Operator{}, errAuth
	}
	if s.now().Sub(lastSeen) > time.Minute {
		_, _ = s.d.Platform.Exec(ctx, `UPDATE ops_sessions SET last_seen_at = now() WHERE id = $1`, o.SessionID)
	}
	return o, nil
}

func (s *Service) Logout(ctx context.Context, o Operator) error {
	_, err := s.d.Platform.Exec(ctx, `UPDATE ops_sessions SET revoked_at = now() WHERE id = $1`, o.SessionID)
	return err
}

// ---------- first security key (setup code) ----------

// BeginRegister starts registering a security key with the one-time setup
// code from opsctl or a superadmin. The device must belong to that operator.
func (s *Service) BeginRegister(ctx context.Context, dev Device, code string) (*protocol.CredentialCreation, string, error) {
	if err := s.checkSetupCode(ctx, dev.UserID, code); err != nil {
		return nil, "", err
	}
	u, _, _, err := s.loadOpsUser(ctx, dev.UserID)
	if err != nil {
		return nil, "", err
	}
	opts, sess, err := s.wa.BeginRegistration(u, webauthn.WithAuthenticatorSelection(protocolSelection(s.cfg.AllowSoftwareKeys)),
		webauthn.WithExclusions(webauthn.Credentials(u.creds).CredentialDescriptors()))
	if err != nil {
		return nil, "", err
	}
	id, err := s.putCeremony(ctx, ceremony{Kind: "register", UserID: u.id, DeviceID: dev.ID, Session: *sess})
	return opts, id, err
}

func (s *Service) checkSetupCode(ctx context.Context, userID uuid.UUID, code string) error {
	var hash []byte
	var exp *time.Time
	err := s.d.Platform.QueryRow(ctx, `SELECT setup_code_hash, setup_expires_at FROM ops_users WHERE id = $1 AND status <> 'disabled'`, userID).
		Scan(&hash, &exp)
	if err != nil || hash == nil || exp == nil || s.now().After(*exp) || subtle.ConstantTimeCompare(hash, crypto.HashToken(strings.TrimSpace(code))) != 1 {
		return errSetupCode
	}
	return nil
}

// FinishRegister stores the key, consumes the setup code and activates the operator.
// software says the key is the desktop app's software key. The app declares
// it (attestation is "none" for both kinds); registering at all needs an
// enrolled device and a setup code.
func (s *Service) FinishRegister(ctx context.Context, dev Device, ceremonyID, code, name string, software bool, attestation json.RawMessage) error {
	if software && !s.cfg.AllowSoftwareKeys {
		return errSoftwareKeys
	}
	kind := keyHardware
	if software {
		kind = keySoftware
	}
	c, err := s.takeCeremony(ctx, ceremonyID, "register", dev)
	if err != nil {
		return err
	}
	if err := s.checkSetupCode(ctx, c.UserID, code); err != nil {
		return err
	}
	u, _, _, err := s.loadOpsUser(ctx, c.UserID)
	if err != nil {
		return err
	}
	parsed, err := parseAttestation(attestation)
	if err != nil {
		return errKeyFailed
	}
	cred, err := s.wa.CreateCredential(u, c.Session, parsed)
	if err != nil {
		return errKeyFailed
	}
	raw, _ := json.Marshal(cred)
	if strings.TrimSpace(name) == "" {
		name = map[string]string{keyHardware: "Security key", keySoftware: "Software key"}[kind]
	}
	return pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO ops_webauthn_credentials (id, ops_user_id, name, credential, kind) VALUES ($1, $2, $3, $4, $5)`,
			base64.RawURLEncoding.EncodeToString(cred.ID), u.id, name, raw, kind); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE ops_users SET setup_code_hash = NULL, setup_expires_at = NULL, status = 'active', version = version + 1
			WHERE id = $1`, u.id)
		return err
	})
}

// ---------- re-auth for destructive actions ----------

// BeginReauth starts a fresh touch for one action ("stores.freeze:<id>").
func (s *Service) BeginReauth(ctx context.Context, o Operator, dev Device, action string) (*protocol.CredentialAssertion, string, error) {
	if action == "" || len(action) > 200 {
		return nil, "", errs.Invalid("invalid_action", "Say which action this confirms.")
	}
	u, _, _, err := s.loadOpsUser(ctx, o.UserID)
	if err != nil {
		return nil, "", err
	}
	opts, sess, err := s.wa.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", err
	}
	id, err := s.putCeremony(ctx, ceremony{Kind: "reauth", UserID: u.id, DeviceID: dev.ID, Action: action, Session: *sess})
	return opts, id, err
}

// FinishReauth returns a single-use token for exactly that action.
func (s *Service) FinishReauth(ctx context.Context, o Operator, dev Device, ceremonyID string, assertion json.RawMessage) (string, string, error) {
	c, err := s.takeCeremony(ctx, ceremonyID, "reauth", dev)
	if err != nil || c.UserID != o.UserID {
		return "", "", errKeyFailed
	}
	u, _, _, err := s.loadOpsUser(ctx, o.UserID)
	if err != nil {
		return "", "", err
	}
	parsed, err := parseAssertion(assertion)
	if err != nil {
		return "", "", errKeyFailed
	}
	cred, err := s.wa.ValidateLogin(u, c.Session, parsed)
	if err != nil {
		return "", "", errKeyFailed
	}
	if err := s.saveCredentialUse(ctx, u.id, cred); err != nil {
		return "", "", err
	}
	token := "opsr_" + crypto.NewToken()
	_, err = s.d.Platform.Exec(ctx, `INSERT INTO ops_reauth_tokens (token_hash, session_id, action, expires_at) VALUES ($1, $2, $3, $4)`,
		crypto.HashToken(token), o.SessionID, c.Action, s.now().Add(s.cfg.ReauthTTL))
	return token, c.Action, err
}

// consumeReauth spends the request's re-auth token on action.
func (s *Service) consumeReauth(ctx context.Context, o Operator, r *http.Request, action string) error {
	token := r.Header.Get("X-Ops-Reauth")
	if token == "" {
		return errReauth
	}
	tag, err := s.d.Platform.Exec(ctx, `UPDATE ops_reauth_tokens SET used_at = now()
		WHERE token_hash = $1 AND session_id = $2 AND action = $3 AND used_at IS NULL AND expires_at > now()`,
		crypto.HashToken(token), o.SessionID, action)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errReauth
	}
	return nil
}
