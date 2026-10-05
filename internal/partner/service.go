// Package partner is joining the platform, organizations, the store chooser and
// the partner program (specs 05): development stores, collaborator requests
// and store transfers. Revenue-share accrual arrives with paid billing (29).
package partner

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/billing"
	"github.com/ecom-platform/ecom/internal/identity"
	"github.com/ecom-platform/ecom/internal/notify"
	"github.com/ecom-platform/ecom/internal/partner/partnerdb"
	"github.com/ecom-platform/ecom/internal/platform/crypto"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/i18n"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/store"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

// Partner programme terms. Business-owned values; kept here until ops can
// edit them (31).
const (
	AgreementVersion    = "2026-10"
	ReferralSharePct    = "20.00"
	ReferralShareMonths = 24
	transferTTL         = 14 * 24 * time.Hour
	collabRequestTTL    = 30 * 24 * time.Hour
	orgInviteTTL        = 7 * 24 * time.Hour
)

var (
	ErrOrgNotFound   = errs.NotFound("organization_not_found", "Organization not found.")
	ErrNotPartnerOrg = errs.Forbidden("not_a_partner", "This is not a partner organization.")
)

// disposableDomains: a short seed list; ops maintains the full list (31).
var disposableDomains = map[string]bool{
	"mailinator.com": true, "guerrillamail.com": true, "10minutemail.com": true, "tempmail.com": true,
	"yopmail.com": true, "trashmail.com": true, "sharklasers.com": true, "getnada.com": true,
}

type Service struct {
	pool     *pgxpool.Pool // ecom_platform
	tdb      *db.TenantDB
	jobs     *jobs.Client
	ids      *identity.Service
	authz    *authz.Service
	billing  *billing.Service
	notify   *notify.Service
	stores   *store.Service
	resolver *tenancy.Resolver
	adminURL string
	log      *slog.Logger
}

func NewService(pool *pgxpool.Pool, tdb *db.TenantDB, jc *jobs.Client, ids *identity.Service, az *authz.Service,
	bill *billing.Service, n *notify.Service, st *store.Service, resolver *tenancy.Resolver, adminURL string, log *slog.Logger) *Service {
	return &Service{pool: pool, tdb: tdb, jobs: jc, ids: ids, authz: az, billing: bill, notify: n, stores: st,
		resolver: resolver, adminURL: strings.TrimRight(adminURL, "/"), log: log}
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func wrap(err error) error {
	var e *errs.Error
	if err == nil || errors.As(err, &e) {
		return err
	}
	return errs.Internal(err)
}

// ---------- organizations (store.Orgs) ----------

func referralCode() string {
	return strings.ToLower(crypto.NewToken()[:10])
}

func displayName(u identity.User) string {
	if strings.TrimSpace(u.Name) != "" {
		return u.Name
	}
	local, _, _ := strings.Cut(u.Email, "@")
	return local
}

// PersonalOrg returns the user's merchant organization, creating it on first
// use (every merchant gets one automatically, specs 05 §1).
func (s *Service) PersonalOrg(ctx context.Context, u identity.User) (uuid.UUID, error) {
	q := partnerdb.New(s.pool)
	if org, err := q.PersonalOrgOf(ctx, u.ID); err == nil {
		return org.ID, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, err
	}
	var id uuid.UUID
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := partnerdb.New(tx)
		org, err := q.CreateOrg(ctx, partnerdb.CreateOrgParams{ID: ids.New(), Type: partnerdb.OrgTypeMerchant,
			Name: displayName(u), Country: u.Country, BillingEmail: &u.Email, ReferralCode: referralCode()})
		if err != nil {
			return err
		}
		id = org.ID
		return q.AddOrgMember(ctx, partnerdb.AddOrgMemberParams{OrgID: org.ID, UserID: u.ID, Role: partnerdb.OrgRoleOwner})
	})
	return id, err
}

// CanCreateStore: owners, admins and store builders may create stores.
func (s *Service) CanCreateStore(ctx context.Context, userID, orgID uuid.UUID) error {
	return s.requireOrgRole(ctx, userID, orgID, partnerdb.OrgRoleOwner, partnerdb.OrgRoleAdmin, partnerdb.OrgRoleBuilder)
}

func (s *Service) OrgName(ctx context.Context, orgID uuid.UUID) (string, error) {
	org, err := partnerdb.New(s.pool).GetOrg(ctx, orgID)
	return org.Name, err
}

func (s *Service) requireOrgRole(ctx context.Context, userID, orgID uuid.UUID, roles ...partnerdb.OrgRole) error {
	role, err := partnerdb.New(s.pool).OrgRole(ctx, partnerdb.OrgRoleParams{OrgID: orgID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrOrgNotFound // non-members can't probe organizations
	}
	if err != nil {
		return err
	}
	if !slices.Contains(roles, role) {
		return errs.Forbidden("org_permission_denied", "Your role in this organization doesn't allow this.")
	}
	return nil
}

type OrgView struct {
	ID            uuid.UUID `json:"id"`
	Type          string    `json:"type"`
	Name          string    `json:"name"`
	Role          string    `json:"role"`
	PartnerStatus *string   `json:"partner_status,omitempty"`
	ReferralCode  string    `json:"referral_code,omitempty"`
}

func (s *Service) Organizations(ctx context.Context, userID uuid.UUID) ([]OrgView, error) {
	rows, err := partnerdb.New(s.pool).OrgsOfUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]OrgView, len(rows))
	for i, r := range rows {
		out[i] = OrgView{ID: r.ID, Type: string(r.Type), Name: r.Name, Role: string(r.Role)}
		if r.PartnerStatus != nil {
			ps := string(*r.PartnerStatus)
			out[i].PartnerStatus = &ps
			out[i].ReferralCode = r.ReferralCode
		}
	}
	return out, nil
}

// ---------- join flow (onboarding) ----------

type OnboardingInput struct {
	Type     string `json:"type"` // merchant | partner
	Name     string `json:"name"`
	Country  string `json:"country"`
	Phone    string `json:"phone"`
	Locale   string `json:"locale"`
	Merchant *struct {
		SellingNow   *bool    `json:"selling_now"`
		SellingWhere []string `json:"selling_where"`
		RevenueBand  string   `json:"revenue_band"`
		Industry     string   `json:"industry"`
	} `json:"merchant,omitempty"`
	Partner *struct {
		Company         string   `json:"company"`
		Website         string   `json:"website"`
		Services        []string `json:"services"`
		TeamSize        string   `json:"team_size"`
		AcceptAgreement bool     `json:"accept_agreement"`
	} `json:"partner,omitempty"`
	Attribution *struct {
		UTM     map[string]string `json:"utm"`
		Ref     string            `json:"ref"`
		Landing string            `json:"landing_url"`
	} `json:"attribution,omitempty"`
}

type OnboardingResult struct {
	OrgID    uuid.UUID `json:"org_id"`
	OrgType  string    `json:"org_type"`
	Warnings []string  `json:"warnings"`
	Next     string    `json:"next"` // create_store | partner_dashboard
}

var partnerServices = map[string]bool{"theme_development": true, "store_setup": true, "marketing": true, "integrations": true}

func emailDomain(email string) string {
	_, d, _ := strings.Cut(strings.ToLower(email), "@")
	return d
}

// Onboard saves the join-flow answers (specs 05 §2). Merchants get their
// personal organization; partners a pending partner organization that ops
// approves before revenue share applies.
func (s *Service) Onboard(ctx context.Context, userID uuid.UUID, in OnboardingInput, ip netip.Addr) (OnboardingResult, error) {
	u, err := s.ids.UpdateOnboarding(ctx, userID, identity.OnboardingInput{Name: in.Name, Country: in.Country, Phone: in.Phone, Locale: in.Locale})
	if err != nil {
		return OnboardingResult{}, err
	}
	res := OnboardingResult{Warnings: []string{}}
	disposable := disposableDomains[emailDomain(u.Email)]
	q := partnerdb.New(s.pool)

	if a := in.Attribution; a != nil {
		var refOrg *uuid.UUID
		if a.Ref != "" {
			if org, err := q.GetOrgByReferral(ctx, a.Ref); err == nil && org.Type == partnerdb.OrgTypePartner {
				refOrg = &org.ID
			}
		}
		utm, _ := json.Marshal(a.UTM)
		if a.UTM == nil {
			utm = []byte("{}")
		}
		typ := partnerdb.OrgTypeMerchant
		if in.Type == "partner" {
			typ = partnerdb.OrgTypePartner
		}
		landing := a.Landing
		if len(landing) > 2000 {
			landing = landing[:2000]
		}
		if err := q.InsertSignupAttribution(ctx, partnerdb.InsertSignupAttributionParams{UserID: u.ID, SignupType: typ,
			Utm: utm, ReferralOrgID: refOrg, LandingUrl: &landing}); err != nil {
			return OnboardingResult{}, err
		}
	}

	switch in.Type {
	case "merchant", "":
		if disposable {
			res.Warnings = append(res.Warnings, "disposable_email")
		}
		if m := in.Merchant; m != nil {
			if err := q.UpsertMerchantProfile(ctx, partnerdb.UpsertMerchantProfileParams{UserID: u.ID, SellingNow: m.SellingNow,
				SellingWhere: nonNil(m.SellingWhere), RevenueBand: strPtr(m.RevenueBand), Industry: strPtr(m.Industry)}); err != nil {
				return OnboardingResult{}, err
			}
		}
		if res.OrgID, err = s.PersonalOrg(ctx, u); err != nil {
			return OnboardingResult{}, err
		}
		res.OrgType, res.Next = "merchant", "create_store"
	case "partner":
		p := in.Partner
		if p == nil || strings.TrimSpace(p.Company) == "" {
			return OnboardingResult{}, errs.Invalid("invalid_partner_profile", "Enter your company name.",
				errs.FieldError{Field: "partner.company", Code: "required", Message: "Enter your company name."})
		}
		if !p.AcceptAgreement {
			return OnboardingResult{}, errs.Invalid("agreement_required", "Accept the partner agreement to continue.",
				errs.FieldError{Field: "partner.accept_agreement", Code: "required"})
		}
		if disposable {
			return OnboardingResult{}, errs.Invalid("disposable_email", "Partners must sign up with a permanent business email address.")
		}
		for _, sv := range p.Services {
			if !partnerServices[sv] {
				return OnboardingResult{}, errs.Invalid("invalid_service", "Unknown service: "+sv)
			}
		}
		if p.Website != "" {
			if wu, err := url.Parse(p.Website); err != nil || (wu.Scheme != "https" && wu.Scheme != "http") || wu.Host == "" {
				return OnboardingResult{}, errs.Invalid("invalid_website", "Enter a full website address, e.g. https://agency.example.")
			}
		}
		var ipPtr *netip.Addr
		if ip.IsValid() {
			ipPtr = &ip
		}
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			tq := partnerdb.New(tx)
			pending := partnerdb.PartnerStatusPending
			org, err := tq.CreateOrg(ctx, partnerdb.CreateOrgParams{ID: ids.New(), Type: partnerdb.OrgTypePartner,
				Name: strings.TrimSpace(p.Company), Country: u.Country, BillingEmail: &u.Email, ReferralCode: referralCode(), PartnerStatus: &pending})
			if err != nil {
				return err
			}
			res.OrgID = org.ID
			if err := tq.AddOrgMember(ctx, partnerdb.AddOrgMemberParams{OrgID: org.ID, UserID: u.ID, Role: partnerdb.OrgRoleOwner}); err != nil {
				return err
			}
			return tq.InsertPartnerProfile(ctx, partnerdb.InsertPartnerProfileParams{OrgID: org.ID, Website: strPtr(p.Website),
				Services: nonNil(p.Services), TeamSize: strPtr(p.TeamSize), AgreementVersion: AgreementVersion, AgreementIp: ipPtr})
		})
		if err != nil {
			return OnboardingResult{}, wrap(err)
		}
		res.OrgType, res.Next = "partner", "partner_dashboard"
	default:
		return OnboardingResult{}, errs.Invalid("invalid_type", "Type must be merchant or partner.")
	}
	return res, nil
}

func strPtr(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ---------- store chooser ----------

type ChooserStore struct {
	ID           uuid.UUID  `json:"id"`
	Handle       string     `json:"handle"`
	Name         string     `json:"name"`
	Status       string     `json:"status"`
	Development  bool       `json:"is_development"`
	OrgID        *uuid.UUID `json:"org_id,omitempty"`
	OrgName      *string    `json:"org_name,omitempty"`
	Role         string     `json:"role"` // owner | staff | collaborator
	Plan         *string    `json:"plan,omitempty"`
	LastOpenedAt *time.Time `json:"last_opened_at,omitempty"`
}

func (s *Service) Chooser(ctx context.Context, userID uuid.UUID, query string, orgID *uuid.UUID, limit, offset int) ([]ChooserStore, bool, error) {
	limit = min(max(limit, 1), 100)
	p := partnerdb.ChooserStoresParams{UserID: userID, OrgID: orgID, Lim: int32(limit + 1), Off: int32(max(offset, 0))} //nolint:gosec // bounded
	if query = strings.TrimSpace(query); query != "" {
		esc := strings.NewReplacer("%", `\%`, "_", `\_`).Replace(query)
		p.Q = &esc
	}
	rows, err := partnerdb.New(s.pool).ChooserStores(ctx, p)
	if err != nil {
		return nil, false, err
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	out := make([]ChooserStore, len(rows))
	for i, r := range rows {
		out[i] = ChooserStore{ID: r.ID, Handle: r.Handle, Name: r.Name, Status: string(r.Status), Development: r.IsDevelopment,
			OrgID: r.OrgID, OrgName: r.OrgName, Role: string(r.Kind), Plan: r.PlanKey, LastOpenedAt: r.LastOpenedAt}
	}
	return out, more, nil
}

// RecordVisit remembers the last opened store (chooser ordering, specs 05 §3).
func (s *Service) RecordVisit(ctx context.Context, userID, storeID uuid.UUID) error {
	if ok, err := s.authz.CanAccessStore(ctx, storeID); err != nil || !ok {
		return store.ErrNotFound
	}
	return partnerdb.New(s.pool).RecordVisit(ctx, partnerdb.RecordVisitParams{UserID: userID, StoreID: storeID})
}

// ---------- organization team ----------

func (s *Service) InviteOrgMember(ctx context.Context, inviter identity.User, orgID uuid.UUID, email, role string) error {
	if err := s.requireOrgRole(ctx, inviter.ID, orgID, partnerdb.OrgRoleOwner, partnerdb.OrgRoleAdmin); err != nil {
		return err
	}
	r := partnerdb.OrgRole(role)
	if !r.Valid() || r == partnerdb.OrgRoleOwner {
		return errs.Invalid("invalid_role", "Role must be admin, builder or finance.")
	}
	addr, err := identity.NormalizeEmail(email)
	if err != nil {
		return err
	}
	org, err := partnerdb.New(s.pool).GetOrg(ctx, orgID)
	if err != nil {
		return ErrOrgNotFound
	}
	token := crypto.NewToken()
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := partnerdb.New(tx).InsertOrgInvitation(ctx, partnerdb.InsertOrgInvitationParams{ID: ids.New(), OrgID: orgID, Email: addr,
			Role: r, TokenHash: crypto.HashToken(token), InvitedBy: inviter.ID, ExpiresAt: time.Now().Add(orgInviteTTL)}); err != nil {
			return err
		}
		_, err := s.jobs.InsertTx(ctx, tx, identity.SendEmailArgs{Template: identity.EmailOrgInvitation, To: addr,
			Locale: i18n.Negotiate(inviter.Locale, ""), Vars: map[string]string{"name": addr, "org": org.Name,
				"inviter": displayName(inviter), "role": role, "link": s.adminURL + "/organizations/accept?token=" + url.QueryEscape(token)}}, nil)
		return err
	})
}

// AcceptOrgInvitation joins the organization (verified matching email only).
func (s *Service) AcceptOrgInvitation(ctx context.Context, u identity.User, token string) (uuid.UUID, error) {
	if u.EmailVerifiedAt == nil {
		return uuid.Nil, errs.Forbidden("email_unverified", "Verify your email address first.")
	}
	var orgID uuid.UUID
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := partnerdb.New(tx)
		inv, err := q.AcceptOrgInvitation(ctx, crypto.HashToken(token))
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Invalid("invalid_invitation", "This invitation is invalid, expired or was already used.")
		}
		if err != nil {
			return err
		}
		if !strings.EqualFold(inv.Email, u.Email) {
			return errs.Forbidden("invitation_email_mismatch", "This invitation was sent to a different email address.")
		}
		orgID = inv.OrgID
		return q.AddOrgMember(ctx, partnerdb.AddOrgMemberParams{OrgID: inv.OrgID, UserID: u.ID, Role: inv.Role})
	})
	return orgID, wrap(err)
}

// ---------- partner: stores & development stores ----------

func (s *Service) requirePartner(ctx context.Context, userID, orgID uuid.UUID, roles ...partnerdb.OrgRole) (partnerdb.Organization, error) {
	if err := s.requireOrgRole(ctx, userID, orgID, roles...); err != nil {
		return partnerdb.Organization{}, err
	}
	org, err := partnerdb.New(s.pool).GetOrg(ctx, orgID)
	if err != nil {
		return org, ErrOrgNotFound
	}
	if org.Type != partnerdb.OrgTypePartner {
		return org, ErrNotPartnerOrg
	}
	return org, nil
}

var builders = []partnerdb.OrgRole{partnerdb.OrgRoleOwner, partnerdb.OrgRoleAdmin, partnerdb.OrgRoleBuilder}

func (s *Service) PartnerStores(ctx context.Context, userID, orgID uuid.UUID) ([]partnerdb.PartnerStoresRow, error) {
	if _, err := s.requirePartner(ctx, userID, orgID, builders...); err != nil {
		return nil, err
	}
	return partnerdb.New(s.pool).PartnerStores(ctx, &orgID)
}

// CreateDevStore provisions a free development store (specs 05 §4): full
// features, test-mode payments only, password protected until transferred.
func (s *Service) CreateDevStore(ctx context.Context, u identity.User, orgID uuid.UUID, in store.CreateInput) (store.Created, error) {
	if _, err := s.requirePartner(ctx, u.ID, orgID, builders...); err != nil {
		return store.Created{}, err
	}
	in.OrgID, in.Development = &orgID, true
	return s.stores.Create(ctx, u, in)
}

// ---------- collaborator requests ----------

func (s *Service) storeByDomain(ctx context.Context, domain string) (uuid.UUID, error) {
	q := partnerdb.New(s.pool)
	domain = strings.TrimSpace(strings.ToLower(domain))
	domain = strings.TrimPrefix(strings.TrimPrefix(domain, "https://"), "http://")
	domain = strings.TrimSuffix(strings.SplitN(domain, "/", 2)[0], ".")
	if host, err := tenancy.NormalizeHost(domain); err == nil {
		if id, err := q.StoreIDByHost(ctx, host); err == nil {
			return id, nil
		}
	}
	if id, err := q.StoreIDByHandle(ctx, domain); err == nil { // plain handle
		return id, nil
	}
	return uuid.Nil, errs.NotFound("store_not_found", "No store found at that address.")
}

type CollabRequestInput struct {
	StoreDomain string   `json:"store_domain"`
	Permissions []string `json:"permissions"`
	Message     string   `json:"message"`
}

// RequestCollaborator asks a store owner for collaborator access (specs 05 §4).
func (s *Service) RequestCollaborator(ctx context.Context, u identity.User, orgID uuid.UUID, in CollabRequestInput) (uuid.UUID, error) {
	org, err := s.requirePartner(ctx, u.ID, orgID, builders...)
	if err != nil {
		return uuid.Nil, err
	}
	if len(in.Permissions) == 0 {
		return uuid.Nil, errs.Invalid("permissions_required", "Choose the permissions you need.")
	}
	for _, p := range in.Permissions {
		perm := authz.Permission(p)
		if !perm.Valid() || authz.CollaboratorForbidden[perm] || authz.OwnerOnly[perm] {
			return uuid.Nil, errs.Invalid("invalid_permission", "Collaborators can't request "+p+".")
		}
	}
	if len(in.Message) > 2000 {
		return uuid.Nil, errs.Invalid("message_too_long", "The message can be at most 2000 characters.")
	}
	storeID, err := s.storeByDomain(ctx, in.StoreDomain)
	if err != nil {
		return uuid.Nil, err
	}
	req, err := partnerdb.New(s.pool).InsertCollabRequest(ctx, partnerdb.InsertCollabRequestParams{ID: ids.New(), StoreID: storeID,
		PartnerOrgID: orgID, RequestedByUserID: u.ID, Permissions: in.Permissions, Message: strings.TrimSpace(in.Message),
		ExpiresAt: time.Now().Add(collabRequestTTL)})
	if isUnique(err) {
		return uuid.Nil, errs.Conflict("request_pending", "You already have a pending request for this store.")
	}
	if err != nil {
		return uuid.Nil, err
	}
	vars := map[string]string{"partner": org.Name, "permissions": strings.Join(in.Permissions, ", "), "message": in.Message,
		"event": req.ID.String()}
	if err := s.notify.NotifyOwner(ctx, storeID, "collaborator_request", vars); err != nil {
		s.log.WarnContext(ctx, "collaborator request notification failed", slog.Any("error", err))
	}
	return req.ID, nil
}

type CollabRequestView struct {
	ID          uuid.UUID `json:"id"`
	PartnerName string    `json:"partner_name"`
	Permissions []string  `json:"permissions"`
	Message     string    `json:"message"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func (s *Service) StoreCollabRequests(ctx context.Context) ([]CollabRequestView, error) {
	if err := authz.Require(ctx, authz.StaffView); err != nil {
		return nil, err
	}
	sc, _ := tenancy.FromContext(ctx)
	rows, err := partnerdb.New(s.pool).CollabRequestsForStore(ctx, partnerdb.CollabRequestsForStoreParams{StoreID: sc.ID})
	if err != nil {
		return nil, err
	}
	out := make([]CollabRequestView, len(rows))
	for i, r := range rows {
		out[i] = CollabRequestView{ID: r.ID, PartnerName: r.PartnerName, Permissions: r.Permissions, Message: r.Message,
			Status: string(r.Status), CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt}
	}
	return out, nil
}

// DecideCollabRequest approves or declines (staff.manage). Approval grants the
// requested permissions minus anything collaborators may never hold, effective
// immediately, and is audited on the store.
func (s *Service) DecideCollabRequest(ctx context.Context, requestID uuid.UUID, approve bool, expiresAt *time.Time) error {
	if err := authz.Require(ctx, authz.StaffManage); err != nil {
		return err
	}
	sc, _ := tenancy.FromContext(ctx)
	e, _ := authz.FromContext(ctx)
	status := partnerdb.CollabStatusDeclined
	if approve {
		status = partnerdb.CollabStatusApproved
	}
	var req partnerdb.CollaboratorRequest
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := partnerdb.New(tx)
		var err error
		req, err = q.DecideCollabRequest(ctx, partnerdb.DecideCollabRequestParams{ID: requestID, StoreID: sc.ID, Status: status, DecidedBy: &e.UserID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("request_not_found", "Request not found, expired or already decided.")
		}
		if err != nil || !approve {
			return err
		}
		perms := make([]string, 0, len(req.Permissions))
		for _, p := range req.Permissions {
			if perm := authz.Permission(p); perm.Valid() && !authz.CollaboratorForbidden[perm] && !authz.OwnerOnly[perm] {
				perms = append(perms, p)
			}
		}
		return q.InsertCollaboratorMember(ctx, partnerdb.InsertCollaboratorMemberParams{StoreID: sc.ID, UserID: req.RequestedByUserID,
			Permissions: perms, ExpiresAt: expiresAt})
	})
	if err != nil {
		return wrap(err)
	}
	s.authz.Invalidate(ctx, sc.ID)
	err = s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		return audit.Write(ctx, tx, audit.Entry{Action: "collaborator.request_" + string(status), ResourceType: "collaborator_request",
			ResourceID: requestID.String(), Metadata: map[string]any{"user_id": req.RequestedByUserID.String(), "permissions": req.Permissions}})
	})
	if err != nil {
		return wrap(err)
	}
	if approve {
		if u, err := s.ids.UserByID(ctx, req.RequestedByUserID); err == nil {
			_ = s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
				return s.notify.Send(ctx, tx, notify.Email{Type: "collaborator_approved", To: u.Email, Name: u.Name, Locale: u.Locale,
					EventID: requestID.String(), RelatedType: "collaborator_request", RelatedID: requestID.String(),
					Vars: map[string]string{"store": sc.Name}, Link: s.adminURL + "/store/" + sc.Handle})
			})
		}
	}
	return nil
}

func (s *Service) PartnerCollabRequests(ctx context.Context, userID, orgID uuid.UUID) ([]partnerdb.CollabRequestsOfPartnerRow, error) {
	if _, err := s.requirePartner(ctx, userID, orgID, builders...); err != nil {
		return nil, err
	}
	return partnerdb.New(s.pool).CollabRequestsOfPartner(ctx, orgID)
}

// ---------- store transfers ----------

// StartTransfer sends a development store to a client (specs 05 §4). Called in
// the store's admin context by its owner (the partner).
func (s *Service) StartTransfer(ctx context.Context, u identity.User, toEmail string, keepCollaborator bool) error {
	if err := authz.Require(ctx, authz.StoreTransfer); err != nil {
		return err
	}
	sc, _ := tenancy.FromContext(ctx)
	st, err := partnerdb.New(s.pool).GetStoreBasics(ctx, sc.ID)
	if err != nil {
		return store.ErrNotFound
	}
	if !st.IsDevelopment || st.OrgID == nil {
		return errs.Invalid("not_a_development_store", "Only development stores can be transferred to a client.")
	}
	if _, err := s.requirePartner(ctx, u.ID, *st.OrgID, partnerdb.OrgRoleOwner, partnerdb.OrgRoleAdmin); err != nil {
		return err
	}
	email, err := identity.NormalizeEmail(toEmail)
	if err != nil {
		return err
	}
	org, _ := partnerdb.New(s.pool).GetOrg(ctx, *st.OrgID)
	token := crypto.NewToken()
	var t partnerdb.StoreTransfer
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		t, err = partnerdb.New(tx).InsertTransfer(ctx, partnerdb.InsertTransferParams{ID: ids.New(), StoreID: sc.ID, FromOrgID: *st.OrgID,
			ToEmail: email, TokenHash: crypto.HashToken(token), KeepCollaborator: keepCollaborator, ExpiresAt: time.Now().Add(transferTTL)})
		if isUnique(err) {
			return errs.Conflict("transfer_pending", "A transfer of this store is already pending.")
		}
		return err
	})
	if err != nil {
		return wrap(err)
	}
	return s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		if err := s.notify.Send(ctx, tx, notify.Email{Type: "transfer_request", To: email, Locale: u.Locale, EventID: t.ID.String(),
			RelatedType: "store_transfer", RelatedID: t.ID.String(), Vars: map[string]string{"partner": org.Name, "store": sc.Name},
			Link: s.adminURL + "/transfers/accept?token=" + url.QueryEscape(token)}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "store.transfer_started", ResourceType: "store_transfer", ResourceID: t.ID.String(),
			Metadata: map[string]any{"to_email": email}})
	})
}

// AcceptTransfer makes the client the owner: the store moves to the client's
// organization, leaves development mode and starts a trial; the partner keeps
// collaborator access if chosen and the referral is recorded for revenue share.
func (s *Service) AcceptTransfer(ctx context.Context, u identity.User, token, plan string) (uuid.UUID, error) {
	if u.EmailVerifiedAt == nil {
		return uuid.Nil, errs.Forbidden("email_unverified", "Verify your email address first.")
	}
	clientOrg, err := s.PersonalOrg(ctx, u)
	if err != nil {
		return uuid.Nil, err
	}
	var t partnerdb.StoreTransfer
	var partnerOwner uuid.UUID
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := partnerdb.New(tx)
		var err error
		t, err = q.GetPendingTransferByToken(ctx, crypto.HashToken(token))
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Invalid("invalid_transfer", "This transfer is invalid, expired or was already accepted.")
		}
		if err != nil {
			return err
		}
		if !strings.EqualFold(t.ToEmail, u.Email) {
			return errs.Forbidden("transfer_email_mismatch", "This transfer was sent to a different email address.")
		}
		if partnerOwner, err = q.StoreOwner(ctx, t.StoreID); err != nil {
			return err
		}
		if err := q.MoveStoreToOrg(ctx, partnerdb.MoveStoreToOrgParams{ID: t.StoreID, OrgID: &clientOrg}); err != nil {
			return err
		}
		if partnerOwner != u.ID {
			if t.KeepCollaborator {
				if err := q.DemoteOwner(ctx, partnerdb.DemoteOwnerParams{StoreID: t.StoreID, UserID: partnerOwner,
					Permissions: collaboratorDefaults()}); err != nil {
					return err
				}
			} else if err := q.RemoveMember(ctx, partnerdb.RemoveMemberParams{StoreID: t.StoreID, UserID: partnerOwner}); err != nil {
				return err
			}
		}
		if err := q.UpsertOwner(ctx, partnerdb.UpsertOwnerParams{StoreID: t.StoreID, UserID: u.ID}); err != nil {
			return err
		}
		if err := s.billing.ConvertDevelopment(ctx, tx, t.StoreID, plan); err != nil {
			return err
		}
		if err := q.InsertReferral(ctx, partnerdb.InsertReferralParams{ID: ids.New(), PartnerOrgID: t.FromOrgID, StoreID: t.StoreID,
			Source: "transfer", ShareMonths: ReferralShareMonths, SharePercent: numeric(ReferralSharePct),
			EndsAt: time.Now().AddDate(0, ReferralShareMonths, 0)}); err != nil {
			return err
		}
		return q.CompleteTransfer(ctx, partnerdb.CompleteTransferParams{ID: t.ID, ToOrgID: &clientOrg})
	})
	if err != nil {
		return uuid.Nil, wrap(err)
	}
	s.authz.Invalidate(ctx, t.StoreID)
	s.billing.InvalidatePlan(ctx, t.StoreID)
	_ = s.resolver.InvalidateStore(ctx, t.StoreID)
	actor := audit.Actor{Type: "user", ID: u.ID.String(), Name: u.Email}
	_ = s.tdb.WithStore(audit.WithActor(ctx, actor), t.StoreID, func(tx db.TenantTx) error {
		return audit.Write(audit.WithActor(ctx, actor), tx, audit.Entry{Action: "store.transfer_accepted", ResourceType: "store_transfer",
			ResourceID: t.ID.String(), Metadata: map[string]any{"from_org_id": t.FromOrgID.String(), "to_org_id": clientOrg.String()}})
	})
	if err := s.notify.NotifyOwner(ctx, t.StoreID, "transfer_accepted", map[string]string{"owner": u.Email, "event": t.ID.String()}); err != nil {
		s.log.WarnContext(ctx, "transfer notification failed", slog.Any("error", err))
	}
	return t.StoreID, nil
}

// collaboratorDefaults is what a partner keeps after transferring a store they
// built: everything except what collaborators may never hold.
func collaboratorDefaults() []string {
	var out []string
	for _, p := range authz.All() {
		if !authz.CollaboratorForbidden[p] && !authz.OwnerOnly[p] && !authz.OwnerDefault[p] {
			out = append(out, string(p))
		}
	}
	return out
}

func (s *Service) PartnerTransfers(ctx context.Context, userID, orgID uuid.UUID) ([]partnerdb.TransfersOfOrgRow, error) {
	if _, err := s.requirePartner(ctx, userID, orgID, builders...); err != nil {
		return nil, err
	}
	return partnerdb.New(s.pool).TransfersOfOrg(ctx, orgID)
}

func (s *Service) Earnings(ctx context.Context, userID, orgID uuid.UUID) ([]partnerdb.PartnerEarning, []partnerdb.PartnerPayout, error) {
	if _, err := s.requirePartner(ctx, userID, orgID, partnerdb.OrgRoleOwner, partnerdb.OrgRoleAdmin, partnerdb.OrgRoleFinance); err != nil {
		return nil, nil, err
	}
	q := partnerdb.New(s.pool)
	e, err := q.PartnerEarnings(ctx, orgID)
	if err != nil {
		return nil, nil, err
	}
	p, err := q.PartnerPayouts(ctx, orgID)
	return e, p, err
}

func numeric(s string) (n pgtype.Numeric) {
	_ = n.Scan(s)
	return n
}
