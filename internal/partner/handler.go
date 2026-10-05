package partner

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/identity"
	"github.com/ecom-platform/ecom/internal/oauth"
	"github.com/ecom-platform/ecom/internal/partner/partnerdb"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/store"
)

const platformAudited = "user-level action; audited on the store when one is affected"

// UserRoutes are not store-scoped: onboarding, chooser, organizations, partner.
func (s *Service) UserRoutes(rt *authz.Router, ipSource httpx.ClientIPSource) {
	rt.Post("/onboarding/profile", authz.Decl{Authenticated: true, NoAudit: true, Why: platformAudited}, s.httpOnboard(ipSource))
	rt.Get("/me/stores", authz.Decl{Authenticated: true}, s.httpChooser)
	rt.Post("/me/stores/{id}/visit", authz.Decl{Authenticated: true, NoAudit: true, Why: "chooser ordering only"}, s.httpVisit)
	rt.Get("/me/organizations", authz.Decl{Authenticated: true}, s.httpOrgs)
	rt.Post("/organizations/{org}/invitations", authz.Decl{Authenticated: true, NoAudit: true, Why: platformAudited}, s.httpInviteOrg)
	rt.Post("/organizations/invitations/accept", authz.Decl{Authenticated: true, NoAudit: true, Why: platformAudited}, s.httpAcceptOrg)

	rt.Get("/partners/{org}/stores", authz.Decl{Authenticated: true}, s.httpPartnerStores)
	rt.Post("/partners/{org}/development-stores", authz.Decl{Authenticated: true, NoAudit: true, Why: "audited by provisioning"}, s.httpDevStore)
	rt.Get("/partners/{org}/collaborator-requests", authz.Decl{Authenticated: true}, s.httpPartnerRequests)
	rt.Post("/partners/{org}/collaborator-requests", authz.Decl{Authenticated: true, NoAudit: true, Why: "audited on the store when decided"}, s.httpRequestCollab)
	rt.Get("/partners/{org}/transfers", authz.Decl{Authenticated: true}, s.httpPartnerTransfers)
	rt.Get("/partners/{org}/earnings", authz.Decl{Authenticated: true}, s.httpEarnings)
	rt.Post("/transfers/accept", authz.Decl{Authenticated: true, NoAudit: true, Why: "audited on the store inside AcceptTransfer"}, s.httpAcceptTransfer)
}

func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/collaborator-requests", authz.Decl{Permission: authz.StaffView}, s.httpStoreRequests)
	rt.Post("/collaborator-requests/{id}/approve", authz.Decl{Permission: authz.StaffManage}, s.httpDecide(true))
	rt.Post("/collaborator-requests/{id}/decline", authz.Decl{Permission: authz.StaffManage}, s.httpDecide(false))
	rt.Post("/transfers", authz.Decl{Permission: authz.StoreTransfer}, s.httpStartTransfer)
}

func (s *Service) user(r *http.Request) (identity.User, error) {
	p, _ := oauth.PrincipalFrom(r.Context())
	u, err := s.ids.UserByID(r.Context(), p.UserID)
	if err != nil {
		return u, errs.Unauthenticated("invalid_token", "The access token is invalid or expired.")
	}
	return u, nil
}

func uuidParam(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

// orgHandler resolves the signed-in user and {org} for organization routes.
func (s *Service) orgHandler(fn func(w http.ResponseWriter, r *http.Request, u identity.User, org uuid.UUID) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, err := s.user(r)
		if err == nil {
			var org uuid.UUID
			if org, err = uuidParam(r, "org"); err == nil {
				err = fn(w, r, u, org)
			}
		}
		if err != nil {
			httpx.WriteError(w, r, err)
		}
	}
}

func (s *Service) httpOnboard(src httpx.ClientIPSource) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in OnboardingInput
		if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		p, _ := oauth.PrincipalFrom(r.Context())
		res, err := s.Onboard(r.Context(), p.UserID, in, httpx.ClientIP(r, src))
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, res)
	}
}

func (s *Service) httpChooser(w http.ResponseWriter, r *http.Request) {
	p, _ := oauth.PrincipalFrom(r.Context())
	q := r.URL.Query()
	var org *uuid.UUID
	if v := q.Get("org_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.WriteError(w, r, errs.Invalid("invalid_org_id", "org_id must be a UUID."))
			return
		}
		org = &id
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit == 0 {
		limit = 50
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	rows, more, err := s.Chooser(r.Context(), p.UserID, q.Get("q"), org, limit, offset)
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"stores": rows, "has_more": more})
}

func (s *Service) httpVisit(w http.ResponseWriter, r *http.Request) {
	p, _ := oauth.PrincipalFrom(r.Context())
	id, err := uuidParam(r, "id")
	if err == nil {
		err = s.RecordVisit(r.Context(), p.UserID, id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) httpOrgs(w http.ResponseWriter, r *http.Request) {
	p, _ := oauth.PrincipalFrom(r.Context())
	orgs, err := s.Organizations(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"organizations": orgs})
}

func (s *Service) httpInviteOrg(w http.ResponseWriter, r *http.Request) {
	s.orgHandler(func(w http.ResponseWriter, r *http.Request, u identity.User, org uuid.UUID) error {
		var in struct {
			Email string `json:"email"`
			Role  string `json:"role"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
			return err
		}
		if err := s.InviteOrgMember(r.Context(), u, org, in.Email, in.Role); err != nil {
			return err
		}
		w.WriteHeader(http.StatusAccepted)
		return nil
	})(w, r)
}

func (s *Service) httpAcceptOrg(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	u, err := s.user(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	org, err := s.AcceptOrgInvitation(r.Context(), u, in.Token)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"org_id": org})
}

func (s *Service) httpPartnerStores(w http.ResponseWriter, r *http.Request) {
	s.orgHandler(func(w http.ResponseWriter, r *http.Request, u identity.User, org uuid.UUID) error {
		rows, err := s.PartnerStores(r.Context(), u.ID, org)
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"stores": nonNilRows(rows)})
		return nil
	})(w, r)
}

func (s *Service) httpDevStore(w http.ResponseWriter, r *http.Request) {
	s.orgHandler(func(w http.ResponseWriter, r *http.Request, u identity.User, org uuid.UUID) error {
		var in store.CreateInput
		if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
			return err
		}
		res, err := s.CreateDevStore(r.Context(), u, org, in)
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusAccepted, res)
		return nil
	})(w, r)
}

func (s *Service) httpPartnerRequests(w http.ResponseWriter, r *http.Request) {
	s.orgHandler(func(w http.ResponseWriter, r *http.Request, u identity.User, org uuid.UUID) error {
		rows, err := s.PartnerCollabRequests(r.Context(), u.ID, org)
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"requests": nonNilRows(rows)})
		return nil
	})(w, r)
}

func (s *Service) httpRequestCollab(w http.ResponseWriter, r *http.Request) {
	s.orgHandler(func(w http.ResponseWriter, r *http.Request, u identity.User, org uuid.UUID) error {
		var in CollabRequestInput
		if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
			return err
		}
		id, err := s.RequestCollaborator(r.Context(), u, org, in)
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "status": "pending"})
		return nil
	})(w, r)
}

func (s *Service) httpPartnerTransfers(w http.ResponseWriter, r *http.Request) {
	s.orgHandler(func(w http.ResponseWriter, r *http.Request, u identity.User, org uuid.UUID) error {
		rows, err := s.PartnerTransfers(r.Context(), u.ID, org)
		if err != nil {
			return err
		}
		out := make([]map[string]any, len(rows))
		for i, t := range rows { // never expose the token hash
			out[i] = map[string]any{"id": t.ID, "store_id": t.StoreID, "store_name": t.StoreName, "store_handle": t.StoreHandle,
				"to_email": t.ToEmail, "status": t.Status, "keep_collaborator": t.KeepCollaborator,
				"created_at": t.CreatedAt, "expires_at": t.ExpiresAt, "accepted_at": t.AcceptedAt}
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"transfers": out})
		return nil
	})(w, r)
}

func (s *Service) httpEarnings(w http.ResponseWriter, r *http.Request) {
	s.orgHandler(func(w http.ResponseWriter, r *http.Request, u identity.User, org uuid.UUID) error {
		e, p, err := s.Earnings(r.Context(), u.ID, org)
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"earnings": nonNilRows(e), "payouts": nonNilRows(p)})
		return nil
	})(w, r)
}

func (s *Service) httpAcceptTransfer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
		Plan  string `json:"plan"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	u, err := s.user(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id, err := s.AcceptTransfer(r.Context(), u, in.Token, in.Plan)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"store_id": id})
}

func (s *Service) httpStoreRequests(w http.ResponseWriter, r *http.Request) {
	rows, err := s.StoreCollabRequests(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"requests": rows})
}

func (s *Service) httpDecide(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ExpiresAt *time.Time `json:"expires_at"`
		}
		if r.ContentLength > 0 {
			if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
		}
		id, err := uuidParam(r, "id")
		if err == nil {
			err = s.DecideCollabRequest(r.Context(), id, approve, in.ExpiresAt)
		}
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Service) httpStartTransfer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email            string `json:"email"`
		KeepCollaborator bool   `json:"keep_collaborator"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	u, err := s.user(r)
	if err == nil {
		err = s.StartTransfer(r.Context(), u, in.Email, in.KeepCollaborator)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func nonNilRows[T any](rows []T) []T {
	if rows == nil {
		return []T{}
	}
	return rows
}

// ---------- maintenance ----------

// ExpireTransfersArgs marks lapsed transfer invitations expired (periodic).
type ExpireTransfersArgs struct{}

func (ExpireTransfersArgs) Kind() string { return "partner.expire_transfers" }

type ExpireTransfersWorker struct {
	river.WorkerDefaults[ExpireTransfersArgs]
	Pool *pgxpool.Pool // ecom_platform
}

func (w *ExpireTransfersWorker) Work(ctx context.Context, _ *river.Job[ExpireTransfersArgs]) error {
	_, err := partnerdb.New(w.Pool).ExpireTransfers(ctx)
	return err
}

func ExpireTransfersJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return ExpireTransfersArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}
