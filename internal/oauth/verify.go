package oauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/otel"
)

var errInvalidToken = errors.New("oauth: invalid token")

type tokenClaims struct {
	jwt.Claims
	ClientID string   `json:"client_id"`
	Scope    string   `json:"scope"`
	SID      string   `json:"sid"`
	AuthTime int64    `json:"auth_time"`
	AMR      []string `json:"amr"`
}

// verifyJWT checks the ES256 signature against our active keys. Callers check
// issuer/audience/expiry as appropriate.
func (s *Server) verifyJWT(ctx context.Context, token string, checkExpiry bool) (tokenClaims, error) {
	return verifyWith(ctx, s.keys, s.cfg.Issuer, token, checkExpiry)
}

func verifyWith(ctx context.Context, keys *KeyManager, issuer, token string, checkExpiry bool) (tokenClaims, error) {
	var c tokenClaims
	tok, err := jwt.ParseSigned(token, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(tok.Headers) != 1 {
		return c, errInvalidToken
	}
	pub, ok := keys.PublicKey(ctx, tok.Headers[0].KeyID)
	if !ok {
		return c, errInvalidToken
	}
	if err := tok.Claims(pub, &c); err != nil {
		return c, errInvalidToken
	}
	expected := jwt.Expected{Issuer: issuer}
	if checkExpiry {
		if err := c.ValidateWithLeeway(expected, 30*time.Second); err != nil {
			return c, errInvalidToken
		}
	} else if c.Issuer != issuer {
		return c, errInvalidToken
	}
	return c, nil
}

// Principal is the authenticated caller of api.sooquna.com.
type Principal struct {
	Subject   string
	UserID    uuid.UUID // zero for client_credentials (custom app) tokens
	SessionID uuid.UUID
	ClientID  string
	Scopes    []string
	AuthTime  time.Time
	AMR       []string
}

func (p Principal) HasScope(s string) bool { return slices.Contains(p.Scopes, s) }

type principalKey struct{}

// PrincipalFrom returns the request's authenticated principal.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// WithPrincipal is for tests of downstream handlers.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// Verifier validates access tokens for a resource server (api.sooquna.com).
type Verifier struct {
	keys     *KeyManager
	issuer   string
	audience string
	log      *slog.Logger
}

func NewVerifier(keys *KeyManager, issuer, audience string, log *slog.Logger) *Verifier {
	return &Verifier{keys: keys, issuer: issuer, audience: audience, log: log}
}

// Verify parses and validates an access token: signature, issuer, expiry,
// audience and the at+jwt type (so ID tokens are never accepted as access tokens).
func (v *Verifier) Verify(ctx context.Context, token string) (Principal, error) {
	tok, err := jwt.ParseSigned(token, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(tok.Headers) != 1 {
		return Principal{}, errInvalidToken
	}
	if typ, _ := tok.Headers[0].ExtraHeaders[jose.HeaderType].(string); !strings.EqualFold(typ, "at+jwt") {
		return Principal{}, errInvalidToken
	}
	c, err := verifyWith(ctx, v.keys, v.issuer, token, true)
	if err != nil {
		return Principal{}, err
	}
	if !slices.Contains(c.Audience, v.audience) {
		return Principal{}, errInvalidToken
	}
	p := Principal{Subject: c.Subject, ClientID: c.ClientID, Scopes: strings.Fields(c.Scope), AMR: c.AMR}
	if c.SID != "" {
		if p.UserID, err = uuid.Parse(c.Subject); err != nil {
			return Principal{}, errInvalidToken
		}
		if p.SessionID, err = uuid.Parse(c.SID); err != nil {
			return Principal{}, errInvalidToken
		}
		p.AuthTime = time.Unix(c.AuthTime, 0)
	}
	return p, nil
}

// Authenticate requires a valid bearer access token carrying all scopes.
func (v *Verifier) Authenticate(scopes ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || raw == "" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="sooquna"`)
				httpx.WriteError(w, r, errs.Unauthenticated("missing_token", "Authentication required."))
				return
			}
			p, err := v.Verify(r.Context(), strings.TrimSpace(raw))
			if err != nil {
				w.Header().Set("WWW-Authenticate", `Bearer realm="sooquna", error="invalid_token"`)
				httpx.WriteError(w, r, errs.Unauthenticated("invalid_token", "The access token is invalid or expired."))
				return
			}
			for _, sc := range scopes {
				if !p.HasScope(sc) {
					w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="sooquna", error="insufficient_scope", scope=%q`, strings.Join(scopes, " ")))
					httpx.WriteError(w, r, errs.Forbidden("insufficient_scope", "The access token lacks a required scope."))
					return
				}
			}
			ctx := otel.WithLogAttrs(r.Context(), slog.String("actor", p.Subject), slog.String("client_id", p.ClientID))
			next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, principalKey{}, p)))
		})
	}
}

// RequireRecentAuth enforces step-up for sensitive actions (specs 01 §2): the
// user authenticated within maxAge (and with MFA when requireMFA). Otherwise it
// answers per RFC 9470 so the client re-runs authorization with max_age/acr.
func RequireRecentAuth(maxAge time.Duration, requireMFA bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := PrincipalFrom(r.Context())
			if !ok || p.UserID == uuid.Nil {
				httpx.WriteError(w, r, errs.Unauthenticated("missing_token", "Authentication required."))
				return
			}
			fresh := time.Since(p.AuthTime) <= maxAge
			mfa := !requireMFA || slices.Contains(p.AMR, "mfa")
			if !fresh || !mfa {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(
					`Bearer realm="sooquna", error="insufficient_user_authentication", error_description="Re-authentication required", max_age=%s`,
					strconv.Itoa(int(maxAge.Seconds()))))
				httpx.WriteError(w, r, errs.Unauthenticated("step_up_required", "Please confirm your identity to continue."))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
