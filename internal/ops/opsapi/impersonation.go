package opsapi

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

var errNoSession = errs.NotFound("impersonation_not_found", "Support session not found.")

type impersonation struct {
	ID            uuid.UUID  `json:"id"`
	OpsUserID     uuid.UUID  `json:"ops_user_id"`
	Operator      string     `json:"operator"`
	StoreID       uuid.UUID  `json:"store_id"`
	StoreHandle   string     `json:"store_handle"`
	StoreName     string     `json:"store_name"`
	UserID        uuid.UUID  `json:"user_id"`
	UserEmail     string     `json:"user_email"`
	Reason        string     `json:"reason"`
	TicketRef     string     `json:"ticket_ref"`
	RequestedMode string     `json:"requested_mode"`
	Mode          string     `json:"mode"`
	Status        string     `json:"status"`
	ApprovedBy    *string    `json:"approved_by"`
	StartedAt     *time.Time `json:"started_at"`
	ExpiresAt     *time.Time `json:"expires_at"`
	EndedAt       *time.Time `json:"ended_at"`
	CreatedAt     time.Time  `json:"created_at"`
}

const impCols = `i.id, i.ops_user_id, u.name, i.store_id, st.handle::text, st.name, i.user_id, us.email::text, i.reason, i.ticket_ref,
	i.requested_mode, i.mode, i.status, a.name, i.started_at, i.expires_at, i.ended_at, i.created_at`

const impFrom = ` FROM impersonation_sessions i JOIN ops_users u ON u.id = i.ops_user_id JOIN stores st ON st.id = i.store_id
	JOIN users us ON us.id = i.user_id LEFT JOIN ops_users a ON a.id = i.approved_by`

func scanImp(r pgx.CollectableRow) (impersonation, error) {
	var x impersonation
	return x, r.Scan(&x.ID, &x.OpsUserID, &x.Operator, &x.StoreID, &x.StoreHandle, &x.StoreName, &x.UserID, &x.UserEmail, &x.Reason, &x.TicketRef,
		&x.RequestedMode, &x.Mode, &x.Status, &x.ApprovedBy, &x.StartedAt, &x.ExpiresAt, &x.EndedAt, &x.CreatedAt)
}

func (s *Service) impersonation(ctx context.Context, id uuid.UUID) (impersonation, error) {
	rows, err := s.d.Platform.Query(ctx, `SELECT `+impCols+impFrom+` WHERE i.id = $1`, id)
	if err != nil {
		return impersonation{}, err
	}
	x, err := pgx.CollectExactlyOneRow(rows, scanImp)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, errNoSession
	}
	return x, err
}

// firstName is what the merchant sees ("Sooquna support (Mona)").
func firstName(name string) string {
	f, _, _ := strings.Cut(strings.TrimSpace(name), " ")
	return f
}

// supportAllowed applies the store's opt-in.
func (s *Service) supportAllowed(ctx context.Context, storeID uuid.UUID) (bool, error) {
	sc, err := s.loadStore(ctx, storeID)
	if err != nil {
		return false, err
	}
	var setting string
	if err := s.d.Platform.QueryRow(ctx, `SELECT support_access FROM store_settings WHERE store_id = $1`, storeID).Scan(&setting); err != nil {
		setting = authz.SupportAccessDefault
	}
	return authz.SupportAccessAllowedFor(setting, sc.Status, sc.Development), nil
}

func (s *Service) httpStartImpersonation(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	storeID, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		UserID    uuid.UUID `json:"user_id"`
		Reason    string    `json:"reason"`
		TicketRef string    `json:"ticket_ref"`
		Mode      string    `json:"mode"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Mode != "write" {
		in.Mode = "read"
	}
	allowed, err := s.supportAllowed(ctx, storeID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, errs.Forbidden("support_access_denied", "This store doesn't allow support access. The owner can turn it on under Settings › Team & roles.")
	}
	var member bool
	if err := s.d.Platform.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM store_members m JOIN users u ON u.id = m.user_id
		WHERE m.store_id = $1 AND m.user_id = $2 AND m.status = 'active' AND u.status = 'active')`, storeID, in.UserID).Scan(&member); err != nil {
		return nil, err
	}
	if !member {
		return nil, errs.Invalid("not_a_member", "Pick an active staff member of this store to act as.")
	}
	id := ids.New()
	status, mode := "active", "read"
	if in.Mode == "write" {
		status = "pending_approval" // a second operator approves writing
	}
	expires := s.now().Add(s.cfg.ImpersonationTTL)
	err = pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		// One open session per operator: end the previous one.
		if _, err := tx.Exec(ctx, `UPDATE impersonation_sessions SET status = 'ended', ended_at = now(), ended_reason = 'replaced'
			WHERE ops_user_id = $1 AND status IN ('active', 'pending_approval')`, o.UserID); err != nil {
			return err
		}
		var started, exp any
		if status == "active" {
			started, exp = s.now(), expires
		}
		_, err := tx.Exec(ctx, `INSERT INTO impersonation_sessions (id, ops_user_id, device_id, store_id, user_id, reason, ticket_ref,
			requested_mode, mode, status, started_at, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			id, o.UserID, o.DeviceID, storeID, in.UserID, strings.TrimSpace(in.Reason), strings.TrimSpace(in.TicketRef), in.Mode, mode, status, started, exp)
		return err
	})
	if err != nil {
		return nil, err
	}
	if status == "active" {
		if err := s.sessionLogged(ctx, o, id, "support.session_started"); err != nil {
			return nil, err
		}
	}
	return s.impersonation(ctx, id)
}

// sessionLogged writes the merchant-visible activity log entry.
func (s *Service) sessionLogged(ctx context.Context, o Operator, id uuid.UUID, action string) error {
	x, err := s.impersonation(ctx, id)
	if err != nil {
		return err
	}
	ctx = audit.WithActor(ctx, audit.Actor{Type: "ops", ID: id.String(), Name: "Sooquna support (" + firstName(x.Operator) + ")"})
	return s.storeAudit(ctx, o, x.StoreID, audit.Entry{Action: action, ResourceType: "support_session", ResourceID: id.String(),
		Metadata: map[string]any{"mode": x.Mode, "acting_as": x.UserEmail, "ticket": x.TicketRef, "expires_at": x.ExpiresAt}})
}

func (s *Service) httpImpersonations(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	rows, err := s.d.Platform.Query(r.Context(), `SELECT `+impCols+impFrom+`
		WHERE i.status IN ('active', 'pending_approval') OR i.created_at > now() - interval '7 days' ORDER BY i.created_at DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scanImp)
	if list == nil {
		list = []impersonation{}
	}
	return map[string]any{"data": list}, err
}

func (s *Service) httpApproveImpersonation(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "sid")
	if err != nil {
		return nil, err
	}
	x, err := s.impersonation(ctx, id)
	if err != nil {
		return nil, err
	}
	if x.OpsUserID == o.UserID {
		return nil, errs.Forbidden("self_approval", "Another operator has to approve your write session.")
	}
	if ok, err := s.supportAllowed(ctx, x.StoreID); err != nil || !ok {
		return nil, errs.Forbidden("support_access_denied", "This store no longer allows support access.")
	}
	tag, err := s.d.Platform.Exec(ctx, `UPDATE impersonation_sessions SET status = 'active', mode = 'write', approved_by = $2, approved_at = now(),
		started_at = now(), expires_at = now() + $3::interval WHERE id = $1 AND status = 'pending_approval'`, id, o.UserID, s.cfg.ImpersonationTTL.String())
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, errs.Conflict("not_pending", "This session isn't waiting for approval.")
	}
	if err := s.sessionLogged(ctx, o, id, "support.session_started"); err != nil {
		return nil, err
	}
	return s.impersonation(ctx, id)
}

func (s *Service) httpRejectImpersonation(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	id, err := uuidArg(r, "sid")
	if err != nil {
		return nil, err
	}
	tag, err := s.d.Platform.Exec(r.Context(), `UPDATE impersonation_sessions SET status = 'rejected', ended_at = now(), ended_reason = 'rejected'
		WHERE id = $1 AND status = 'pending_approval'`, id)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, errs.Conflict("not_pending", "This session isn't waiting for approval.")
	}
	return nil, nil
}

func (s *Service) httpEndImpersonation(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "sid")
	if err != nil {
		return nil, err
	}
	x, err := s.impersonation(ctx, id)
	if err != nil {
		return nil, err
	}
	if x.OpsUserID != o.UserID && !o.Can(PermImpersonateApprove) {
		return nil, errs.Forbidden("not_yours", "Only its operator or an approver can end this session.")
	}
	tag, err := s.d.Platform.Exec(ctx, `UPDATE impersonation_sessions SET status = 'ended', ended_at = now(), ended_reason = 'ended'
		WHERE id = $1 AND status IN ('active', 'pending_approval')`, id)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() > 0 && x.Status == "active" {
		return nil, s.sessionLogged(ctx, o, id, "support.session_ended")
	}
	return nil, nil
}

// ExpireImpersonations closes sessions past their 30 minutes (runs every minute).
func (s *Service) ExpireImpersonations(ctx context.Context) error {
	rows, err := s.d.Platform.Query(ctx, `UPDATE impersonation_sessions SET status = 'expired', ended_at = now(), ended_reason = 'expired'
		WHERE status = 'active' AND expires_at <= now() RETURNING id, ops_user_id, device_id`)
	if err != nil {
		return err
	}
	type ended struct{ id, user, device uuid.UUID }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ended, error) {
		var e ended
		return e, r.Scan(&e.id, &e.user, &e.device)
	})
	if err != nil {
		return err
	}
	for _, e := range list {
		if err := s.sessionLogged(ctx, Operator{UserID: e.user, DeviceID: e.device}, e.id, "support.session_ended"); err != nil {
			s.d.Log.ErrorContext(ctx, "log expired support session", "error", err)
		}
	}
	// Approval requests don't wait forever either.
	_, err = s.d.Platform.Exec(ctx, `UPDATE impersonation_sessions SET status = 'expired', ended_at = now(), ended_reason = 'not_approved'
		WHERE status = 'pending_approval' AND created_at < now() - interval '30 minutes'`)
	return err
}

// ---------- the in-process admin API ----------

var storePathRe = regexp.MustCompile(`^/admin/v1/stores/([0-9a-f-]{36})(/.*)?$`)

// userPaths outside the store a support session may read (the admin app
// needs them to start: who am I, which store is this handle).
var userPaths = map[string]bool{"/admin/v1/me": true, "/admin/v1/me/stores": true, "/admin/v1/me/step-up": true, "/admin/v1/me/organizations": true}

// httpImpersonationProxy runs an admin API request as the session's staff
// member, scoped to the session's store, read-only unless approved.
func (s *Service) httpImpersonationProxy(w http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "sid")
	if err != nil {
		return nil, err
	}
	x, err := s.impersonation(ctx, id)
	if err != nil {
		return nil, err
	}
	if x.OpsUserID != o.UserID {
		return nil, errs.Forbidden("not_yours", "This support session belongs to another operator.")
	}
	if x.Status != "active" || x.ExpiresAt == nil || s.now().After(*x.ExpiresAt) {
		return nil, errs.Forbidden("support_session_ended", "This support session has ended. Start a new one.")
	}
	path := "/" + chi.URLParam(r, "*")
	if m := storePathRe.FindStringSubmatch(path); m != nil {
		if m[1] != x.StoreID.String() {
			return nil, errs.Forbidden("other_store", "This support session is for another store.")
		}
	} else if !userPaths[path] || r.Method != http.MethodGet {
		return nil, errs.Forbidden("outside_store", "Support sessions only reach this store.")
	}
	if x.Mode != "write" && r.Method != http.MethodGet && r.Method != http.MethodHead {
		return nil, authz.ErrSupportReadOnly
	}
	p := oauth.Principal{Subject: x.UserID.String(), UserID: x.UserID, SessionID: x.ID, ClientID: "sooquna-ops-support",
		Scopes: []string{"admin"}, AuthTime: s.now(), AMR: []string{"hwk", "mfa"}}
	sup := authz.Support{SessionID: x.ID, Operator: firstName(x.Operator), Mode: x.Mode, ExpiresAt: *x.ExpiresAt}
	ctx = authz.WithSupport(oauth.WithPrincipal(ctx, p), sup)
	// A fresh routing context: the admin router routes on its own path.
	ctx = context.WithValue(ctx, chi.RouteCtxKey, nil)
	req := r.Clone(ctx)
	req.URL.Path, req.URL.RawPath, req.RequestURI = path, "", ""
	req.Header.Del("Authorization")
	req.Header.Del("X-Ops-Reauth")
	s.d.Admin.ServeHTTP(w, req)
	return streamed, nil
}

// PrincipalAuth is the admin router's authenticator inside ops-api: the
// principal was set by httpImpersonationProxy, never by the client.
func PrincipalAuth(...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := oauth.PrincipalFrom(r.Context()); !ok {
				http.Error(w, "no support session", http.StatusUnauthorized)
				return
			}
			if _, ok := authz.SupportFrom(r.Context()); !ok {
				http.Error(w, "no support session", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
