package identity

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/identity/identitydb"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// FederatedClaims are the verified ID-token claims from Google or Apple.
type FederatedClaims struct {
	Provider      string // "google" | "apple"
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
}

var ErrLinkRequired = errs.Conflict("account_exists_link_required",
	"An account with this email already exists. Sign in with your password, then connect this provider from your account settings.")

// LoginFederated signs in (or signs up) with a social identity.
//
// Linking rule: an existing account is linked automatically only when the
// provider asserts the email is verified AND the account's email is verified
// with us. Otherwise the user must sign in with their password first, which
// prevents takeover via an unverified provider address.
func (s *Service) LoginFederated(ctx context.Context, fc FederatedClaims, locale string, c Client, current *Session) (LoginResult, error) {
	if fc.Subject == "" || (fc.Provider != "google" && fc.Provider != "apple") {
		return LoginResult{}, errs.Invalid("invalid_identity", "Sign-in with this provider failed.")
	}
	ident, err := s.q.GetIdentity(ctx, identitydb.GetIdentityParams{Provider: fc.Provider, ProviderSubject: fc.Subject})
	switch {
	case err == nil:
		u, err := s.q.GetUserByID(ctx, ident.UserID)
		if err != nil {
			return LoginResult{}, errs.Internal(err)
		}
		return s.federatedFirstFactor(ctx, u, c, current)
	case !errors.Is(err, pgx.ErrNoRows):
		return LoginResult{}, errs.Internal(err)
	}

	email, err := NormalizeEmail(fc.Email)
	if err != nil {
		return LoginResult{}, errs.Invalid("email_required", "The provider did not share an email address.")
	}
	existing, err := s.q.GetUserByEmail(ctx, email)
	if err == nil {
		if !fc.EmailVerified || existing.EmailVerifiedAt == nil {
			return LoginResult{}, ErrLinkRequired
		}
		if err := s.q.CreateIdentity(ctx, identitydb.CreateIdentityParams{
			ID: ids.New(), UserID: existing.ID, Provider: fc.Provider, ProviderSubject: fc.Subject, Email: &email,
		}); err != nil {
			return LoginResult{}, errs.Internal(err)
		}
		s.audit(ctx, "auth.identity.linked", existing.ID, c, map[string]any{"provider": fc.Provider})
		return s.federatedFirstFactor(ctx, existing, c, current)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return LoginResult{}, errs.Internal(err)
	}

	// New account without a password.
	if err := s.screenSignup(ctx, email, c); err != nil {
		return LoginResult{}, err
	}
	var res LoginResult
	err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		p := identitydb.CreateUserParams{
			ID: ids.New(), Email: email, Name: truncate(strings.TrimSpace(fc.Name), 255),
			Locale: i18n.Negotiate(locale, ""), Timezone: "UTC",
		}
		if fc.EmailVerified {
			now := s.d.Clock.Now()
			p.EmailVerifiedAt = &now
		}
		u, err := q.CreateUser(ctx, p)
		if err != nil {
			if isUniqueViolation(err) {
				return ErrLinkRequired
			}
			return err
		}
		if err := q.CreateIdentity(ctx, identitydb.CreateIdentityParams{
			ID: ids.New(), UserID: u.ID, Provider: fc.Provider, ProviderSubject: fc.Subject, Email: &email,
		}); err != nil {
			return err
		}
		if !fc.EmailVerified {
			if err := s.sendVerification(ctx, tx, u); err != nil {
				return err
			}
		}
		res.User = u
		res.Session, res.Token, err = s.createSession(ctx, tx, u, []string{AMRFederated}, c, false)
		return err
	})
	if err != nil {
		return LoginResult{}, mapErr(err)
	}
	s.audit(ctx, "auth.signup", res.User.ID, c, map[string]any{"provider": fc.Provider})
	return res, nil
}

func (s *Service) federatedFirstFactor(ctx context.Context, u User, c Client, current *Session) (LoginResult, error) {
	if u.Status == identitydb.UserStatusSuspended {
		return LoginResult{}, ErrAccountSuspended
	}
	if u.Status != identitydb.UserStatusActive {
		return LoginResult{}, ErrInvalidCredentials
	}
	return s.afterFirstFactor(ctx, u, []string{AMRFederated}, c, current)
}

// LinkFederated connects a social identity to the signed-in account (step-up).
func (s *Service) LinkFederated(ctx context.Context, sess Session, fc FederatedClaims, c Client) error {
	if err := s.RequireRecentAuth(sess, false); err != nil {
		return err
	}
	err := s.q.CreateIdentity(ctx, identitydb.CreateIdentityParams{
		ID: ids.New(), UserID: sess.UserID, Provider: fc.Provider, ProviderSubject: fc.Subject, Email: nilIfEmpty(fc.Email),
	})
	if isUniqueViolation(err) {
		return errs.Conflict("identity_in_use", "This account is already connected to another Sooquna account.")
	}
	if err != nil {
		return errs.Internal(err)
	}
	s.audit(ctx, "auth.identity.linked", sess.UserID, c, map[string]any{"provider": fc.Provider})
	return nil
}

func (s *Service) ListIdentities(ctx context.Context, userID uuid.UUID) ([]identitydb.UserIdentity, error) {
	return s.q.ListIdentities(ctx, userID)
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
