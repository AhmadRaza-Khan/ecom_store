package authz

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/audit/auditdb"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Load resolves the caller's effective permissions for the store resolved by
// tenancy.AdminMiddleware and sets the audit actor. Runs on every request, so
// permission changes apply immediately (cache is epoch-invalidated).
func (s *Service) Load(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		sc, ok := tenancy.FromContext(ctx)
		p, pok := oauth.PrincipalFrom(ctx)
		if !ok || !pok || p.UserID == uuid.Nil {
			httpx.WriteError(w, r, ErrNotMember)
			return
		}
		e, err := s.Effective(ctx, sc.ID, p.UserID)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		actor := actorFor(ctx, e)
		if sup, ok := SupportFrom(ctx); ok {
			if err := s.loadSupport(ctx, sc, &e, sup); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			actor = supportActor(ctx, e)
		}
		ctx = WithEffective(ctx, e)
		ctx = audit.WithActor(ctx, actor)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequestActor seeds the audit actor with request metadata (IP, UA, request id).
func RequestActor(ipSource httpx.ClientIPSource) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := audit.WithActor(r.Context(), audit.Actor{
				Type: "system", IP: httpx.ClientIP(r, ipSource), UserAgent: r.UserAgent(), RequestID: httpx.RequestID(r.Context()),
			})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// StoreRoutes mounts the store-scoped authorization endpoints (specs 03 §8).
func (s *Service) StoreRoutes(rt *Router) {
	rt.Get("/me/permissions", Decl{AnyMember: true}, s.httpMyPermissions)
	rt.Get("/staff", Decl{Permission: StaffView}, s.httpListStaff)
	rt.Patch("/staff/{user_id}", Decl{Permission: StaffManage}, s.httpUpdateStaff)
	rt.Delete("/staff/{user_id}", Decl{Permission: StaffManage}, s.httpRemoveStaff)
	rt.Get("/staff/invitations", Decl{Permission: StaffView}, s.httpListInvitations)
	rt.Post("/staff/invitations", Decl{Permission: StaffManage}, s.httpInvite)
	rt.Delete("/staff/invitations/{id}", Decl{Permission: StaffManage}, s.httpRevokeInvitation)
	rt.Get("/roles", Decl{Permission: StaffView}, s.httpListRoles)
	rt.Post("/roles", Decl{Permission: StaffManage}, s.httpCreateRole)
	rt.Patch("/roles/{id}", Decl{Permission: StaffManage}, s.httpUpdateRole)
	rt.Delete("/roles/{id}", Decl{Permission: StaffManage}, s.httpDeleteRole)
	rt.Post("/ownership-transfer", Decl{Permission: StoreTransfer}, s.httpRequestTransfer)
	rt.Get("/audit-events", Decl{Permission: SettingsGeneral}, s.httpAuditEvents)
	rt.Get("/permissions/catalog", Decl{Permission: StaffView}, s.httpCatalog)
	rt.Get("/support-access", Decl{Permission: StaffView}, s.httpSupportAccess)
	rt.Put("/support-access", Decl{Permission: StaffManage}, s.httpSetSupportAccess)
}

// UserRoutes mounts non-store endpoints for the signed-in user.
func (s *Service) UserRoutes(rt *Router) {
	rt.Post("/invitations/accept", Decl{Authenticated: true}, s.httpAcceptInvitation)
	rt.Post("/ownership-transfers/accept", Decl{Authenticated: true}, s.httpAcceptTransfer)
}

func ok(w http.ResponseWriter, status int, v any) {
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func uuidParam(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return uuid.Nil, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

func (s *Service) httpMyPermissions(w http.ResponseWriter, r *http.Request) {
	e, _ := FromContext(r.Context())
	ok(w, http.StatusOK, map[string]any{"kind": e.Kind, "owner": e.Owner(), "permissions": e.Permissions, "location_ids": e.LocationIDs})
}

func (s *Service) httpCatalog(w http.ResponseWriter, _ *http.Request) {
	ok(w, http.StatusOK, map[string]any{"groups": Catalog, "step_up": StepUp, "owner_only": OwnerOnly})
}

func (s *Service) httpListStaff(w http.ResponseWriter, r *http.Request) {
	list, err := s.ListStaff(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Service) httpUpdateStaff(w http.ResponseWriter, r *http.Request) {
	id, err := uuidParam(r, "user_id")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in MemberUpdate
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.UpdateMember(r.Context(), id, in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, 0, nil)
}

func (s *Service) httpRemoveStaff(w http.ResponseWriter, r *http.Request) {
	id, err := uuidParam(r, "user_id")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.RemoveMember(r.Context(), id); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, 0, nil)
}

func (s *Service) httpListInvitations(w http.ResponseWriter, r *http.Request) {
	list, err := s.ListInvitations(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Service) httpInvite(w http.ResponseWriter, r *http.Request) {
	var in InviteInput
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	inv, err := s.Invite(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, http.StatusCreated, inv)
}

func (s *Service) httpRevokeInvitation(w http.ResponseWriter, r *http.Request) {
	id, err := uuidParam(r, "id")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.RevokeInvitation(r.Context(), id); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, 0, nil)
}

func (s *Service) httpListRoles(w http.ResponseWriter, r *http.Request) {
	list, err := s.ListRoles(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Service) httpCreateRole(w http.ResponseWriter, r *http.Request) {
	var in RoleInput
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	role, err := s.CreateRole(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, http.StatusCreated, role)
}

func (s *Service) httpUpdateRole(w http.ResponseWriter, r *http.Request) {
	id, err := uuidParam(r, "id")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in RoleInput
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.UpdateRole(r.Context(), id, in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, 0, nil)
}

func (s *Service) httpDeleteRole(w http.ResponseWriter, r *http.Request) {
	id, err := uuidParam(r, "id")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.DeleteRole(r.Context(), id); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, 0, nil)
}

func (s *Service) httpRequestTransfer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ToUserID uuid.UUID `json:"to_user_id"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.RequestOwnershipTransfer(r.Context(), in.ToUserID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, http.StatusAccepted, map[string]string{"status": "pending_acceptance"})
}

func (s *Service) acceptToken(w http.ResponseWriter, r *http.Request, fn func(ctx context.Context, userID uuid.UUID, token string) (uuid.UUID, error)) {
	var in struct {
		Token string `json:"token"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, _ := oauth.PrincipalFrom(r.Context())
	storeID, err := fn(r.Context(), p.UserID, in.Token)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, http.StatusOK, map[string]any{"store_id": storeID})
}

func (s *Service) httpAcceptInvitation(w http.ResponseWriter, r *http.Request) {
	s.acceptToken(w, r, s.AcceptInvitation)
}

func (s *Service) httpAcceptTransfer(w http.ResponseWriter, r *http.Request) {
	s.acceptToken(w, r, s.AcceptOwnershipTransfer)
}

// ---------- activity log ----------

type auditCursor struct {
	T  time.Time `json:"t"`
	ID uuid.UUID `json:"i"`
}

type AuditEventView struct {
	ID           uuid.UUID       `json:"id"`
	OccurredAt   time.Time       `json:"occurred_at"`
	ActorType    string          `json:"actor_type"`
	ActorID      string          `json:"actor_id"`
	ActorName    string          `json:"actor_name"`
	IP           string          `json:"ip,omitempty"`
	Action       string          `json:"action"`
	ResourceType string          `json:"resource_type"`
	ResourceID   string          `json:"resource_id"`
	Changes      json.RawMessage `json:"changes,omitempty"`
	Metadata     json.RawMessage `json:"metadata,omitempty"`
}

// httpAuditEvents: GET /audit-events?actor_id=&action=&resource_type=&resource_id=&from=&to=&limit=&after=
func (s *Service) httpAuditEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 50
	if l, err := strconv.Atoi(q.Get("limit")); err == nil && l > 0 {
		limit = min(l, 250)
	}
	p := auditdb.ListAuditEventsParams{Lim: int32(limit + 1)} //nolint:gosec // bounded above
	str := func(k string) *string {
		if v := q.Get(k); v != "" {
			return &v
		}
		return nil
	}
	p.ActorID, p.Action, p.ResourceType, p.ResourceID = str("actor_id"), str("action"), str("resource_type"), str("resource_id")
	for k, dst := range map[string]**time.Time{"from": &p.FromTime, "to": &p.ToTime} {
		if v := q.Get(k); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				httpx.WriteError(w, r, errs.Invalid("invalid_filter", k+" must be an RFC 3339 timestamp."))
				return
			}
			*dst = &t
		}
	}
	if after := q.Get("after"); after != "" {
		var c auditCursor
		raw, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil || json.Unmarshal(raw, &c) != nil {
			httpx.WriteError(w, r, errs.Invalid("invalid_cursor", "Invalid pagination cursor."))
			return
		}
		p.BeforeTime, p.BeforeID = &c.T, &c.ID
	}
	ctx := r.Context()
	sc, _ := tenancy.FromContext(ctx)
	var rows []auditdb.AuditEvent
	if err := s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		var err error
		rows, err = auditdb.New(tx).ListAuditEvents(ctx, p)
		return err
	}); err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	pageInfo := map[string]any{"has_next_page": len(rows) > limit}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		raw, _ := json.Marshal(auditCursor{T: last.OccurredAt, ID: last.ID})
		pageInfo["end_cursor"] = base64.RawURLEncoding.EncodeToString(raw)
	}
	out := make([]AuditEventView, 0, len(rows))
	for _, e := range rows {
		v := AuditEventView{ID: e.ID, OccurredAt: e.OccurredAt, ActorType: e.ActorType, ActorID: e.ActorID,
			ActorName: e.ActorNameSnapshot, Action: e.Action, ResourceType: e.ResourceType, ResourceID: e.ResourceID,
			Changes: e.Changes, Metadata: e.Metadata}
		if e.Ip != nil {
			v.IP = e.Ip.String()
		}
		out = append(out, v)
	}
	ok(w, http.StatusOK, map[string]any{"data": out, "page_info": pageInfo})
}
