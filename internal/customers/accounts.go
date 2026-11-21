package customers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math/big"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/customers/customersdb"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/storelinks"
)

// Storefront customer accounts (specs 01 §4, 10 §3). Everything here runs on
// the store's own domain with the store from the Host header; there is no
// staff actor, so authz checks do not apply (the session is the boundary).

const (
	SessionTTL     = 30 * 24 * time.Hour
	otpTTL         = 10 * time.Minute
	otpMaxAttempts = 5
	otpPerHour     = 5
	inviteTTL      = 30 * 24 * time.Hour
	resetTTL       = time.Hour
	minPassword    = 8
)

var (
	ErrAccountsDisabled = errs.Forbidden("accounts_disabled", "This store doesn't offer customer accounts.")
	ErrInvalidCode      = errs.Invalid("invalid_code", "That code is incorrect or has expired. Request a new one.")
	ErrInvalidLogin     = errs.Unauthenticated("invalid_credentials", "Email or password is incorrect.")
	ErrAccountDisabled  = errs.Forbidden("account_disabled", "This account is disabled. Contact the store for help.")
	ErrInvalidToken     = errs.Invalid("invalid_token", "This link is invalid or has expired.")
	ErrSignedOut        = errs.Unauthenticated("signed_out", "Sign in to continue.")
)

// Client is the buyer's connection (rate limits, session records).
type Client struct {
	IP        netip.Addr
	UserAgent string
}

// ---------- settings ----------

type AccountSettings struct {
	Accounts    string `json:"accounts"`     // disabled | optional | required
	LoginMethod string `json:"login_method"` // passwordless | classic
	Version     int32  `json:"version"`
	// PhoneLogin: a code on WhatsApp can sign in too (passwordless, the
	// store's number connected and the code template approved).
	PhoneLogin bool `json:"phone_login"`
}

func (s *Service) settings(ctx context.Context, tx db.TenantTx) (customersdb.CustomerSetting, error) {
	q := customersdb.New(tx)
	if err := q.EnsureCustomerSettings(ctx, tx.StoreID()); err != nil {
		return customersdb.CustomerSetting{}, err
	}
	return q.GetCustomerSettings(ctx, tx.StoreID())
}

func settingsView(c customersdb.CustomerSetting) AccountSettings {
	return AccountSettings{Accounts: c.Accounts, LoginMethod: c.LoginMethod, Version: c.Version}
}

// AccountSettings is public to the storefront (which pages to show) and to staff.
func (s *Service) AccountSettings(ctx context.Context) (AccountSettings, error) {
	var out AccountSettings
	err := s.inStore(ctx, func(tx db.TenantTx, _ *customersdb.Queries) error {
		c, err := s.settings(ctx, tx)
		out = settingsView(c)
		out.PhoneLogin = err == nil && s.phoneLoginOn(ctx, tx, c)
		return err
	})
	return out, err
}

func (s *Service) UpdateAccountSettings(ctx context.Context, in AccountSettings) (AccountSettings, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return AccountSettings{}, err
	}
	if !contains([]string{"disabled", "optional", "required"}, in.Accounts) {
		return AccountSettings{}, fieldErr("accounts", "invalid", "Choose disabled, optional or required.")
	}
	if !contains([]string{"passwordless", "classic"}, in.LoginMethod) {
		return AccountSettings{}, fieldErr("login_method", "invalid", "Choose passwordless or classic.")
	}
	var out AccountSettings
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		cur, err := s.settings(ctx, tx)
		if err != nil {
			return err
		}
		c, err := q.UpdateCustomerSettings(ctx, customersdb.UpdateCustomerSettingsParams{StoreID: tx.StoreID(), Accounts: in.Accounts,
			LoginMethod: in.LoginMethod, Version: in.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "These settings were changed by someone else. Reload to see their changes.")
		}
		if err != nil {
			return err
		}
		out = settingsView(c)
		return audit.Write(ctx, tx, audit.Entry{Action: "customer_settings.updated", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Changes: audit.Diff(settingsView(cur), out)})
	})
	return out, err
}

func (s *Service) accountsOn(ctx context.Context, tx db.TenantTx) (customersdb.CustomerSetting, error) {
	c, err := s.settings(ctx, tx)
	if err != nil {
		return c, err
	}
	if c.Accounts == "disabled" {
		return c, ErrAccountsDisabled
	}
	return c, nil
}

func realm(storeID uuid.UUID) string { return "customer:" + storeID.String() }

func (s *Service) throttled(ctx context.Context, ident string, c Client) error {
	wait, err := s.throttle.Wait(ctx, realm(current(ctx).ID), ident, c.IP.String())
	if err != nil {
		return err
	}
	if wait > 0 {
		return errs.RateLimited("too_many_attempts", "Too many attempts. Try again in a few minutes.", wait)
	}
	return nil
}

func (s *Service) failed(ctx context.Context, ident string, c Client) {
	if _, err := s.throttle.Failure(ctx, realm(current(ctx).ID), ident, c.IP.String()); err != nil {
		s.log.WarnContext(ctx, "customer login throttle", "error", err)
	}
}

// ---------- sessions ----------

// Session is a signed-in buyer.
type Session struct {
	ID         uuid.UUID `json:"-"`
	CustomerID uuid.UUID `json:"customer_id"`
	Token      string    `json:"-"` // set once, at sign-in (the cookie value)
	ExpiresAt  time.Time `json:"expires_at"`
}

func sessionKey(storeID uuid.UUID, hash []byte) string {
	return cache.ForStore(storeID).Key("csess", hex.EncodeToString(hash))
}

func (s *Service) startSession(ctx context.Context, tx db.TenantTx, customerID uuid.UUID, c Client) (Session, error) {
	token := crypto.NewToken()
	hash := crypto.HashToken(token)
	var ip *netip.Addr
	if c.IP.IsValid() {
		ip = &c.IP
	}
	row, err := customersdb.New(tx).InsertSession(ctx, customersdb.InsertSessionParams{StoreID: tx.StoreID(), ID: ids.New(), CustomerID: customerID,
		TokenHash: hash, Ip: ip, UserAgent: identity.SummarizeUserAgent(c.UserAgent), ExpiresAt: time.Now().Add(SessionTTL)})
	if err != nil {
		return Session{}, err
	}
	// Cached for fast lookups; Postgres stays the source of truth.
	if err := s.rc.Set(ctx, sessionKey(tx.StoreID(), hash), row.ID.String()+"|"+customerID.String(), SessionTTL).Err(); err != nil {
		s.log.WarnContext(ctx, "cache customer session", "error", err)
	}
	return Session{ID: row.ID, CustomerID: customerID, Token: token, ExpiresAt: row.ExpiresAt}, nil
}

func (s *Service) revokeSessions(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, customerID uuid.UUID) error {
	hashes, err := q.RevokeCustomerSessions(ctx, customerID)
	if err != nil {
		return err
	}
	for _, h := range hashes {
		if err := s.rc.Del(ctx, sessionKey(tx.StoreID(), h)).Err(); err != nil {
			return err
		}
	}
	return nil
}

// SessionFor resolves a session cookie for the current store. A cookie from
// another store never matches: the lookup is scoped to this store's rows and
// keys (specs 01 §9).
func (s *Service) SessionFor(ctx context.Context, token string) (Session, error) {
	if token == "" || len(token) > 100 {
		return Session{}, ErrSignedOut
	}
	storeID := current(ctx).ID
	hash := crypto.HashToken(token)
	if v, err := s.rc.Get(ctx, sessionKey(storeID, hash)).Result(); err == nil {
		sid, cid, ok := strings.Cut(v, "|")
		sessionID, err1 := uuid.Parse(sid)
		customerID, err2 := uuid.Parse(cid)
		if ok && err1 == nil && err2 == nil {
			return Session{ID: sessionID, CustomerID: customerID}, nil
		}
	} else if !errors.Is(err, redis.Nil) {
		s.log.WarnContext(ctx, "read customer session cache", "error", err)
	}
	var out Session
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		row, err := q.SessionByToken(ctx, hash)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSignedOut
		}
		if err != nil {
			return err
		}
		exp := time.Now().Add(SessionTTL) // sliding expiry
		if err := q.TouchSession(ctx, customersdb.TouchSessionParams{ID: row.ID, ExpiresAt: exp}); err != nil {
			return err
		}
		out = Session{ID: row.ID, CustomerID: row.CustomerID, ExpiresAt: exp}
		return s.rc.Set(ctx, sessionKey(storeID, hash), row.ID.String()+"|"+row.CustomerID.String(), SessionTTL).Err()
	})
	return out, err
}

// SignOut revokes the session behind token.
func (s *Service) SignOut(ctx context.Context, token string) error {
	sess, err := s.SessionFor(ctx, token)
	if err != nil {
		return nil //nolint:nilerr // already signed out
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if err := q.RevokeSession(ctx, sess.ID); err != nil {
			return err
		}
		return s.rc.Del(ctx, sessionKey(tx.StoreID(), crypto.HashToken(token))).Err()
	})
}

// ---------- passwordless (email code) ----------

func otpHash(storeID uuid.UUID, email, code string) []byte {
	return crypto.HashToken(storeID.String() + "|" + strings.ToLower(email) + "|" + code)
}

func sixDigits() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic(err)
	}
	s := n.String()
	return strings.Repeat("0", 6-len(s)) + s
}

func customerActor(ctx context.Context, id uuid.UUID, name string) context.Context {
	return audit.WithActor(ctx, audit.Actor{Type: "customer", ID: id.String(), Name: name})
}

// RequestCode emails a 6-digit sign-in code. It answers the same whether or
// not the email has an account (no enumeration).
func (s *Service) RequestCode(ctx context.Context, email string, c Client) error {
	norm, err := identity.NormalizeEmail(email)
	if err != nil {
		return fieldErr("email", "invalid", "Enter a valid email address.")
	}
	if err := s.throttled(ctx, norm, c); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := s.accountsOn(ctx, tx); err != nil {
			return err
		}
		if n, err := q.RecentOTPCount(ctx, &norm); err != nil {
			return err
		} else if n >= otpPerHour {
			return errs.RateLimited("too_many_codes", "Too many codes requested. Try again later.", time.Hour)
		}
		code := sixDigits()
		ch, err := q.InsertOTP(ctx, customersdb.InsertOTPParams{StoreID: tx.StoreID(), ID: ids.New(), Email: &norm,
			CodeHash: otpHash(tx.StoreID(), norm, code), ExpiresAt: time.Now().Add(otpTTL)})
		if err != nil {
			return err
		}
		name, _, _ := strings.Cut(norm, "@")
		if c, err := q.CustomerByEmail(ctx, &norm); err == nil && c.FirstName != "" {
			name = c.FirstName
		}
		return s.notify.Send(ctx, tx, notify.Email{Type: "customer_login_code", To: norm, Name: name, EventID: ch.ID.String(),
			RelatedType: "customer_otp", RelatedID: ch.ID.String(), Vars: map[string]string{"code": code}})
	})
}

// VerifyCode signs in with an emailed code, creating the account on first
// sign-in.
func (s *Service) VerifyCode(ctx context.Context, email, code string, c Client) (Session, error) {
	norm, err := identity.NormalizeEmail(email)
	if err != nil {
		return Session{}, fieldErr("email", "invalid", "Enter a valid email address.")
	}
	if err := s.throttled(ctx, norm, c); err != nil {
		return Session{}, err
	}
	var sess Session
	err = s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := s.accountsOn(ctx, tx); err != nil {
			return err
		}
		ch, err := q.LatestOTP(ctx, &norm)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidCode
		}
		if err != nil {
			return err
		}
		attempts, err := q.BumpOTPAttempts(ctx, ch.ID)
		if err != nil {
			return err
		}
		code = strings.TrimSpace(code)
		if attempts > otpMaxAttempts || !crypto.Equal(ch.CodeHash, otpHash(tx.StoreID(), norm, code)) {
			return ErrInvalidCode
		}
		if n, err := q.ConsumeOTP(ctx, ch.ID); err != nil || n == 0 {
			return errors.Join(err, ErrInvalidCode)
		}
		cust, err := s.customerForSignIn(ctx, tx, q, norm, "")
		if err != nil {
			return err
		}
		sess, err = s.startSession(ctx, tx, cust.ID, c)
		if err != nil {
			return err
		}
		return s.record(customerActor(ctx, cust.ID, cust.FirstName), tx, cust.ID, "account.signed_in", map[string]any{"method": "email_code"})
	})
	if errors.Is(err, ErrInvalidCode) {
		s.failed(ctx, norm, c)
		// The attempt counter must survive the failed transaction.
		_ = s.inStore(ctx, func(_ db.TenantTx, q *customersdb.Queries) error {
			if ch, err := q.LatestOTP(ctx, &norm); err == nil {
				_, err = q.BumpOTPAttempts(ctx, ch.ID)
				return err
			}
			return nil
		})
		return Session{}, ErrInvalidCode
	}
	if err == nil {
		_ = s.throttle.Success(ctx, realm(current(ctx).ID), norm, c.IP.String())
	}
	return sess, err
}

// customerForSignIn finds (or creates) the customer for a verified email and
// makes the account usable: an invited or declined account becomes enabled
// by proving ownership of the email.
func (s *Service) customerForSignIn(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, email, firstName string) (customersdb.Customer, error) {
	cust, err := q.CustomerByEmail(ctx, &email)
	if errors.Is(err, pgx.ErrNoRows) {
		e := email
		cust, err = s.create(customerActor(ctx, uuid.Nil, ""), tx, q, CustomerInput{Email: &e, FirstName: &firstName, Source: "account"})
		if err != nil {
			return cust, err
		}
		return cust, s.record(ctx, tx, cust.ID, "account.created", nil)
	}
	if err != nil {
		return cust, err
	}
	return s.readyForSignIn(ctx, tx, q, cust)
}

// readyForSignIn makes a customer's account usable once they proved they own
// its email or phone: an invited or declined account becomes enabled.
func (s *Service) readyForSignIn(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, cust customersdb.Customer) (customersdb.Customer, error) {
	switch cust.State {
	case customersdb.CustomerStateEnabled:
	case customersdb.CustomerStateDisabled:
		return cust, ErrAccountDisabled
	case customersdb.CustomerStateInvited, customersdb.CustomerStateDeclined:
		if err := q.SetCustomerState(ctx, customersdb.SetCustomerStateParams{ID: cust.ID, State: customersdb.CustomerStateEnabled}); err != nil {
			return cust, err
		}
		if err := q.ExpireTokens(ctx, customersdb.ExpireTokensParams{CustomerID: cust.ID, Purpose: "activate"}); err != nil {
			return cust, err
		}
		if err := s.record(ctx, tx, cust.ID, "account.activated", nil); err != nil {
			return cust, err
		}
	}
	// Guest orders placed with this email attach here once orders exist (13).
	return cust, nil
}

// ---------- classic (password) ----------

func validPassword(p string) error {
	n := utf8.RuneCountInString(p)
	if n < minPassword {
		return fieldErr("password", "too_short", "Use at least 8 characters.")
	}
	if n > 128 {
		return fieldErr("password", "too_long", "Use at most 128 characters.")
	}
	return nil
}

type RegisterInput struct {
	Email            string `json:"email"`
	Password         string `json:"password"`
	FirstName        string `json:"first_name"`
	LastName         string `json:"last_name"`
	AcceptsMarketing bool   `json:"accepts_marketing"`
}

// Register creates an account with a password (classic mode). An existing
// customer without a password (a guest, or added by the store) gets an
// activation email instead, so nobody can claim someone else's history.
// emailed reports that case.
func (s *Service) Register(ctx context.Context, in RegisterInput, c Client) (sess Session, emailed bool, err error) {
	norm, err := identity.NormalizeEmail(in.Email)
	if err != nil {
		return Session{}, false, fieldErr("email", "invalid", "Enter a valid email address.")
	}
	if err := validPassword(in.Password); err != nil {
		return Session{}, false, err
	}
	if err := s.throttled(ctx, norm, c); err != nil {
		return Session{}, false, err
	}
	err = s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := s.accountsOn(ctx, tx); err != nil {
			return err
		}
		existing, err := q.CustomerByEmail(ctx, &norm)
		if err == nil {
			if _, err := q.GetCredential(ctx, existing.ID); err == nil {
				return fieldErr("email", "taken", "An account with this email exists. Sign in instead.")
			}
			emailed = true
			return s.sendActivation(ctx, tx, q, existing)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		ci := CustomerInput{Email: &norm, FirstName: &in.FirstName, LastName: &in.LastName, Source: "account", IP: ipPtr(c.IP)}
		if in.AcceptsMarketing {
			ci.EmailMarketing = &ConsentInput{State: "subscribed", OptInLevel: "single_opt_in"}
		}
		cust, err := s.create(customerActor(ctx, uuid.Nil, ""), tx, q, ci)
		if err != nil {
			return err
		}
		if err := q.UpsertCredential(ctx, customersdb.UpsertCredentialParams{StoreID: tx.StoreID(), CustomerID: cust.ID,
			PasswordHash: s.passwords().Hash(in.Password)}); err != nil {
			return err
		}
		sess, err = s.startSession(ctx, tx, cust.ID, c)
		return err
	})
	return sess, emailed, err
}

func ipPtr(ip netip.Addr) *netip.Addr {
	if !ip.IsValid() {
		return nil
	}
	return &ip
}

// Login signs in with email and password (classic mode).
func (s *Service) Login(ctx context.Context, email, password string, c Client) (Session, error) {
	norm, err := identity.NormalizeEmail(email)
	if err != nil {
		return Session{}, ErrInvalidLogin
	}
	if err := s.throttled(ctx, norm, c); err != nil {
		return Session{}, err
	}
	var sess Session
	err = s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := s.accountsOn(ctx, tx); err != nil {
			return err
		}
		cust, err := q.CustomerByEmail(ctx, &norm)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var cred customersdb.CustomerCredential
		if err == nil {
			cred, err = q.GetCredential(ctx, cust.ID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if cred.PasswordHash == "" {
			s.passwords().VerifyDummy(password) // same timing as a real check
			return ErrInvalidLogin
		}
		ok, rehash, err := s.passwords().Verify(password, cred.PasswordHash)
		if err != nil || !ok {
			return ErrInvalidLogin
		}
		if cust.State == customersdb.CustomerStateDisabled {
			return ErrAccountDisabled
		}
		if rehash {
			if err := q.UpsertCredential(ctx, customersdb.UpsertCredentialParams{StoreID: tx.StoreID(), CustomerID: cust.ID,
				PasswordHash: s.passwords().Hash(password)}); err != nil {
				return err
			}
		}
		sess, err = s.startSession(ctx, tx, cust.ID, c)
		if err != nil {
			return err
		}
		return s.record(customerActor(ctx, cust.ID, cust.FirstName), tx, cust.ID, "account.signed_in", map[string]any{"method": "password"})
	})
	if errors.Is(err, ErrInvalidLogin) {
		s.failed(ctx, norm, c)
	} else if err == nil {
		_ = s.throttle.Success(ctx, realm(current(ctx).ID), norm, c.IP.String())
	}
	return sess, err
}

// ---------- invitations, activation and password reset ----------

// links is the store's customer-facing links (storelinks).
func (s *Service) links(ctx context.Context) storelinks.Links {
	if s.cfg.StorefrontURL == nil {
		return storelinks.Links{}
	}
	return storelinks.For(current(ctx), s.cfg.StorefrontURL(current(ctx).Handle))
}

// sendActivation emails an account activation link (invite or sign-up of an
// existing customer).
func (s *Service) sendActivation(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, cust customersdb.Customer) error {
	if cust.Email == nil {
		return fieldErr("email", "required", "This customer has no email address.")
	}
	if err := q.ExpireTokens(ctx, customersdb.ExpireTokensParams{CustomerID: cust.ID, Purpose: "activate"}); err != nil {
		return err
	}
	token := crypto.NewToken()
	t, err := q.InsertToken(ctx, customersdb.InsertTokenParams{StoreID: tx.StoreID(), ID: ids.New(), CustomerID: cust.ID, Purpose: "activate",
		TokenHash: crypto.HashToken(token), ExpiresAt: time.Now().Add(inviteTTL)})
	if err != nil {
		return err
	}
	return s.notify.Send(ctx, tx, notify.Email{Type: "customer_account_invite", To: *cust.Email, Name: cust.FirstName, Locale: cust.Locale,
		EventID: t.ID.String(), RelatedType: resourceCustomer, RelatedID: cust.ID.String(),
		Link: s.links(ctx).AccountActivate(token)})
}

// SendInvite emails the customer an account invitation (admin).
func (s *Service) SendInvite(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := s.accountsOn(ctx, tx); err != nil {
			return err
		}
		cust, err := mustGet(ctx, q, id)
		if err != nil {
			return err
		}
		if cust.State == customersdb.CustomerStateDisabled {
			return ErrAccountDisabled
		}
		if has, err := q.CustomerHasAccount(ctx, id); err != nil {
			return err
		} else if has {
			return errs.Conflict("account_exists", "This customer already has an account.")
		}
		if err := q.SetCustomerState(ctx, customersdb.SetCustomerStateParams{ID: id, State: customersdb.CustomerStateInvited}); err != nil {
			return err
		}
		if err := s.sendActivation(ctx, tx, q, cust); err != nil {
			return err
		}
		if err := s.record(ctx, tx, id, "account.invite_sent", nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "customer.invite_sent", ResourceType: resourceCustomer, ResourceID: id.String()})
	})
}

// Activate accepts an invitation. Classic stores set a password here;
// passwordless stores only need the link.
func (s *Service) Activate(ctx context.Context, token, password string, c Client) (Session, error) {
	var sess Session
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		set, err := s.accountsOn(ctx, tx)
		if err != nil {
			return err
		}
		t, err := q.TokenByHash(ctx, customersdb.TokenByHashParams{TokenHash: crypto.HashToken(token), Purpose: "activate"})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidToken
		}
		if err != nil {
			return err
		}
		if set.LoginMethod == "classic" || password != "" {
			if err := validPassword(password); err != nil {
				return err
			}
		}
		cust, err := mustGet(ctx, q, t.CustomerID)
		if err != nil {
			return err
		}
		if cust.State == customersdb.CustomerStateDisabled {
			return ErrAccountDisabled
		}
		if n, err := q.UseToken(ctx, t.ID); err != nil || n == 0 {
			return errors.Join(err, ErrInvalidToken)
		}
		if password != "" {
			if err := q.UpsertCredential(ctx, customersdb.UpsertCredentialParams{StoreID: tx.StoreID(), CustomerID: cust.ID,
				PasswordHash: s.passwords().Hash(password)}); err != nil {
				return err
			}
		}
		if err := q.SetCustomerState(ctx, customersdb.SetCustomerStateParams{ID: cust.ID, State: customersdb.CustomerStateEnabled}); err != nil {
			return err
		}
		actx := customerActor(ctx, cust.ID, cust.FirstName)
		if err := s.record(actx, tx, cust.ID, "account.activated", nil); err != nil {
			return err
		}
		sess, err = s.startSession(ctx, tx, cust.ID, c)
		return err
	})
	return sess, err
}

// DeclineInvite records that the customer declined the invitation.
func (s *Service) DeclineInvite(ctx context.Context, token string) error {
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		t, err := q.TokenByHash(ctx, customersdb.TokenByHashParams{TokenHash: crypto.HashToken(token), Purpose: "activate"})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidToken
		}
		if err != nil {
			return err
		}
		if _, err := q.UseToken(ctx, t.ID); err != nil {
			return err
		}
		if err := q.SetCustomerState(ctx, customersdb.SetCustomerStateParams{ID: t.CustomerID, State: customersdb.CustomerStateDeclined}); err != nil {
			return err
		}
		return s.record(customerActor(ctx, t.CustomerID, ""), tx, t.CustomerID, "account.invite_declined", nil)
	})
}

// RequestPasswordReset emails a reset link (classic mode). Same answer for
// unknown emails.
func (s *Service) RequestPasswordReset(ctx context.Context, email string, c Client) error {
	norm, err := identity.NormalizeEmail(email)
	if err != nil {
		return fieldErr("email", "invalid", "Enter a valid email address.")
	}
	if err := s.throttled(ctx, norm, c); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := s.accountsOn(ctx, tx); err != nil {
			return err
		}
		cust, err := q.CustomerByEmail(ctx, &norm)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := q.GetCredential(ctx, cust.ID); err != nil {
			// No password yet: the activation email sets one.
			return s.sendActivation(ctx, tx, q, cust)
		}
		if err := q.ExpireTokens(ctx, customersdb.ExpireTokensParams{CustomerID: cust.ID, Purpose: "reset_password"}); err != nil {
			return err
		}
		token := crypto.NewToken()
		t, err := q.InsertToken(ctx, customersdb.InsertTokenParams{StoreID: tx.StoreID(), ID: ids.New(), CustomerID: cust.ID,
			Purpose: "reset_password", TokenHash: crypto.HashToken(token), ExpiresAt: time.Now().Add(resetTTL)})
		if err != nil {
			return err
		}
		return s.notify.Send(ctx, tx, notify.Email{Type: "customer_password_reset", To: norm, Name: cust.FirstName, Locale: cust.Locale,
			EventID: t.ID.String(), RelatedType: resourceCustomer, RelatedID: cust.ID.String(),
			Link: s.links(ctx).AccountReset(token)})
	})
}

// ResetPassword sets a new password and signs out every other session.
func (s *Service) ResetPassword(ctx context.Context, token, password string, c Client) (Session, error) {
	if err := validPassword(password); err != nil {
		return Session{}, err
	}
	var sess Session
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		t, err := q.TokenByHash(ctx, customersdb.TokenByHashParams{TokenHash: crypto.HashToken(token), Purpose: "reset_password"})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidToken
		}
		if err != nil {
			return err
		}
		cust, err := mustGet(ctx, q, t.CustomerID)
		if err != nil {
			return err
		}
		if cust.State == customersdb.CustomerStateDisabled {
			return ErrAccountDisabled
		}
		if n, err := q.UseToken(ctx, t.ID); err != nil || n == 0 {
			return errors.Join(err, ErrInvalidToken)
		}
		if err := q.UpsertCredential(ctx, customersdb.UpsertCredentialParams{StoreID: tx.StoreID(), CustomerID: cust.ID,
			PasswordHash: s.passwords().Hash(password)}); err != nil {
			return err
		}
		if err := s.revokeSessions(ctx, tx, q, cust.ID); err != nil {
			return err
		}
		if err := s.record(customerActor(ctx, cust.ID, cust.FirstName), tx, cust.ID, "account.password_reset", nil); err != nil {
			return err
		}
		sess, err = s.startSession(ctx, tx, cust.ID, c)
		return err
	})
	return sess, err
}
