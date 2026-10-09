package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ory/fosite"
	"github.com/ory/fosite/handler/openid"

	"github.com/sooquna/sooquna/internal/oauth/oauthdb"
)

// Form fields kept with stored requests. Everything else (client secrets, PKCE
// verifiers, passwords, refresh tokens) is dropped before storage.
var storedFormFields = []string{
	"redirect_uri", "scope", "nonce", "state", "response_type", "response_mode",
	"code_challenge", "code_challenge_method", "audience", "prompt", "max_age",
}

// storedRequest is the JSON form of a fosite requester.
type storedRequest struct {
	ID                string          `json:"id"`
	RequestedAt       time.Time       `json:"requested_at"`
	ClientID          string          `json:"client_id"`
	RequestedScope    []string        `json:"requested_scope"`
	GrantedScope      []string        `json:"granted_scope"`
	RequestedAudience []string        `json:"requested_audience"`
	GrantedAudience   []string        `json:"granted_audience"`
	Form              url.Values      `json:"form"`
	Session           json.RawMessage `json:"session"`
	// Authorize requests only (PAR).
	ResponseTypes []string `json:"response_types,omitempty"`
	RedirectURI   string   `json:"redirect_uri,omitempty"`
	State         string   `json:"state,omitempty"`
	ResponseMode  string   `json:"response_mode,omitempty"`
	DefaultMode   string   `json:"default_response_mode,omitempty"`
}

func encodeRequest(r fosite.Requester) ([]byte, error) {
	sess, err := json.Marshal(r.GetSession())
	if err != nil {
		return nil, err
	}
	sr := storedRequest{
		ID: r.GetID(), RequestedAt: r.GetRequestedAt(), ClientID: r.GetClient().GetID(),
		RequestedScope: r.GetRequestedScopes(), GrantedScope: r.GetGrantedScopes(),
		RequestedAudience: r.GetRequestedAudience(), GrantedAudience: r.GetGrantedAudience(),
		Form: r.Sanitize(storedFormFields).GetRequestForm(), Session: sess,
	}
	if ar, ok := r.(fosite.AuthorizeRequester); ok {
		sr.ResponseTypes = ar.GetResponseTypes()
		if u := ar.GetRedirectURI(); u != nil {
			sr.RedirectURI = u.String()
		}
		sr.State = ar.GetState()
		sr.ResponseMode = string(ar.GetResponseMode())
		sr.DefaultMode = string(ar.GetDefaultResponseMode())
	}
	return json.Marshal(sr)
}

func (s *Store) decodeRequest(ctx context.Context, raw []byte, session fosite.Session) (*fosite.Request, *storedRequest, error) {
	var sr storedRequest
	if err := json.Unmarshal(raw, &sr); err != nil {
		return nil, nil, err
	}
	client, err := s.GetClient(ctx, sr.ClientID)
	if err != nil {
		return nil, nil, err
	}
	if session == nil {
		session = newSession()
	}
	if err := json.Unmarshal(sr.Session, session); err != nil {
		return nil, nil, err
	}
	return &fosite.Request{
		ID: sr.ID, RequestedAt: sr.RequestedAt, Client: client,
		RequestedScope: sr.RequestedScope, GrantedScope: sr.GrantedScope,
		RequestedAudience: sr.RequestedAudience, GrantedAudience: sr.GrantedAudience,
		Form: sr.Form, Session: session,
	}, &sr, nil
}

// ReuseHandler is told when a rotated refresh token is presented again: the
// family is revoked by fosite; the login session must be killed and the user
// warned (specs 01 §3).
type ReuseHandler func(ctx context.Context, userID, sessionID uuid.UUID, clientID string)

// Store implements fosite's storage interfaces on Postgres (sooquna_platform pool).
type Store struct {
	pool            *pgxpool.Pool
	onReuse         ReuseHandler
	refreshAbsolute time.Duration
}

func NewStore(pool *pgxpool.Pool, refreshAbsolute time.Duration, onReuse ReuseHandler) *Store {
	return &Store{pool: pool, onReuse: onReuse, refreshAbsolute: refreshAbsolute}
}

type txKey struct{}

func (s *Store) q(ctx context.Context) *oauthdb.Queries {
	if tx, ok := ctx.Value(txKey{}).(pgx.Tx); ok {
		return oauthdb.New(tx)
	}
	return oauthdb.New(s.pool)
}

// storage.Transactional: fosite wraps multi-write steps (e.g. refresh rotation).
func (s *Store) BeginTX(ctx context.Context) (context.Context, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, txKey{}, tx), nil
}

func (s *Store) Commit(ctx context.Context) error {
	tx, ok := ctx.Value(txKey{}).(pgx.Tx)
	if !ok {
		return errors.New("oauth: commit without transaction")
	}
	return tx.Commit(ctx)
}

func (s *Store) Rollback(ctx context.Context) error {
	tx, ok := ctx.Value(txKey{}).(pgx.Tx)
	if !ok {
		return errors.New("oauth: rollback without transaction")
	}
	return tx.Rollback(ctx)
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return fosite.ErrNotFound
	}
	return err
}

func expiry(r fosite.Requester, t fosite.TokenType, fallback time.Duration) time.Time {
	if e := r.GetSession().GetExpiresAt(t); !e.IsZero() {
		return e
	}
	return time.Now().Add(fallback)
}

// ---------- clients ----------

func (s *Store) GetClient(ctx context.Context, id string) (fosite.Client, error) {
	row, err := s.q(ctx).GetClient(ctx, id)
	if err != nil {
		return nil, notFound(err)
	}
	return clientFromRow(row), nil
}

func (s *Store) ClientAssertionJWTValid(ctx context.Context, jti string) error {
	used, err := s.q(ctx).JTIExists(ctx, jti)
	if err != nil {
		return err
	}
	if used {
		return fosite.ErrJTIKnown
	}
	return nil
}

func (s *Store) SetClientAssertionJWT(ctx context.Context, jti string, exp time.Time) error {
	return s.q(ctx).InsertJTI(ctx, oauthdb.InsertJTIParams{Jti: jti, ExpiresAt: exp})
}

// ---------- authorization codes ----------

func (s *Store) CreateAuthorizeCodeSession(ctx context.Context, sig string, r fosite.Requester) error {
	raw, err := encodeRequest(r)
	if err != nil {
		return err
	}
	return s.q(ctx).CreateAuthCode(ctx, oauthdb.CreateAuthCodeParams{
		Signature: sig, RequestID: r.GetID(), Request: raw, ExpiresAt: expiry(r, fosite.AuthorizeCode, 10*time.Minute),
	})
}

func (s *Store) GetAuthorizeCodeSession(ctx context.Context, sig string, session fosite.Session) (fosite.Requester, error) {
	row, err := s.q(ctx).GetAuthCode(ctx, sig)
	if err != nil {
		return nil, notFound(err)
	}
	req, _, err := s.decodeRequest(ctx, row.Request, session)
	if err != nil {
		return nil, err
	}
	if !row.Active {
		return req, fosite.ErrInvalidatedAuthorizeCode // fosite then revokes tokens issued from it
	}
	return req, nil
}

func (s *Store) InvalidateAuthorizeCodeSession(ctx context.Context, sig string) error {
	return s.q(ctx).InvalidateAuthCode(ctx, sig)
}

// ---------- access tokens ----------

func (s *Store) CreateAccessTokenSession(ctx context.Context, sig string, r fosite.Requester) error {
	raw, err := encodeRequest(r)
	if err != nil {
		return err
	}
	return s.q(ctx).CreateAccessToken(ctx, oauthdb.CreateAccessTokenParams{
		Signature: sig, RequestID: r.GetID(), Request: raw, ExpiresAt: expiry(r, fosite.AccessToken, time.Hour),
	})
}

func (s *Store) GetAccessTokenSession(ctx context.Context, sig string, session fosite.Session) (fosite.Requester, error) {
	row, err := s.q(ctx).GetAccessToken(ctx, sig)
	if err != nil {
		return nil, notFound(err)
	}
	req, _, err := s.decodeRequest(ctx, row.Request, session)
	return req, err
}

func (s *Store) DeleteAccessTokenSession(ctx context.Context, sig string) error {
	return s.q(ctx).DeleteAccessToken(ctx, sig)
}

func (s *Store) RevokeAccessToken(ctx context.Context, requestID string) error {
	return s.q(ctx).DeleteAccessTokensByRequestID(ctx, requestID)
}

// ---------- refresh tokens ----------

func (s *Store) CreateRefreshTokenSession(ctx context.Context, sig, accessSig string, r fosite.Requester) error {
	raw, err := encodeRequest(r)
	if err != nil {
		return err
	}
	q := s.q(ctx)
	// The absolute lifetime is anchored to the family's first token.
	absolute, err := q.FamilyAbsoluteExpiry(ctx, r.GetID())
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if absolute.IsZero() {
		absolute = time.Now().Add(s.refreshAbsolute)
	}
	p := oauthdb.CreateRefreshTokenParams{
		Signature: sig, RequestID: r.GetID(), AccessSignature: accessSig, Request: raw,
		ClientID: r.GetClient().GetID(), ExpiresAt: expiry(r, fosite.RefreshToken, 30*24*time.Hour),
		AbsoluteExpiresAt: absolute,
	}
	if sess, ok := r.GetSession().(*Session); ok {
		if sess.UserID != uuid.Nil {
			p.UserID = &sess.UserID
		}
		if sess.SessionID != uuid.Nil {
			p.SessionID = &sess.SessionID
		}
	}
	return q.CreateRefreshToken(ctx, p)
}

// GetRefreshTokenSession distinguishes three states of a stored token:
//   - active: normal refresh
//   - rotated (inactive, not revoked): REUSE. Returning ErrInactiveToken makes
//     fosite revoke the family; we additionally end the login session.
//   - revoked or past its absolute lifetime: plain invalid_grant.
func (s *Store) GetRefreshTokenSession(ctx context.Context, sig string, session fosite.Session) (fosite.Requester, error) {
	row, err := s.q(ctx).GetRefreshToken(ctx, sig)
	if err != nil {
		return nil, notFound(err)
	}
	if row.RevokedAt != nil || time.Now().After(row.AbsoluteExpiresAt) {
		return nil, fosite.ErrNotFound
	}
	req, _, err := s.decodeRequest(ctx, row.Request, session)
	if err != nil {
		return nil, err
	}
	if !row.Active {
		if s.onReuse != nil && row.UserID != nil {
			var sid uuid.UUID
			if row.SessionID != nil {
				sid = *row.SessionID
			}
			s.onReuse(context.WithoutCancel(ctx), *row.UserID, sid, row.ClientID)
		}
		return req, fosite.ErrInactiveToken
	}
	return req, nil
}

func (s *Store) DeleteRefreshTokenSession(ctx context.Context, sig string) error {
	// Kept (inactive) rather than deleted so a later replay is still recognised.
	row, err := s.q(ctx).GetRefreshToken(ctx, sig)
	if err != nil {
		return notFound(err)
	}
	return s.q(ctx).RevokeRefreshFamily(ctx, row.RequestID)
}

func (s *Store) RotateRefreshToken(ctx context.Context, requestID, _ string) error {
	return s.q(ctx).RotateRefreshTokens(ctx, requestID)
}

func (s *Store) RevokeRefreshToken(ctx context.Context, requestID string) error {
	return s.q(ctx).RevokeRefreshFamily(ctx, requestID)
}

func (s *Store) RevokeRefreshTokenMaybeGracePeriod(ctx context.Context, requestID, _ string) error {
	return s.RevokeRefreshToken(ctx, requestID)
}

// ---------- PKCE / OIDC / PAR ----------

func (s *Store) CreatePKCERequestSession(ctx context.Context, sig string, r fosite.Requester) error {
	raw, err := encodeRequest(r)
	if err != nil {
		return err
	}
	return s.q(ctx).CreatePKCE(ctx, oauthdb.CreatePKCEParams{Signature: sig, Request: raw, ExpiresAt: expiry(r, fosite.AuthorizeCode, 10*time.Minute)})
}

func (s *Store) GetPKCERequestSession(ctx context.Context, sig string, session fosite.Session) (fosite.Requester, error) {
	row, err := s.q(ctx).GetPKCE(ctx, sig)
	if err != nil {
		return nil, notFound(err)
	}
	req, _, err := s.decodeRequest(ctx, row.Request, session)
	return req, err
}

func (s *Store) DeletePKCERequestSession(ctx context.Context, sig string) error {
	return s.q(ctx).DeletePKCE(ctx, sig)
}

func (s *Store) CreateOpenIDConnectSession(ctx context.Context, code string, r fosite.Requester) error {
	raw, err := encodeRequest(r)
	if err != nil {
		return err
	}
	return s.q(ctx).CreateOIDC(ctx, oauthdb.CreateOIDCParams{Signature: code, Request: raw, ExpiresAt: expiry(r, fosite.AuthorizeCode, 10*time.Minute)})
}

func (s *Store) GetOpenIDConnectSession(ctx context.Context, code string, r fosite.Requester) (fosite.Requester, error) {
	row, err := s.q(ctx).GetOIDC(ctx, code)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, openid.ErrNoSessionFound
	}
	if err != nil {
		return nil, err
	}
	req, _, err := s.decodeRequest(ctx, row.Request, r.GetSession())
	return req, err
}

func (s *Store) DeleteOpenIDConnectSession(ctx context.Context, code string) error {
	return s.q(ctx).DeleteOIDC(ctx, code)
}

func (s *Store) CreatePARSession(ctx context.Context, requestURI string, r fosite.AuthorizeRequester) error {
	raw, err := encodeRequest(r)
	if err != nil {
		return err
	}
	return s.q(ctx).CreatePAR(ctx, oauthdb.CreatePARParams{RequestUri: requestURI, Request: raw, ExpiresAt: time.Now().Add(5 * time.Minute)})
}

func (s *Store) GetPARSession(ctx context.Context, requestURI string) (fosite.AuthorizeRequester, error) {
	row, err := s.q(ctx).GetPAR(ctx, requestURI)
	if err != nil {
		return nil, notFound(err)
	}
	req, sr, err := s.decodeRequest(ctx, row.Request, nil)
	if err != nil {
		return nil, err
	}
	ar := &fosite.AuthorizeRequest{
		ResponseTypes: sr.ResponseTypes, State: sr.State,
		ResponseMode: fosite.ResponseModeType(sr.ResponseMode), DefaultResponseMode: fosite.ResponseModeType(sr.DefaultMode),
		HandledResponseTypes: fosite.Arguments{}, Request: *req,
	}
	if sr.RedirectURI != "" {
		if ar.RedirectURI, err = url.Parse(sr.RedirectURI); err != nil {
			return nil, fmt.Errorf("oauth: stored redirect uri: %w", err)
		}
	}
	return ar, nil
}

// DeletePARSession is called by fosite as soon as the request_uri is read, but
// the browser may first be sent to the login page and come back with the same
// request_uri. The server consumes it explicitly (ConsumePAR) once the
// authorization succeeds; until then it is bounded by its 5 minute expiry.
func (s *Store) DeletePARSession(context.Context, string) error { return nil }

func (s *Store) ConsumePAR(ctx context.Context, requestURI string) error {
	return s.q(ctx).DeletePAR(ctx, requestURI)
}

// ---------- revocation by login session / user (identity.TokenRevoker) ----------

// RevokeSessionTokens revokes every refresh-token family bound to the login
// sessions, and their access-token records. JWT access tokens already issued
// stay valid until expiry (<= 15 min), as specified.
func (s *Store) RevokeSessionTokens(ctx context.Context, sessionIDs ...uuid.UUID) error {
	q := s.q(ctx)
	for _, id := range sessionIDs {
		families, err := q.RevokeRefreshFamiliesBySession(ctx, &id)
		if err != nil {
			return err
		}
		for _, f := range families {
			if err := q.DeleteAccessTokensByRequestID(ctx, f); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) RevokeUserTokens(ctx context.Context, userID uuid.UUID) error {
	q := s.q(ctx)
	families, err := q.RevokeRefreshFamiliesByUser(ctx, &userID)
	if err != nil {
		return err
	}
	for _, f := range families {
		if err := q.DeleteAccessTokensByRequestID(ctx, f); err != nil {
			return err
		}
	}
	return nil
}
