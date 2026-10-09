package domains

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts Settings > Domains. Status changes during connection
// reach open admins as "domain.updated" on the store's event stream (07).
func (s *Service) StoreRoutes(rt *authz.Router) {
	d := authz.Decl{Permission: authz.DomainsManage}
	rt.Get("/domains", d, s.httpList)
	rt.Post("/domains", d, s.httpConnect)
	rt.Post("/domains/handle", d, s.httpRename)
	rt.Get("/domains/{id}", d, s.httpGet)
	rt.Patch("/domains/{id}", d, s.httpUpdate)
	rt.Delete("/domains/{id}", d, s.httpRemove)
	rt.Get("/domains/{id}/dns-instructions", d, s.httpInstructions)
	rt.Post("/domains/{id}/verify", authz.Decl{Permission: authz.DomainsManage, NoAudit: true,
		Why: "a DNS check; connecting the domain is audited in the service"}, s.httpVerify)
}

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func withID(w http.ResponseWriter, r *http.Request, fn func(context.Context, uuid.UUID)) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, ErrNotFound)
		return
	}
	fn(r.Context(), id)
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	list, err := s.List(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": list, "storefront_domain": s.cfg.StorefrontDomain}, err)
}

func (s *Service) httpConnect(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Hostname string `json:"hostname"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	list, err := s.Connect(r.Context(), in.Hostname)
	respond(w, r, http.StatusCreated, map[string]any{"data": list}, err)
}

func (s *Service) httpRename(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Handle string `json:"handle"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	d, err := s.RenameHandle(r.Context(), in.Handle)
	respond(w, r, http.StatusOK, d, err)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		d, err := s.Get(ctx, id)
		respond(w, r, http.StatusOK, d, err)
	})
}

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		var in UpdateInput
		if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		d, err := s.Update(ctx, id, in)
		respond(w, r, http.StatusOK, d, err)
	})
}

func (s *Service) httpRemove(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		if err := s.Remove(ctx, id); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func (s *Service) httpInstructions(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		in, err := s.Instructions(ctx, id)
		respond(w, r, http.StatusOK, in, err)
	})
}

func (s *Service) httpVerify(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		d, err := s.VerifyNow(ctx, id)
		if err == nil {
			respond(w, r, http.StatusOK, map[string]any{"domain": d, "instructions": s.instructions(d)}, nil)
			return
		}
		respond(w, r, 0, nil, err)
	})
}

// AskHandler is Caddy's on-demand TLS "ask" endpoint (22 §3): 200 only for
// hosts a live store serves, so nobody can make us request certificates
// for arbitrary names. Mounted on the storefront at /internal/domain-check.
func AskHandler(lookup func(ctx context.Context, host string) (bool, error), allow func(ctx context.Context, host string) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host := r.URL.Query().Get("domain")
		if host == "" || (allow != nil && !allow(r.Context(), host)) {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		ok, err := lookup(r.Context(), host)
		if err != nil {
			httpx.WriteError(w, r, errs.Unavailable("domain_check", "Try again.", err))
			return
		}
		if !ok {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}
