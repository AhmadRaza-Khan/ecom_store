package authz

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz/authzdb"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/clock"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/jobs"
)

var (
	ErrNotMember   = errs.NotFound("store_not_found", "Store not found.")
	ErrForbidden   = errs.Forbidden("permission_denied", "You don't have permission to do this.")
	ErrOwnerOnly   = errs.Forbidden("owner_only", "Only the store owner can do this.")
	ErrStepUp      = errs.Unauthenticated("step_up_required", "Please confirm your identity to continue.")
	ErrMFARequired = errs.Forbidden("mfa_required", "Turn on two-step verification to do this.")
)

const (
	permCacheTTL = 5 * time.Minute
	stepUpMaxAge = 5 * time.Minute
)

// Effective is a member's resolved access to one store.
type Effective struct {
	StoreID     uuid.UUID    `json:"store_id"`
	UserID      uuid.UUID    `json:"user_id"`
	Kind        string       `json:"kind"` // owner | staff | collaborator
	Permissions []Permission `json:"permissions"`
	LocationIDs []uuid.UUID  `json:"location_ids"` // nil = all locations
	ActorName   string       `json:"actor_name"`   // snapshot for audit rows
	// OrdersSince limits apps without read_all_orders to recent orders (30).
	OrdersSince *time.Time `json:"orders_since,omitempty"`
	// AppID is set for API apps (module 30).
	AppID *uuid.UUID `json:"app_id,omitempty"`
	// Support is set while Sooquna support acts in the store (module 31).
	Support *Support `json:"support,omitempty"`
}

func (e Effective) Owner() bool { return e.Kind == "owner" }

func (e Effective) Has(p Permission) bool {
	if e.Owner() {
		return true
	}
	return slices.Contains(e.Permissions, p)
}

// PlanFeatures intersects permissions with the store's plan (module 29, e.g.
// custom roles only on Grow+). Nil means everything is allowed.
type PlanFeatures interface {
	CustomRolesAllowed(ctx context.Context, storeID uuid.UUID) (bool, error)
	StaffSeats(ctx context.Context, storeID uuid.UUID) (int, error)
}

type Config struct {
	AdminURL string // invitation and transfer links
}

type Service struct {
	cfg   Config
	tdb   *db.TenantDB
	rc    redis.Cmdable
	ids   *identity.Service
	jobs  *jobs.Client
	plans PlanFeatures
	clock clock.Clock
	log   *slog.Logger
}

func NewService(cfg Config, tdb *db.TenantDB, rc redis.Cmdable, ids *identity.Service, jc *jobs.Client, plans PlanFeatures, log *slog.Logger) *Service {
	return &Service{cfg: cfg, tdb: tdb, rc: rc, ids: ids, jobs: jc, plans: plans, clock: clock.Real{}, log: log}
}

// ---------- effective permissions (cached, epoch-versioned) ----------

// The cache key includes a per-store epoch. Every membership or role change
// bumps the epoch *after* commit, so a request that read the database before
// the change can only write its stale result under an old key nobody reads:
// a removed staff member's next request is denied (specs 03 §10).
func epochKey(storeID uuid.UUID) string { return cache.ForStore(storeID).Key("perm_epoch") }

func (s *Service) permKey(ctx context.Context, storeID, userID uuid.UUID) (string, error) {
	epoch, err := s.rc.Get(ctx, epochKey(storeID)).Int64()
	if err != nil && !errors.Is(err, redis.Nil) {
		return "", err
	}
	return cache.ForStore(storeID).Key("perm", strconv.FormatInt(epoch, 10), userID.String()), nil
}

// Invalidate makes every cached permission set of the store stale.
func (s *Service) Invalidate(ctx context.Context, storeID uuid.UUID) {
	if err := s.rc.Incr(ctx, epochKey(storeID)).Err(); err != nil {
		// Without the bump, stale entries could live up to permCacheTTL.
		s.log.ErrorContext(ctx, "authz: cache invalidation failed", slog.Any("error", err))
	}
}

// Effective resolves a user's permissions in a store. Non-members (and
// suspended or expired members) get ErrNotMember.
func (s *Service) Effective(ctx context.Context, storeID, userID uuid.UUID) (Effective, error) {
	key, kerr := s.permKey(ctx, storeID, userID)
	if kerr == nil {
		if raw, err := s.rc.Get(ctx, key).Bytes(); err == nil {
			if string(raw) == "-" {
				return Effective{}, ErrNotMember
			}
			var e Effective
			if json.Unmarshal(raw, &e) == nil {
				return e, nil
			}
		}
	} else {
		s.log.WarnContext(ctx, "authz: cache unavailable; reading database", slog.Any("error", kerr))
	}

	e, err := s.load(ctx, storeID, userID)
	if kerr == nil {
		val := []byte("-")
		if err == nil {
			val, _ = json.Marshal(e)
		}
		if err == nil || errors.Is(err, ErrNotMember) {
			_ = s.rc.Set(ctx, key, val, permCacheTTL).Err()
		}
	}
	return e, err
}

func (s *Service) load(ctx context.Context, storeID, userID uuid.UUID) (Effective, error) {
	var e Effective
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		q := authzdb.New(tx)
		m, err := q.GetMember(ctx, userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotMember
		}
		if err != nil {
			return err
		}
		if m.Status != authzdb.MemberStatusActive || (m.ExpiresAt != nil && !m.ExpiresAt.After(s.clock.Now())) {
			return ErrNotMember
		}
		e = Effective{StoreID: storeID, UserID: userID, Kind: string(m.Kind), LocationIDs: m.LocationIds}
		if m.Kind == authzdb.MemberKindOwner {
			e.Permissions = All()
			e.LocationIDs = nil
			return nil
		}
		perms := map[Permission]bool{}
		for _, p := range m.Permissions {
			perms[Permission(p)] = true
		}
		switch {
		case m.RoleKey != nil:
			for _, p := range SystemRoles[*m.RoleKey].Permissions {
				perms[p] = true
			}
		case m.RoleID != nil:
			allowed := true
			if s.plans != nil {
				if allowed, err = s.plans.CustomRolesAllowed(ctx, storeID); err != nil {
					return err
				}
			}
			if allowed {
				role, err := q.GetRole(ctx, *m.RoleID)
				if err != nil {
					return err
				}
				for _, p := range role.Permissions {
					perms[Permission(p)] = true
				}
			}
		}
		for p := range perms {
			if !p.Valid() || OwnerOnly[p] || (m.Kind == authzdb.MemberKindCollaborator && CollaboratorForbidden[p]) {
				delete(perms, p)
			}
		}
		e.Permissions = make([]Permission, 0, len(perms))
		for p := range perms {
			e.Permissions = append(e.Permissions, p)
		}
		slices.Sort(e.Permissions)
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrNotMember) {
			return Effective{}, ErrNotMember
		}
		return Effective{}, errs.Internal(err)
	}
	if u, err := s.ids.UserByID(ctx, userID); err == nil {
		e.ActorName = strings.TrimSpace(u.Name + " <" + u.Email + ">")
	}
	return e, nil
}

// CanAccessStore implements tenancy.MembershipChecker for the authenticated user.
func (s *Service) CanAccessStore(ctx context.Context, storeID uuid.UUID) (bool, error) {
	p, ok := oauth.PrincipalFrom(ctx)
	if !ok || p.UserID == uuid.Nil {
		return false, nil // custom-app tokens are bound to their store by module 30
	}
	_, err := s.Effective(ctx, storeID, p.UserID)
	if errors.Is(err, ErrNotMember) {
		return false, nil
	}
	return err == nil, err
}

// ---------- request context ----------

type effKey struct{}

// WithEffective attaches the caller's access; set by the Admin API middleware.
func WithEffective(ctx context.Context, e Effective) context.Context {
	return context.WithValue(ctx, effKey{}, e)
}

func FromContext(ctx context.Context) (Effective, bool) {
	e, ok := ctx.Value(effKey{}).(Effective)
	return e, ok
}

// Require checks the caller holds p. Services call this (not only handlers),
// so every entry point is covered (specs 03 §1).
func Require(ctx context.Context, p Permission) error {
	e, ok := FromContext(ctx)
	if !ok {
		return ErrForbidden
	}
	if OwnerOnly[p] && !e.Owner() {
		return ErrOwnerOnly
	}
	if !e.Has(p) {
		return ErrForbidden
	}
	return nil
}

// RequireOn checks p and that the record's location is in the caller's scope.
// Use the not-found error for out-of-scope records so they cannot be probed.
func RequireOn(ctx context.Context, p Permission, locationID uuid.UUID) error {
	if err := Require(ctx, p); err != nil {
		return err
	}
	if !InScope(ctx, locationID) {
		return errs.NotFound("not_found", "Not found.")
	}
	return nil
}

// LocationScope returns the caller's allowed location ids, nil meaning all.
// Repositories filter with: AND ($n::uuid[] IS NULL OR location_id = ANY($n)).
func LocationScope(ctx context.Context) []uuid.UUID {
	e, ok := FromContext(ctx)
	if !ok {
		return []uuid.UUID{} // no context: nothing
	}
	return e.LocationIDs
}

func InScope(ctx context.Context, locationID uuid.UUID) bool {
	scope := LocationScope(ctx)
	return scope == nil || slices.Contains(scope, locationID)
}

// RequireStepUp enforces a recent (<= 5 min) sign-in that used a second factor
// for sensitive actions (specs 01 §2). Users without MFA must enable it first.
func RequireStepUp(ctx context.Context, ids *identity.Service) error {
	p, ok := oauth.PrincipalFrom(ctx)
	if !ok || p.UserID == uuid.Nil {
		return ErrForbidden
	}
	if !slices.Contains(p.AMR, identity.AMRMFA) {
		enabled, err := ids.MFAEnabled(ctx, p.UserID)
		if err != nil {
			return errs.Internal(err)
		}
		if !enabled {
			return ErrMFARequired
		}
		return ErrStepUp
	}
	if time.Since(p.AuthTime) > stepUpMaxAge {
		return ErrStepUp
	}
	return nil
}

// StepUpValidFor is how much longer the current step-up lasts, so the admin
// can ask for it before showing a sensitive form rather than on its save.
func StepUpValidFor(ctx context.Context, ids *identity.Service) (time.Duration, error) {
	if err := RequireStepUp(ctx, ids); err != nil {
		return 0, err
	}
	p, _ := oauth.PrincipalFrom(ctx)
	return stepUpMaxAge - time.Since(p.AuthTime), nil
}

// ---------- field-level redaction (specs 03 §6) ----------

// CanSeePII reports whether customer emails and phones may be shown unmasked.
func CanSeePII(ctx context.Context) bool { return Require(ctx, CustomersViewPII) == nil }

// MaskEmail keeps the first character and the domain: "s***@example.com".
func MaskEmail(email string) string {
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" {
		return "***"
	}
	r := []rune(local)
	return string(r[0]) + "***@" + domain
}

// MaskPhone keeps the last two digits: "+974 ••••••34".
func MaskPhone(phone string) string {
	digits := make([]rune, 0, len(phone))
	for _, r := range phone {
		if r >= '0' && r <= '9' {
			digits = append(digits, r)
		}
	}
	if len(digits) < 4 {
		return "••••"
	}
	return strings.Repeat("•", len(digits)-2) + string(digits[len(digits)-2:])
}

// actorFor builds the audit actor for the request.
func actorFor(ctx context.Context, e Effective) audit.Actor {
	a := audit.ActorFrom(ctx)
	a.Type, a.ID, a.Name = "user", e.UserID.String(), e.ActorName
	return a
}

// OwnerID returns the store owner's user id (notifications, billing).
func (s *Service) OwnerID(ctx context.Context, storeID uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		m, err := authzdb.New(tx).GetOwner(ctx)
		id = m.UserID
		return err
	})
	return id, err
}

// MembersWith returns active members holding permission p (owner included).
func (s *Service) MembersWith(ctx context.Context, storeID uuid.UUID, p Permission) ([]uuid.UUID, error) {
	var members []authzdb.StoreMember
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		members, err = authzdb.New(tx).ListMembers(ctx)
		return err
	}); err != nil {
		return nil, err
	}
	var out []uuid.UUID
	for _, m := range members {
		if e, err := s.Effective(ctx, storeID, m.UserID); err == nil && e.Has(p) {
			out = append(out, m.UserID)
		}
	}
	return out, nil
}
