// Package orgs is the organization admin for brands with several stores
// (specs-v2/65): the stores together (KPIs and totals in a reporting
// currency), org roles that give store access across chosen stores,
// cross-store reports, one-way product sync, policy templates and the org
// audit log.
//
// Organizations are platform data (sooquna_platform). Store data is read
// and written only store by store (WithStore), under the acting member's
// own permissions in that store — never with BYPASSRLS. A store the
// member can't see is listed as such, not read.
package orgs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var (
	ErrNotFound  = errs.NotFound("organization_not_found", "Organization not found.")
	ErrForbidden = errs.Forbidden("org_permission_denied", "Your role in this organization doesn't allow this.")
)

type Service struct {
	pool      *pgxpool.Pool // sooquna_platform: organizations
	tdb       *db.TenantDB  // store data, store by store
	authz     *authz.Service
	ids       *identity.Service
	analytics *analytics.Service
	catalog   *catalog.Service
	content   *content.Service
	stores    *tenancy.Resolver
	log       *slog.Logger
	now       func() time.Time
}

func NewService(pool *pgxpool.Pool, tdb *db.TenantDB, az *authz.Service, idsvc *identity.Service, an *analytics.Service, cat *catalog.Service,
	cont *content.Service, stores *tenancy.Resolver, log *slog.Logger) *Service {
	return &Service{pool: pool, tdb: tdb, authz: az, ids: idsvc, analytics: an, catalog: cat, content: cont, stores: stores, log: log, now: time.Now}
}

// SetClock is for tests.
func (s *Service) SetClock(now func() time.Time) { s.now = now }

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// Actor is who acts in the org admin.
type Actor struct {
	UserID uuid.UUID
	Name   string
}

// role is the actor's role in the org (owner | admin | builder | finance).
func (s *Service) role(ctx context.Context, a Actor, orgID uuid.UUID) (string, error) {
	var role string
	err := s.pool.QueryRow(ctx, `SELECT m.role::text FROM organization_members m JOIN organizations o ON o.id = m.org_id
		WHERE m.org_id = $1 AND m.user_id = $2 AND o.type = 'merchant'`, orgID, a.UserID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return role, err
}

// require: the actor's org role is one of roles.
func (s *Service) require(ctx context.Context, a Actor, orgID uuid.UUID, roles ...string) (string, error) {
	role, err := s.role(ctx, a, orgID)
	if err != nil {
		return "", err
	}
	if !slices.Contains(roles, role) {
		return role, ErrForbidden
	}
	return role, nil
}

var (
	viewers  = []string{"owner", "admin", "builder", "finance"}
	managers = []string{"owner", "admin"}
	builders = []string{"owner", "admin", "builder"}
)

// log writes the org audit log.
func (s *Service) record(ctx context.Context, orgID uuid.UUID, a Actor, action string, store *uuid.UUID, meta map[string]any) {
	raw, _ := json.Marshal(meta)
	if _, err := s.pool.Exec(ctx, `INSERT INTO org_audit_log (org_id, id, actor_id, actor_name, action, store_ref, metadata) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		orgID, ids.New(), a.UserID, a.Name, action, store, raw); err != nil {
		s.log.WarnContext(ctx, "orgs: audit log", slog.Any("error", err))
	}
}

// Store is one of the org's stores.
type Store struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name"`
	Handle   string    `json:"handle"`
	Currency string    `json:"currency"`
	Status   string    `json:"status"`
}

func (s *Service) orgStores(ctx context.Context, orgID uuid.UUID) ([]Store, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, handle::text, currency, status::text FROM stores WHERE org_id = $1 AND status <> 'closed'
		ORDER BY created_at`, orgID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Store, error) {
		var x Store
		err := r.Scan(&x.ID, &x.Name, &x.Handle, &x.Currency, &x.Status)
		return x, err
	})
}

// inStore runs fn in a store as the actor, with their own permissions there
// (ok false: they aren't a member).
func (s *Service) inStore(ctx context.Context, a Actor, storeID uuid.UUID, fn func(ctx context.Context, eff authz.Effective) error) (bool, error) {
	eff, err := s.authz.Effective(ctx, storeID, a.UserID)
	if errors.Is(err, authz.ErrNotMember) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return false, err
	}
	ctx = tenancy.NewContext(ctx, sc)
	ctx = authz.WithEffective(ctx, eff)
	ctx = audit.WithActor(ctx, audit.Actor{Type: "user", ID: a.UserID.String(), Name: a.Name})
	return true, fn(ctx, eff)
}

// ---------- settings ----------

type Settings struct {
	ID                uuid.UUID         `json:"id"`
	Name              string            `json:"name"`
	Role              string            `json:"role"` // the viewer's
	ReportingCurrency string            `json:"reporting_currency"`
	FXRates           map[string]string `json:"fx_rates"` // 1 unit of the key currency in the reporting currency
	RequireMFA        bool              `json:"require_mfa"`
	Stores            []Store           `json:"stores"`
}

func (s *Service) Settings(ctx context.Context, a Actor, orgID uuid.UUID) (Settings, error) {
	role, err := s.require(ctx, a, orgID, viewers...)
	if err != nil {
		return Settings{}, err
	}
	out := Settings{ID: orgID, Role: role, FXRates: map[string]string{}}
	var cur *string
	var rates []byte
	if err := s.pool.QueryRow(ctx, `SELECT name, reporting_currency, fx_rates, require_mfa FROM organizations WHERE id = $1`, orgID).
		Scan(&out.Name, &cur, &rates, &out.RequireMFA); err != nil {
		return out, err
	}
	_ = json.Unmarshal(rates, &out.FXRates)
	if out.Stores, err = s.orgStores(ctx, orgID); err != nil {
		return out, err
	}
	out.ReportingCurrency = deref(cur)
	if out.ReportingCurrency == "" && len(out.Stores) > 0 {
		out.ReportingCurrency = out.Stores[0].Currency
	}
	return out, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

type SettingsInput struct {
	ReportingCurrency string            `json:"reporting_currency"`
	FXRates           map[string]string `json:"fx_rates"`
	RequireMFA        bool              `json:"require_mfa"`
}

// UpdateSettings sets the reporting currency, its rates and the MFA rule.
// Turning on MFA suspends org-granted store access of members without a
// second factor (they get it back when granted again after setting one up).
func (s *Service) UpdateSettings(ctx context.Context, a Actor, orgID uuid.UUID, in SettingsInput) (Settings, error) {
	if _, err := s.require(ctx, a, orgID, managers...); err != nil {
		return Settings{}, err
	}
	in.ReportingCurrency = strings.ToUpper(strings.TrimSpace(in.ReportingCurrency))
	if len(in.ReportingCurrency) != 3 {
		return Settings{}, fieldErr("reporting_currency", "invalid", "Choose a currency.")
	}
	stores, err := s.orgStores(ctx, orgID)
	if err != nil {
		return Settings{}, err
	}
	rates := map[string]string{}
	for _, st := range stores {
		if st.Currency == in.ReportingCurrency {
			continue
		}
		v := strings.TrimSpace(in.FXRates[st.Currency])
		r, ok := new(big.Rat).SetString(v)
		if !ok || r.Sign() <= 0 {
			return Settings{}, fieldErr("fx_rates."+st.Currency, "required", "Enter how much one "+st.Currency+" is in "+in.ReportingCurrency+".")
		}
		rates[st.Currency] = v
	}
	raw, _ := json.Marshal(rates)
	var was bool
	if err := s.pool.QueryRow(ctx, `UPDATE organizations SET reporting_currency = $2, fx_rates = $3, require_mfa = $4, version = version + 1
		WHERE id = $1 RETURNING (SELECT require_mfa FROM organizations WHERE id = $1)`, orgID, in.ReportingCurrency, raw, in.RequireMFA).Scan(&was); err != nil {
		return Settings{}, err
	}
	s.record(ctx, orgID, a, "org.settings_updated", nil, map[string]any{"reporting_currency": in.ReportingCurrency, "require_mfa": in.RequireMFA})
	if in.RequireMFA {
		if err := s.enforceMFA(ctx, a, orgID); err != nil {
			return Settings{}, err
		}
	}
	return s.Settings(ctx, a, orgID)
}

func (s *Service) enforceMFA(ctx context.Context, a Actor, orgID uuid.UUID) error {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT user_id FROM org_member_store_access WHERE org_id = $1`, orgID)
	if err != nil {
		return err
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, u := range users {
		if on, err := s.ids.MFAEnabled(ctx, u); err != nil || on {
			continue
		}
		if err := s.setAccessStatus(ctx, orgID, u, "suspended"); err != nil {
			return err
		}
		s.record(ctx, orgID, a, "org.access_suspended_no_mfa", nil, map[string]any{"user_id": u})
	}
	return nil
}

func (s *Service) setAccessStatus(ctx context.Context, orgID, userID uuid.UUID, status string) error {
	rows, err := s.pool.Query(ctx, `SELECT store_ref FROM org_member_store_access WHERE org_id = $1 AND user_id = $2`, orgID, userID)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, st := range stores {
		if err := s.tdb.WithStore(ctx, st, func(tx db.TenantTx) error {
			_, err := tx.Exec(ctx, `UPDATE store_members SET status = $3 WHERE user_id = $1 AND managed_by_org = $2`, userID, orgID, status)
			return err
		}); err != nil {
			return err
		}
		s.authz.Invalidate(ctx, st)
	}
	return nil
}

// ---------- overview ----------

type StoreKPIs struct {
	Store
	Access    bool    `json:"access"` // the viewer can see its analytics
	Orders    int64   `json:"orders"`
	Sales     float64 `json:"sales"`     // the store's currency
	Converted float64 `json:"converted"` // the reporting currency (-1: no rate)
	Sessions  int64   `json:"sessions"`
	Customers int64   `json:"customers"`
}

type Overview struct {
	Currency string      `json:"currency"`
	From     time.Time   `json:"from"`
	To       time.Time   `json:"to"`
	Stores   []StoreKPIs `json:"stores"`
	Totals   struct {
		Orders    int64   `json:"orders"`
		Sales     float64 `json:"sales"` // reporting currency, stores with access and a rate
		Sessions  int64   `json:"sessions"`
		Customers int64   `json:"customers"`
	} `json:"totals"`
}

// rate converts an amount of currency into the reporting currency (nil:
// no rate set).
func rate(st Settings, currency string) *big.Rat {
	if currency == st.ReportingCurrency {
		return big.NewRat(1, 1)
	}
	r, ok := new(big.Rat).SetString(st.FXRates[currency])
	if !ok || r.Sign() <= 0 {
		return nil
	}
	return r
}

func convert(v float64, r *big.Rat) float64 {
	if r == nil {
		return -1
	}
	f, _ := new(big.Rat).Mul(new(big.Rat).SetFloat64(v), r).Float64()
	return float64(int64(f*1000+0.5)) / 1000
}

// Overview: each store's last days, and the totals.
func (s *Service) Overview(ctx context.Context, a Actor, orgID uuid.UUID, days int) (Overview, error) {
	st, err := s.Settings(ctx, a, orgID)
	if err != nil {
		return Overview{}, err
	}
	if days <= 0 || days > 365 {
		days = 30
	}
	to := s.now().UTC()
	out := Overview{Currency: st.ReportingCurrency, From: to.AddDate(0, 0, -days+1), To: to}
	for _, store := range st.Stores {
		k := StoreKPIs{Store: store, Converted: -1}
		ok, err := s.inStore(ctx, a, store.ID, func(ctx context.Context, eff authz.Effective) error {
			if !eff.Has(authz.AnalyticsView) {
				return nil
			}
			k.Access = true
			return s.tdb.WithStore(ctx, store.ID, func(tx db.TenantTx) error {
				var sales int64
				if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(sum(total), 0) FROM fact_orders WHERE day BETWEEN $1 AND $2 AND NOT cancelled`,
					out.From, out.To).Scan(&k.Orders, &sales); err != nil {
					return err
				}
				k.Sales = minorToMajor(sales, store.Currency)
				if err := tx.QueryRow(ctx, `SELECT count(*) FROM analytics_sessions WHERE day BETWEEN $1 AND $2`, out.From, out.To).Scan(&k.Sessions); err != nil {
					return err
				}
				return tx.QueryRow(ctx, `SELECT count(*) FROM customers WHERE deleted_at IS NULL`).Scan(&k.Customers)
			})
		})
		if err != nil {
			return out, err
		}
		if ok && k.Access {
			k.Converted = convert(k.Sales, rate(st, store.Currency))
			out.Totals.Orders += k.Orders
			out.Totals.Sessions += k.Sessions
			out.Totals.Customers += k.Customers
			if k.Converted >= 0 {
				out.Totals.Sales += k.Converted
			}
		}
		out.Stores = append(out.Stores, k)
	}
	out.Totals.Sales = float64(int64(out.Totals.Sales*1000+0.5)) / 1000
	return out, nil
}

func minorToMajor(v int64, currency string) float64 {
	div := 100.0
	switch currency {
	case "KWD", "BHD", "OMR", "JOD":
		div = 1000
	case "JPY", "KRW":
		div = 1
	}
	return float64(v) / div
}

// ---------- org roles ----------

type Role struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	RoleKey     string    `json:"role_key"`
	Permissions []string  `json:"permissions"`
	Members     int       `json:"members"`
}

func (s *Service) Roles(ctx context.Context, a Actor, orgID uuid.UUID) ([]Role, error) {
	if _, err := s.require(ctx, a, orgID, viewers...); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT r.id, r.name, coalesce(r.role_key, ''), r.permissions,
		(SELECT count(DISTINCT x.user_id) FROM org_member_store_access x WHERE x.org_id = r.org_id AND x.org_role_id = r.id)
		FROM org_access_roles r WHERE r.org_id = $1 ORDER BY r.name`, orgID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Role, error) {
		var x Role
		err := r.Scan(&x.ID, &x.Name, &x.RoleKey, &x.Permissions, &x.Members)
		return x, err
	})
}

type RoleInput struct {
	Name        string   `json:"name"`
	RoleKey     string   `json:"role_key"`
	Permissions []string `json:"permissions"`
}

func (in *RoleInput) validate() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 100 {
		return fieldErr("name", "required", "Give the role a name.")
	}
	if in.RoleKey != "" {
		if _, ok := authz.SystemRoles[in.RoleKey]; !ok || in.RoleKey == "owner" {
			return fieldErr("role_key", "invalid", "Choose a store role.")
		}
		in.Permissions = nil
		return nil
	}
	if len(in.Permissions) == 0 {
		return fieldErr("permissions", "required", "Choose a store role or permissions.")
	}
	for _, p := range in.Permissions {
		if !authz.Permission(p).Valid() {
			return fieldErr("permissions", "invalid", "Unknown permission: "+p)
		}
	}
	return nil
}

// SaveRole creates or changes an org role; a change applies at once to
// every store access granted with it.
func (s *Service) SaveRole(ctx context.Context, a Actor, orgID uuid.UUID, id *uuid.UUID, in RoleInput) (Role, error) {
	if _, err := s.require(ctx, a, orgID, managers...); err != nil {
		return Role{}, err
	}
	if err := in.validate(); err != nil {
		return Role{}, err
	}
	var key *string
	if in.RoleKey != "" {
		key = &in.RoleKey
	}
	perms := in.Permissions
	if perms == nil {
		perms = []string{}
	}
	rid := ids.New()
	if id != nil {
		rid = *id
		tag, err := s.pool.Exec(ctx, `UPDATE org_access_roles SET name = $3, role_key = $4, permissions = $5 WHERE org_id = $1 AND id = $2`,
			orgID, rid, in.Name, key, perms)
		if err != nil {
			return Role{}, nameTaken(err)
		}
		if tag.RowsAffected() == 0 {
			return Role{}, errs.NotFound("org_role_not_found", "Role not found.")
		}
		if err := s.reapplyRole(ctx, orgID, rid); err != nil {
			return Role{}, err
		}
	} else if _, err := s.pool.Exec(ctx, `INSERT INTO org_access_roles (org_id, id, name, role_key, permissions) VALUES ($1, $2, $3, $4, $5)`,
		orgID, rid, in.Name, key, perms); err != nil {
		return Role{}, nameTaken(err)
	}
	s.record(ctx, orgID, a, "org.role_saved", nil, map[string]any{"role_id": rid, "name": in.Name, "role_key": in.RoleKey})
	return Role{ID: rid, Name: in.Name, RoleKey: in.RoleKey, Permissions: perms}, nil
}

func nameTaken(err error) error {
	var pg interface{ SQLState() string }
	if errors.As(err, &pg) && pg.SQLState() == "23505" {
		return fieldErr("name", "taken", "A role with this name exists.")
	}
	return err
}

// DeleteRole removes a role no one holds.
func (s *Service) DeleteRole(ctx context.Context, a Actor, orgID, id uuid.UUID) error {
	if _, err := s.require(ctx, a, orgID, managers...); err != nil {
		return err
	}
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM org_member_store_access WHERE org_id = $1 AND org_role_id = $2`, orgID, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return errs.Conflict("org_role_in_use", "People have access with this role. Change their role first.")
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM org_access_roles WHERE org_id = $1 AND id = $2`, orgID, id); err != nil {
		return err
	}
	s.record(ctx, orgID, a, "org.role_deleted", nil, map[string]any{"role_id": id})
	return nil
}

func (s *Service) roleAccess(ctx context.Context, orgID, roleID uuid.UUID) (*string, []string, error) {
	var key *string
	var perms []string
	err := s.pool.QueryRow(ctx, `SELECT role_key, permissions FROM org_access_roles WHERE org_id = $1 AND id = $2`, orgID, roleID).Scan(&key, &perms)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, fieldErr("org_role_id", "invalid", "Choose a role.")
	}
	return key, perms, err
}

func (s *Service) reapplyRole(ctx context.Context, orgID, roleID uuid.UUID) error {
	key, perms, err := s.roleAccess(ctx, orgID, roleID)
	if err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx, `SELECT user_id, store_ref FROM org_member_store_access WHERE org_id = $1 AND org_role_id = $2`, orgID, roleID)
	if err != nil {
		return err
	}
	type pair struct{ user, store uuid.UUID }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pair, error) {
		var p pair
		err := r.Scan(&p.user, &p.store)
		return p, err
	})
	if err != nil {
		return err
	}
	for _, p := range list {
		if err := s.tdb.WithStore(ctx, p.store, func(tx db.TenantTx) error {
			_, err := tx.Exec(ctx, `UPDATE store_members SET role_key = $3, role_id = NULL, permissions = $4 WHERE user_id = $1 AND managed_by_org = $2`,
				p.user, orgID, key, perms)
			return err
		}); err != nil {
			return err
		}
		s.authz.Invalidate(ctx, p.store)
	}
	return nil
}

// ---------- members and store access ----------

type Access struct {
	StoreID  uuid.UUID `json:"store_id"`
	RoleID   uuid.UUID `json:"role_id"`
	RoleName string    `json:"role_name"`
	Status   string    `json:"status"` // active | suspended (no second factor)
}

type Member struct {
	UserID     uuid.UUID `json:"user_id"`
	Name       string    `json:"name"`
	Email      string    `json:"email"`
	OrgRole    string    `json:"org_role"`
	MFAEnabled bool      `json:"mfa_enabled"`
	Access     []Access  `json:"access"`
}

func (s *Service) Members(ctx context.Context, a Actor, orgID uuid.UUID) ([]Member, error) {
	if _, err := s.require(ctx, a, orgID, viewers...); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT m.user_id, coalesce(u.name, ''), u.email::text, m.role::text FROM organization_members m
		JOIN users u ON u.id = m.user_id WHERE m.org_id = $1 ORDER BY m.role, u.email`, orgID)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Member, error) {
		var m Member
		err := r.Scan(&m.UserID, &m.Name, &m.Email, &m.OrgRole)
		return m, err
	})
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].MFAEnabled, _ = s.ids.MFAEnabled(ctx, list[i].UserID)
		arows, err := s.pool.Query(ctx, `SELECT x.store_ref, x.org_role_id, r.name FROM org_member_store_access x
			JOIN org_access_roles r ON r.org_id = x.org_id AND r.id = x.org_role_id WHERE x.org_id = $1 AND x.user_id = $2`, orgID, list[i].UserID)
		if err != nil {
			return nil, err
		}
		acc, err := pgx.CollectRows(arows, func(r pgx.CollectableRow) (Access, error) {
			var x Access
			err := r.Scan(&x.StoreID, &x.RoleID, &x.RoleName)
			return x, err
		})
		if err != nil {
			return nil, err
		}
		for j := range acc {
			acc[j].Status = "active"
			_ = s.tdb.WithStore(ctx, acc[j].StoreID, func(tx db.TenantTx) error {
				return tx.QueryRow(ctx, `SELECT status::text FROM store_members WHERE user_id = $1`, list[i].UserID).Scan(&acc[j].Status)
			})
		}
		if acc == nil {
			acc = []Access{}
		}
		list[i].Access = acc
	}
	return list, nil
}

type GrantInput struct {
	UserID   uuid.UUID   `json:"user_id"`
	RoleID   uuid.UUID   `json:"role_id"`
	StoreIDs []uuid.UUID `json:"store_ids"`
}

// Grant gives an org member access to stores with an org role: a store
// membership managed by the organization in each (the store's owner keeps
// ownership; an existing staff membership is taken over).
func (s *Service) Grant(ctx context.Context, a Actor, orgID uuid.UUID, in GrantInput) (Member, error) {
	if _, err := s.require(ctx, a, orgID, managers...); err != nil {
		return Member{}, err
	}
	var isMember bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM organization_members WHERE org_id = $1 AND user_id = $2)`, orgID, in.UserID).
		Scan(&isMember); err != nil {
		return Member{}, err
	}
	if !isMember {
		return Member{}, fieldErr("user_id", "not_member", "Invite this person to the organization first.")
	}
	key, perms, err := s.roleAccess(ctx, orgID, in.RoleID)
	if err != nil {
		return Member{}, err
	}
	var requireMFA bool
	if err := s.pool.QueryRow(ctx, `SELECT require_mfa FROM organizations WHERE id = $1`, orgID).Scan(&requireMFA); err != nil {
		return Member{}, err
	}
	if requireMFA {
		if on, err := s.ids.MFAEnabled(ctx, in.UserID); err != nil || !on {
			return Member{}, errs.Conflict("mfa_required", "Your organization requires two-step verification. This person needs to turn it on first.")
		}
	}
	stores, err := s.orgStores(ctx, orgID)
	if err != nil {
		return Member{}, err
	}
	if len(in.StoreIDs) == 0 {
		return Member{}, fieldErr("store_ids", "required", "Choose at least one store.")
	}
	for _, sid := range in.StoreIDs {
		if !slices.ContainsFunc(stores, func(x Store) bool { return x.ID == sid }) {
			return Member{}, fieldErr("store_ids", "invalid", "Choose the organization's stores.")
		}
	}
	for _, sid := range in.StoreIDs {
		err := s.tdb.WithStore(ctx, sid, func(tx db.TenantTx) error {
			tag, err := tx.Exec(ctx, `INSERT INTO store_members (store_id, user_id, kind, role_key, permissions, status, invited_by, invited_at, accepted_at, managed_by_org)
				VALUES ($1, $2, 'staff', $3, $4, 'active', $5, now(), now(), $6)
				ON CONFLICT (store_id, user_id) DO UPDATE SET role_key = $3, role_id = NULL, permissions = $4, status = 'active', managed_by_org = $6,
				  location_ids = NULL, expires_at = NULL
				WHERE store_members.kind <> 'owner'`, tx.StoreID(), in.UserID, key, nonNil(perms), a.UserID, orgID)
			if err != nil || tag.RowsAffected() == 0 {
				return err // the owner: already has everything
			}
			ctx := audit.WithActor(ctx, audit.Actor{Type: "user", ID: a.UserID.String(), Name: a.Name})
			return audit.Write(ctx, tx, audit.Entry{Action: "staff.org_granted", ResourceType: "staff", ResourceID: in.UserID.String(),
				Metadata: map[string]any{"org_id": orgID, "role_key": deref(key), "permissions": perms}})
		})
		if err != nil {
			return Member{}, err
		}
		if _, err := s.pool.Exec(ctx, `INSERT INTO org_member_store_access (org_id, user_id, store_ref, org_role_id, granted_by) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (org_id, user_id, store_ref) DO UPDATE SET org_role_id = $4, granted_by = $5`, orgID, in.UserID, sid, in.RoleID, a.UserID); err != nil {
			return Member{}, err
		}
		s.authz.Invalidate(ctx, sid)
		store := sid
		s.record(ctx, orgID, a, "org.access_granted", &store, map[string]any{"user_id": in.UserID, "role_id": in.RoleID})
	}
	return s.member(ctx, a, orgID, in.UserID)
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

func (s *Service) member(ctx context.Context, a Actor, orgID, userID uuid.UUID) (Member, error) {
	list, err := s.Members(ctx, a, orgID)
	if err != nil {
		return Member{}, err
	}
	for _, m := range list {
		if m.UserID == userID {
			return m, nil
		}
	}
	return Member{}, errs.NotFound("member_not_found", "Member not found.")
}

// Revoke removes the org-granted access of a member: from the given stores,
// or (none given) every store. It takes effect at once (the permission
// cache is dropped).
func (s *Service) Revoke(ctx context.Context, a Actor, orgID, userID uuid.UUID, storeIDs []uuid.UUID) error {
	if _, err := s.require(ctx, a, orgID, managers...); err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx, `SELECT store_ref FROM org_member_store_access WHERE org_id = $1 AND user_id = $2
		AND (cardinality($3::uuid[]) = 0 OR store_ref = ANY($3))`, orgID, userID, nonNilIDs(storeIDs))
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, sid := range stores {
		if err := s.tdb.WithStore(ctx, sid, func(tx db.TenantTx) error {
			tag, err := tx.Exec(ctx, `DELETE FROM store_members WHERE user_id = $1 AND managed_by_org = $2 AND kind <> 'owner'`, userID, orgID)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			ctx := audit.WithActor(ctx, audit.Actor{Type: "user", ID: a.UserID.String(), Name: a.Name})
			return audit.Write(ctx, tx, audit.Entry{Action: "staff.org_revoked", ResourceType: "staff", ResourceID: userID.String(),
				Metadata: map[string]any{"org_id": orgID}})
		}); err != nil {
			return err
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM org_member_store_access WHERE org_id = $1 AND user_id = $2 AND store_ref = $3`, orgID, userID, sid); err != nil {
			return err
		}
		s.authz.Invalidate(ctx, sid)
		store := sid
		s.record(ctx, orgID, a, "org.access_revoked", &store, map[string]any{"user_id": userID})
	}
	return nil
}

func nonNilIDs(list []uuid.UUID) []uuid.UUID {
	if list == nil {
		return []uuid.UUID{}
	}
	return list
}

// ---------- audit log ----------

type AuditEntry struct {
	ID        uuid.UUID      `json:"id"`
	ActorName string         `json:"actor_name"`
	Action    string         `json:"action"`
	StoreID   *uuid.UUID     `json:"store_id"`
	StoreName string         `json:"store_name"`
	Metadata  map[string]any `json:"metadata"`
	CreatedAt time.Time      `json:"created_at"`
}

func (s *Service) AuditLog(ctx context.Context, a Actor, orgID uuid.UUID) ([]AuditEntry, error) {
	if _, err := s.require(ctx, a, orgID, managers...); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT l.id, l.actor_name, l.action, l.store_ref, coalesce(st.name, ''), l.metadata, l.created_at FROM org_audit_log l
		LEFT JOIN stores st ON st.id = l.store_ref WHERE l.org_id = $1 ORDER BY l.created_at DESC LIMIT 500`, orgID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AuditEntry, error) {
		var x AuditEntry
		var meta []byte
		err := r.Scan(&x.ID, &x.ActorName, &x.Action, &x.StoreID, &x.StoreName, &meta, &x.CreatedAt)
		_ = json.Unmarshal(meta, &x.Metadata)
		return x, err
	})
}
