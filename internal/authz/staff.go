package authz

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz/authzdb"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

const (
	invitationTTL = 7 * 24 * time.Hour
	transferTTL   = 72 * time.Hour
	payoutCooling = 48 * time.Hour
)

var (
	ErrVersionConflict = errs.Conflict("version_conflict", "This was changed by someone else. Reload and try again.")
	ErrMemberNotFound  = errs.NotFound("member_not_found", "Staff member not found.")
	ErrRoleNotFound    = errs.NotFound("role_not_found", "Role not found.")
	ErrInvitation      = errs.Invalid("invalid_invitation", "This invitation is invalid, expired or was already used.")
)

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// Access describes what a member or invitation grants.
type Access struct {
	RoleKey     string       `json:"role_key,omitempty"` // system role
	RoleID      *uuid.UUID   `json:"role_id,omitempty"`  // custom role
	Permissions []Permission `json:"permissions"`        // extra permissions
	LocationIDs []uuid.UUID  `json:"location_ids"`       // nil = all
}

// validateGrant checks an access grant and that the granting member holds
// every permission they hand out (no privilege escalation via staff.manage).
func (s *Service) validateGrant(ctx context.Context, q *authzdb.Queries, a Access, kind authzdb.MemberKind) ([]string, error) {
	granter, _ := FromContext(ctx)
	if a.RoleKey != "" && a.RoleID != nil {
		return nil, errs.Invalid("invalid_role", "Choose a system role or a custom role, not both.")
	}
	var granted []Permission
	if a.RoleKey != "" {
		r, ok := SystemRoles[a.RoleKey]
		if !ok {
			return nil, ErrRoleNotFound
		}
		granted = append(granted, r.Permissions...)
	}
	if a.RoleID != nil {
		r, err := q.GetRole(ctx, *a.RoleID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrRoleNotFound
		}
		if err != nil {
			return nil, err
		}
		for _, p := range r.Permissions {
			granted = append(granted, Permission(p))
		}
	}
	out := make([]string, 0, len(a.Permissions))
	for _, p := range a.Permissions {
		if !p.Valid() {
			return nil, errs.Invalid("invalid_permission", "Unknown permission: "+string(p),
				errs.FieldError{Field: "permissions", Code: "unknown", Message: string(p)})
		}
		out = append(out, string(p))
		granted = append(granted, p)
	}
	for _, p := range granted {
		if OwnerOnly[p] {
			return nil, errs.Invalid("owner_only_permission", "Only the owner can hold "+string(p)+".")
		}
		if kind == authzdb.MemberKindCollaborator && CollaboratorForbidden[p] {
			return nil, errs.Invalid("forbidden_for_collaborators", "Collaborators cannot be granted "+string(p)+".")
		}
		if !granter.Has(p) {
			return nil, errs.Forbidden("cannot_grant", "You can't grant a permission you don't have: "+string(p)+".")
		}
	}
	if a.LocationIDs != nil && len(granter.LocationIDs) > 0 {
		for _, l := range a.LocationIDs {
			if !slices.Contains(granter.LocationIDs, l) {
				return nil, errs.Forbidden("cannot_grant", "You can't grant access to locations outside your own scope.")
			}
		}
	} else if a.LocationIDs == nil && granter.LocationIDs != nil {
		return nil, errs.Forbidden("cannot_grant", "You can't grant access to all locations.")
	}
	return out, nil
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *Service) store(ctx context.Context) (tenancy.StoreContext, error) {
	sc, ok := tenancy.FromContext(ctx)
	if !ok {
		return sc, ErrNotMember
	}
	return sc, nil
}

// withAudit runs fn in the store's transaction with the caller as audit actor,
// then invalidates cached permissions if membership changed.
func (s *Service) withStoreTx(ctx context.Context, invalidate bool, fn func(ctx context.Context, tx db.TenantTx, q *authzdb.Queries) error) error {
	sc, err := s.store(ctx)
	if err != nil {
		return err
	}
	if e, ok := FromContext(ctx); ok {
		ctx = audit.WithActor(ctx, actorFor(ctx, e))
	}
	err = s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error { return fn(ctx, tx, authzdb.New(tx)) })
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) {
			return err
		}
		return errs.Internal(err)
	}
	if invalidate {
		s.Invalidate(ctx, sc.ID)
	}
	return nil
}

func (s *Service) email(ctx context.Context, tx db.TenantTx, to, locale, template string, vars map[string]string) error {
	_, err := s.jobs.InsertTx(ctx, tx.PgxTx(), identity.SendEmailArgs{
		Template: template, To: to, Locale: i18n.Negotiate(locale, ""), Vars: vars,
	}, nil)
	return err
}

func (s *Service) link(path string, token string) string {
	return strings.TrimRight(s.cfg.AdminURL, "/") + path + "?" + url.Values{"token": {token}}.Encode()
}

// ---------- staff ----------

type StaffMember struct {
	UserID      uuid.UUID   `json:"user_id"`
	Email       string      `json:"email"`
	Name        string      `json:"name"`
	Kind        string      `json:"kind"`
	Status      string      `json:"status"`
	RoleKey     string      `json:"role_key,omitempty"`
	RoleID      *uuid.UUID  `json:"role_id,omitempty"`
	Permissions []string    `json:"permissions"`
	LocationIDs []uuid.UUID `json:"location_ids"`
	MFAEnabled  bool        `json:"mfa_enabled"`
	ExpiresAt   *time.Time  `json:"expires_at,omitempty"`
	// ManagedByOrg: access the store's organization grants (specs-v2/65);
	// it's changed from the organization admin, not here.
	ManagedByOrg *uuid.UUID `json:"managed_by_org,omitempty"`
	Version      int32      `json:"version"`
	CreatedAt    time.Time  `json:"created_at"`
}

// ErrOrgManaged: the organization manages this member's access.
var ErrOrgManaged = errs.Forbidden("org_managed", "Your organization manages this person's access. Change it from the organization admin.")

func orgManaged(ctx context.Context, tx db.TenantTx, userID uuid.UUID) error {
	var org *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT managed_by_org FROM store_members WHERE user_id = $1`, userID).Scan(&org); err == nil && org != nil {
		return ErrOrgManaged
	}
	return nil
}

func (s *Service) ListStaff(ctx context.Context) ([]StaffMember, error) {
	if err := Require(ctx, StaffView); err != nil {
		return nil, err
	}
	var rows []authzdb.StoreMember
	if err := s.withStoreTx(ctx, false, func(ctx context.Context, _ db.TenantTx, q *authzdb.Queries) error {
		var err error
		rows, err = q.ListMembers(ctx)
		return err
	}); err != nil {
		return nil, err
	}
	out := make([]StaffMember, 0, len(rows))
	for _, m := range rows {
		sm := StaffMember{UserID: m.UserID, Kind: string(m.Kind), Status: string(m.Status), RoleID: m.RoleID,
			Permissions: m.Permissions, LocationIDs: m.LocationIds, ExpiresAt: m.ExpiresAt, Version: m.Version, CreatedAt: m.CreatedAt,
			ManagedByOrg: m.ManagedByOrg}
		if m.RoleKey != nil {
			sm.RoleKey = *m.RoleKey
		}
		if u, err := s.ids.UserByID(ctx, m.UserID); err == nil {
			sm.Email, sm.Name = u.Email, u.Name
			sm.MFAEnabled, _ = s.ids.MFAEnabled(ctx, m.UserID)
		}
		out = append(out, sm)
	}
	return out, nil
}

// Member is a staff member as other modules show them (the inbox's
// assignees): no email or permissions.
type Member struct {
	UserID uuid.UUID `json:"user_id"`
	Name   string    `json:"name"`
}

// NamedMembersWith lists the active members who hold p (the owner always
// does), with their names. Open to callers who can already use the feature,
// not only staff.view.
func (s *Service) NamedMembersWith(ctx context.Context, p Permission) ([]Member, error) {
	sc, err := s.store(ctx)
	if err != nil {
		return nil, err
	}
	userIDs, err := s.MembersWith(ctx, sc.ID, p)
	if err != nil {
		return nil, err
	}
	out := []Member{}
	for _, id := range userIDs {
		mb := Member{UserID: id}
		if u, err := s.ids.UserByID(ctx, id); err == nil {
			mb.Name = u.Name
			if mb.Name == "" {
				mb.Name = u.Email
			}
		}
		out = append(out, mb)
	}
	return out, nil
}

type MemberUpdate struct {
	Access
	Status  string `json:"status"` // active | suspended
	Version int32  `json:"version"`
}

func (s *Service) UpdateMember(ctx context.Context, userID uuid.UUID, in MemberUpdate) error {
	if err := Require(ctx, StaffManage); err != nil {
		return err
	}
	if e, _ := FromContext(ctx); e.UserID == userID {
		return errs.Forbidden("cannot_edit_self", "You can't change your own access.")
	}
	status := authzdb.MemberStatus(in.Status)
	if !status.Valid() {
		return errs.Invalid("invalid_status", "Status must be active or suspended.")
	}
	return s.withStoreTx(ctx, true, func(ctx context.Context, tx db.TenantTx, q *authzdb.Queries) error {
		if err := orgManaged(ctx, tx, userID); err != nil {
			return err
		}
		before, err := q.GetMember(ctx, userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMemberNotFound
		}
		if err != nil {
			return err
		}
		if before.Kind == authzdb.MemberKindOwner {
			return errs.Forbidden("owner_immutable", "The owner can't be changed; transfer ownership instead.")
		}
		perms, err := s.validateGrant(ctx, q, in.Access, before.Kind)
		if err != nil {
			return err
		}
		after, err := q.UpdateMember(ctx, authzdb.UpdateMemberParams{
			UserID: userID, RoleKey: strPtr(in.RoleKey), RoleID: in.RoleID, Permissions: perms,
			LocationIds: in.LocationIDs, Status: status, Version: in.Version,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrVersionConflict
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "staff.updated", ResourceType: "staff", ResourceID: userID.String(),
			Changes: audit.Diff(before, after)})
	})
}

func (s *Service) RemoveMember(ctx context.Context, userID uuid.UUID) error {
	if err := Require(ctx, StaffManage); err != nil {
		return err
	}
	return s.withStoreTx(ctx, true, func(ctx context.Context, tx db.TenantTx, q *authzdb.Queries) error {
		if err := orgManaged(ctx, tx, userID); err != nil {
			return err
		}
		m, err := q.DeleteMember(ctx, userID)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, gerr := q.GetMember(ctx, userID); gerr == nil {
				return errs.Forbidden("owner_immutable", "The owner can't be removed; transfer ownership instead.")
			}
			return ErrMemberNotFound
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "staff.removed", ResourceType: "staff", ResourceID: userID.String(),
			Metadata: map[string]any{"kind": m.Kind}})
	})
}

// ---------- invitations ----------

type InviteInput struct {
	Email string `json:"email"`
	Access
}

type Invitation struct {
	ID          uuid.UUID   `json:"id"`
	Email       string      `json:"email"`
	RoleKey     string      `json:"role_key,omitempty"`
	RoleID      *uuid.UUID  `json:"role_id,omitempty"`
	Permissions []string    `json:"permissions"`
	LocationIDs []uuid.UUID `json:"location_ids"`
	ExpiresAt   time.Time   `json:"expires_at"`
	CreatedAt   time.Time   `json:"created_at"`
}

func toInvitation(r authzdb.StoreInvitation) Invitation {
	inv := Invitation{ID: r.ID, Email: r.Email, RoleID: r.RoleID, Permissions: r.Permissions,
		LocationIDs: r.LocationIds, ExpiresAt: r.ExpiresAt, CreatedAt: r.CreatedAt}
	if r.RoleKey != nil {
		inv.RoleKey = *r.RoleKey
	}
	return inv
}

// Invite sends an invitation email (staff.manage + step-up).
func (s *Service) Invite(ctx context.Context, in InviteInput) (Invitation, error) {
	if err := Require(ctx, StaffManage); err != nil {
		return Invitation{}, err
	}
	if err := RequireStepUp(ctx, s.ids); err != nil {
		return Invitation{}, err
	}
	email, err := identity.NormalizeEmail(in.Email)
	if err != nil {
		return Invitation{}, err
	}
	sc, _ := s.store(ctx)
	inviter, _ := FromContext(ctx)
	var out Invitation
	err = s.withStoreTx(ctx, false, func(ctx context.Context, tx db.TenantTx, q *authzdb.Queries) error {
		perms, err := s.validateGrant(ctx, q, in.Access, authzdb.MemberKindStaff)
		if err != nil {
			return err
		}
		if s.plans != nil {
			seats, err := s.plans.StaffSeats(ctx, sc.ID)
			if err != nil {
				return err
			}
			used, err := q.CountSeatsUsed(ctx)
			if err != nil {
				return err
			}
			if int(used) >= seats {
				return errs.Forbidden("plan_limit_staff", fmt.Sprintf(
					"Your plan includes %d staff account(s), all in use. Remove someone or upgrade your plan.", seats))
			}
		}
		if existing, err := s.ids.UserByEmail(ctx, email); err == nil {
			if _, err := q.GetMember(ctx, existing.ID); err == nil {
				return errs.Conflict("already_member", "This person already has access to the store.")
			}
		}
		token := crypto.NewToken()
		row, err := q.InsertInvitation(ctx, authzdb.InsertInvitationParams{
			StoreID: sc.ID, ID: ids.New(), Email: email, RoleKey: strPtr(in.RoleKey), RoleID: in.RoleID,
			Permissions: perms, LocationIds: in.LocationIDs, TokenHash: crypto.HashToken(token),
			InvitedBy: inviter.UserID, ExpiresAt: s.clock.Now().Add(invitationTTL),
		})
		if isUnique(err) {
			return errs.Conflict("invitation_pending", "An invitation for this email is already pending.")
		}
		if err != nil {
			return err
		}
		out = toInvitation(row)
		if err := s.email(ctx, tx, email, "", identity.EmailStaffInvitation, map[string]string{
			"name": email, "store": sc.Name, "inviter": inviter.ActorName, "link": s.link("/invitations/accept", token),
		}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "staff.invited", ResourceType: "invitation", ResourceID: row.ID.String(),
			Metadata: map[string]any{"email": email, "role_key": in.RoleKey, "permissions": perms}})
	})
	return out, err
}

func (s *Service) ListInvitations(ctx context.Context) ([]Invitation, error) {
	if err := Require(ctx, StaffView); err != nil {
		return nil, err
	}
	out := []Invitation{}
	err := s.withStoreTx(ctx, false, func(ctx context.Context, _ db.TenantTx, q *authzdb.Queries) error {
		rows, err := q.ListPendingInvitations(ctx)
		for _, r := range rows {
			out = append(out, toInvitation(r))
		}
		return err
	})
	return out, err
}

func (s *Service) RevokeInvitation(ctx context.Context, id uuid.UUID) error {
	if err := Require(ctx, StaffManage); err != nil {
		return err
	}
	return s.withStoreTx(ctx, false, func(ctx context.Context, tx db.TenantTx, q *authzdb.Queries) error {
		if _, err := q.RevokeInvitation(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("invitation_not_found", "Invitation not found.")
		} else if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "staff.invitation_revoked", ResourceType: "invitation", ResourceID: id.String()})
	})
}

// AcceptInvitation adds the signed-in user to the invitation's store. The
// user's email must match the invitation and be verified: otherwise anyone who
// signs up with someone else's (unverified) address could take their seat.
func (s *Service) AcceptInvitation(ctx context.Context, userID uuid.UUID, token string) (uuid.UUID, error) {
	hash := crypto.HashToken(token)
	var storeID uuid.UUID
	// nosemgrep: tenant-query-on-raw-pool -- the invitation/transfer link identifies the store: a SECURITY DEFINER lookup by hash
	if err := s.tdb.Pool().QueryRow(ctx, `SELECT store_of_invitation($1)`, hash).Scan(&storeID); err != nil || storeID == uuid.Nil {
		return uuid.Nil, ErrInvitation
	}
	u, err := s.ids.UserByID(ctx, userID)
	if err != nil {
		return uuid.Nil, err
	}
	if u.EmailVerifiedAt == nil {
		return uuid.Nil, errs.Forbidden("email_unverified", "Verify your email address before accepting the invitation.")
	}
	ctx = audit.WithActor(ctx, actorWithUser(ctx, u))
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		q := authzdb.New(tx)
		inv, err := q.GetInvitationByToken(ctx, hash)
		if err != nil {
			return ErrInvitation
		}
		if !strings.EqualFold(inv.Email, u.Email) {
			return errs.Forbidden("invitation_email_mismatch", "This invitation was sent to a different email address.")
		}
		if _, err := q.AcceptInvitation(ctx, inv.ID); err != nil {
			return ErrInvitation
		}
		now := s.clock.Now()
		if _, err := q.InsertMember(ctx, authzdb.InsertMemberParams{
			StoreID: storeID, UserID: u.ID, Kind: authzdb.MemberKindStaff, RoleKey: inv.RoleKey, RoleID: inv.RoleID,
			Permissions: inv.Permissions, LocationIds: inv.LocationIds, InvitedBy: &inv.InvitedBy,
			InvitedAt: &inv.CreatedAt, AcceptedAt: &now,
		}); err != nil {
			if isUnique(err) {
				return errs.Conflict("already_member", "You already have access to this store.")
			}
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "staff.joined", ResourceType: "staff", ResourceID: u.ID.String(),
			Metadata: map[string]any{"invitation_id": inv.ID.String()}})
	})
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) {
			return uuid.Nil, err
		}
		return uuid.Nil, errs.Internal(err)
	}
	s.Invalidate(ctx, storeID)
	return storeID, nil
}

func actorWithUser(ctx context.Context, u identity.User) audit.Actor {
	a := audit.ActorFrom(ctx)
	a.Type, a.ID, a.Name = "user", u.ID.String(), strings.TrimSpace(u.Name+" <"+u.Email+">")
	return a
}

// ---------- roles ----------

type RoleView struct {
	ID          *uuid.UUID   `json:"id,omitempty"`
	Key         string       `json:"key,omitempty"`
	Name        string       `json:"name"`
	System      bool         `json:"system"`
	Permissions []Permission `json:"permissions"`
	Version     int32        `json:"version,omitempty"`
}

// ListRoles returns the system templates followed by the store's custom roles.
func (s *Service) ListRoles(ctx context.Context) ([]RoleView, error) {
	if err := Require(ctx, StaffView); err != nil {
		return nil, err
	}
	out := make([]RoleView, 0, len(SystemRoles))
	for _, key := range []string{"admin", "store_manager", "orders_fulfilment", "product_manager", "marketing", "support", "accountant", "warehouse"} {
		out = append(out, RoleView{Key: key, Name: key, System: true, Permissions: SystemRoles[key].Permissions})
	}
	err := s.withStoreTx(ctx, false, func(ctx context.Context, _ db.TenantTx, q *authzdb.Queries) error {
		rows, err := q.ListRoles(ctx)
		for _, r := range rows {
			id := r.ID
			ps := make([]Permission, len(r.Permissions))
			for i, p := range r.Permissions {
				ps[i] = Permission(p)
			}
			out = append(out, RoleView{ID: &id, Name: r.Name, Permissions: ps, Version: r.Version})
		}
		return err
	})
	return out, err
}

type RoleInput struct {
	Name        string       `json:"name"`
	Permissions []Permission `json:"permissions"`
	Version     int32        `json:"version"`
}

func (s *Service) checkRoleInput(ctx context.Context, q *authzdb.Queries, in RoleInput) ([]string, error) {
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 100 {
		return nil, errs.Invalid("invalid_name", "Role name is required (max 100 characters).",
			errs.FieldError{Field: "name", Code: "invalid", Message: "Role name is required."})
	}
	if s.plans != nil {
		sc, _ := s.store(ctx)
		ok, err := s.plans.CustomRolesAllowed(ctx, sc.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errs.Forbidden("plan_limit", "Custom roles are available on the Grow plan and above.")
		}
	}
	return s.validateGrant(ctx, q, Access{Permissions: in.Permissions}, authzdb.MemberKindStaff)
}

func (s *Service) CreateRole(ctx context.Context, in RoleInput) (RoleView, error) {
	if err := Require(ctx, StaffManage); err != nil {
		return RoleView{}, err
	}
	sc, _ := s.store(ctx)
	var out RoleView
	err := s.withStoreTx(ctx, false, func(ctx context.Context, tx db.TenantTx, q *authzdb.Queries) error {
		perms, err := s.checkRoleInput(ctx, q, in)
		if err != nil {
			return err
		}
		r, err := q.InsertRole(ctx, authzdb.InsertRoleParams{StoreID: sc.ID, ID: ids.New(), Name: strings.TrimSpace(in.Name), Permissions: perms})
		if isUnique(err) {
			return errs.Conflict("role_exists", "A role with this name already exists.")
		}
		if err != nil {
			return err
		}
		id := r.ID
		out = RoleView{ID: &id, Name: r.Name, Permissions: in.Permissions, Version: r.Version}
		return audit.Write(ctx, tx, audit.Entry{Action: "role.created", ResourceType: "role", ResourceID: r.ID.String(),
			Metadata: map[string]any{"name": r.Name, "permissions": perms}})
	})
	return out, err
}

func (s *Service) UpdateRole(ctx context.Context, id uuid.UUID, in RoleInput) error {
	if err := Require(ctx, StaffManage); err != nil {
		return err
	}
	return s.withStoreTx(ctx, true, func(ctx context.Context, tx db.TenantTx, q *authzdb.Queries) error {
		before, err := q.GetRole(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRoleNotFound
		}
		if err != nil {
			return err
		}
		perms, err := s.checkRoleInput(ctx, q, in)
		if err != nil {
			return err
		}
		after, err := q.UpdateRole(ctx, authzdb.UpdateRoleParams{ID: id, Name: strings.TrimSpace(in.Name), Permissions: perms, Version: in.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrVersionConflict
		}
		if isUnique(err) {
			return errs.Conflict("role_exists", "A role with this name already exists.")
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "role.updated", ResourceType: "role", ResourceID: id.String(),
			Changes: audit.Diff(before, after)})
	})
}

func (s *Service) DeleteRole(ctx context.Context, id uuid.UUID) error {
	if err := Require(ctx, StaffManage); err != nil {
		return err
	}
	return s.withStoreTx(ctx, true, func(ctx context.Context, tx db.TenantTx, q *authzdb.Queries) error {
		n, err := q.CountRoleMembers(ctx, &id)
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.Conflict("role_in_use", "Reassign the staff members using this role first.")
		}
		r, err := q.DeleteRole(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRoleNotFound
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "role.deleted", ResourceType: "role", ResourceID: id.String(),
			Metadata: map[string]any{"name": r.Name}})
	})
}

// ---------- ownership transfer ----------

// RequestOwnershipTransfer (owner + step-up) asks an active staff member to
// become owner. They confirm from their email.
func (s *Service) RequestOwnershipTransfer(ctx context.Context, toUserID uuid.UUID) error {
	if err := Require(ctx, StoreTransfer); err != nil {
		return err
	}
	if err := RequireStepUp(ctx, s.ids); err != nil {
		return err
	}
	owner, _ := FromContext(ctx)
	if toUserID == owner.UserID {
		return errs.Invalid("invalid_target", "You already own this store.")
	}
	sc, _ := s.store(ctx)
	target, err := s.ids.UserByID(ctx, toUserID)
	if err != nil {
		return ErrMemberNotFound
	}
	return s.withStoreTx(ctx, false, func(ctx context.Context, tx db.TenantTx, q *authzdb.Queries) error {
		m, err := q.GetMember(ctx, toUserID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (m.Kind != authzdb.MemberKindStaff || m.Status != authzdb.MemberStatusActive)) {
			return errs.Invalid("invalid_target", "Ownership can only be transferred to an active staff member.")
		}
		if err != nil {
			return err
		}
		if err := q.CancelPendingOwnershipTransfers(ctx); err != nil {
			return err
		}
		token := crypto.NewToken()
		t, err := q.InsertOwnershipTransfer(ctx, authzdb.InsertOwnershipTransferParams{
			StoreID: sc.ID, ID: ids.New(), FromUserID: owner.UserID, ToUserID: toUserID,
			TokenHash: crypto.HashToken(token), ExpiresAt: s.clock.Now().Add(transferTTL),
		})
		if err != nil {
			return err
		}
		if err := s.email(ctx, tx, target.Email, target.Locale, identity.EmailOwnershipTransferReq, map[string]string{
			"name": target.Name, "store": sc.Name, "from": owner.ActorName, "link": s.link("/ownership-transfers/accept", token),
		}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "store.ownership_transfer_requested", ResourceType: "ownership_transfer",
			ResourceID: t.ID.String(), Metadata: map[string]any{"to_user_id": toUserID.String()}})
	})
}

// AcceptOwnershipTransfer completes a transfer. The previous owner becomes an
// Admin; payout-related settings are locked for 48h; both parties are emailed.
func (s *Service) AcceptOwnershipTransfer(ctx context.Context, userID uuid.UUID, token string) (uuid.UUID, error) {
	if err := RequireStepUp(ctx, s.ids); err != nil {
		return uuid.Nil, err
	}
	hash := crypto.HashToken(token)
	var storeID uuid.UUID
	// nosemgrep: tenant-query-on-raw-pool -- the invitation/transfer link identifies the store: a SECURITY DEFINER lookup by hash
	if err := s.tdb.Pool().QueryRow(ctx, `SELECT store_of_ownership_transfer($1)`, hash).Scan(&storeID); err != nil || storeID == uuid.Nil {
		return uuid.Nil, errs.Invalid("invalid_transfer", "This transfer request is invalid or expired.")
	}
	u, err := s.ids.UserByID(ctx, userID)
	if err != nil {
		return uuid.Nil, err
	}
	ctx = audit.WithActor(ctx, actorWithUser(ctx, u))
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		q := authzdb.New(tx)
		t, err := q.GetOwnershipTransferByToken(ctx, hash)
		if err != nil || t.ToUserID != userID {
			return errs.Invalid("invalid_transfer", "This transfer request is invalid or expired.")
		}
		if _, err := q.AcceptOwnershipTransfer(ctx, authzdb.AcceptOwnershipTransferParams{
			ID: t.ID, CoolingUntil: ptr(s.clock.Now().Add(payoutCooling))}); err != nil {
			return errs.Invalid("invalid_transfer", "This transfer request is invalid or expired.")
		}
		admin := "admin"
		if err := q.SetMemberKind(ctx, authzdb.SetMemberKindParams{UserID: t.FromUserID, Kind: authzdb.MemberKindStaff, RoleKey: &admin}); err != nil {
			return err
		}
		if err := q.SetMemberKind(ctx, authzdb.SetMemberKindParams{UserID: t.ToUserID, Kind: authzdb.MemberKindOwner}); err != nil {
			return err
		}
		var storeName string
		if err := tx.QueryRow(ctx, `SELECT name FROM store_context_by_id($1)`, storeID).Scan(&storeName); err != nil {
			return err
		}
		prev, err := s.ids.UserByID(ctx, t.FromUserID)
		if err != nil {
			return err
		}
		for _, to := range []identity.User{prev, u} {
			if err := s.email(ctx, tx, to.Email, to.Locale, identity.EmailOwnershipTransferred, map[string]string{
				"name": to.Name, "store": storeName, "to": u.Email}); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "store.ownership_transferred", ResourceType: "store", ResourceID: storeID.String(),
			Metadata: map[string]any{"from_user_id": t.FromUserID.String(), "to_user_id": t.ToUserID.String()}})
	})
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) {
			return uuid.Nil, err
		}
		return uuid.Nil, errs.Internal(err)
	}
	s.Invalidate(ctx, storeID)
	return storeID, nil
}

// PayoutsLockedUntil returns when payout settings unlock after an ownership
// transfer (zero if not locked). Checked by the payments module (12).
func (s *Service) PayoutsLockedUntil(ctx context.Context, storeID uuid.UUID) (time.Time, error) {
	var until time.Time
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		until, err = authzdb.New(tx).PayoutCoolingUntil(ctx)
		return err
	})
	if err != nil || until.Before(s.clock.Now()) {
		return time.Time{}, err
	}
	return until, nil
}

func ptr[T any](v T) *T { return &v }
