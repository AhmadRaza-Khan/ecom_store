package oauth

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/ory/fosite"
	"github.com/ory/fosite/handler/openid"
	"github.com/ory/fosite/token/jwt"
)

// Session is what fosite stores with every grant and turns into tokens.
// Store/staff authorization is deliberately NOT in tokens (specs 01 §3): it is
// checked per request, so removing staff access is immediate.
type Session struct {
	*openid.DefaultSession `json:"oidc"`

	UserID    uuid.UUID `json:"uid,omitempty"`
	SessionID uuid.UUID `json:"sid,omitempty"` // accounts login session
	AuthTime  time.Time `json:"auth_time"`
	AMR       []string  `json:"amr,omitempty"`
	ClientID  string    `json:"client_id"`
}

func newSession() *Session {
	return &Session{DefaultSession: &openid.DefaultSession{
		Claims:  &jwt.IDTokenClaims{},
		Headers: &jwt.Headers{},
	}}
}

// GetJWTClaims builds access-token claims (RFC 9068 + our sid/auth_time/amr).
// fosite adds iss, aud, exp, iat, jti and scope.
func (s *Session) GetJWTClaims() jwt.JWTClaimsContainer {
	extra := map[string]any{"client_id": s.ClientID}
	if s.SessionID != uuid.Nil {
		extra["sid"] = s.SessionID.String()
		extra["auth_time"] = s.AuthTime.Unix()
		extra["amr"] = s.AMR
	}
	return &jwt.JWTClaims{Subject: s.Subject, Extra: extra}
}

func (s *Session) GetJWTHeader() *jwt.Headers {
	return &jwt.Headers{Extra: map[string]any{"typ": "at+jwt"}}
}

// Clone deep-copies through JSON (the session holds only JSON-safe data).
func (s *Session) Clone() fosite.Session {
	if s == nil {
		return nil
	}
	raw, err := json.Marshal(s)
	if err != nil {
		panic("oauth: clone session: " + err.Error())
	}
	c := newSession()
	if err := json.Unmarshal(raw, c); err != nil {
		panic("oauth: clone session: " + err.Error())
	}
	return c
}
