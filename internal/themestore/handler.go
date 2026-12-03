package themestore

import (
	"context"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

func reply(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func param(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

func userID(r *http.Request) uuid.UUID {
	p, _ := oauth.PrincipalFrom(r.Context())
	return p.UserID
}

func filterOf(r *http.Request) Filter {
	q := r.URL.Query()
	return Filter{Q: q.Get("q"), Industry: q.Get("industry"), Feature: q.Get("feature"), CatalogSize: q.Get("catalog_size"),
		Price: q.Get("price"), Sort: q.Get("sort")}
}

// Facets: the filter values, for the store's filter bar.
type Facets struct {
	Industries   []string `json:"industries"`
	Features     []string `json:"features"`
	CatalogSizes []string `json:"catalog_sizes"`
}

func facets() Facets {
	return Facets{Industries: Industries, Features: Features, CatalogSizes: []string{"small", "medium", "large"}}
}

// PublicRoutes: the theme store on the marketing site (listed themes only).
func (s *Service) PublicRoutes(rt *authz.Router) {
	rt.Get("/theme-store/listings", authz.Decl{Public: true}, func(w http.ResponseWriter, r *http.Request) {
		ls, err := s.Listed(r.Context(), filterOf(r))
		for i := range ls {
			ls[i].RevenueSharePercent = 0
		}
		reply(w, r, http.StatusOK, map[string]any{"data": ls, "facets": facets()}, err)
	})
	rt.Get("/theme-store/listings/{handle}", authz.Decl{Public: true}, func(w http.ResponseWriter, r *http.Request) {
		d, err := s.ListedDetail(r.Context(), chi.URLParam(r, "handle"))
		d.RevenueSharePercent = 0
		reply(w, r, http.StatusOK, d, err)
	})
}

// StoreRoutes: the theme store in a store's admin. Permissions are checked
// in the service (viewing, installing, buying and refunding differ).
func (s *Service) StoreRoutes(rt *authz.Router) {
	view := authz.Decl{Permission: authz.ThemesView}
	publish := authz.Decl{Permission: authz.ThemesPublish}
	billing := authz.Decl{Permission: authz.BillingManage}
	rt.Get("/theme-store/listings", view, func(w http.ResponseWriter, r *http.Request) {
		ls, err := s.StoreListings(r.Context(), filterOf(r))
		reply(w, r, http.StatusOK, map[string]any{"data": ls, "facets": facets()}, err)
	})
	rt.Get("/theme-store/listings/{handle}", view, func(w http.ResponseWriter, r *http.Request) {
		d, err := s.StoreListing(r.Context(), chi.URLParam(r, "handle"))
		reply(w, r, http.StatusOK, d, err)
	})
	rt.Post("/theme-store/listings/{handle}/install", publish, func(w http.ResponseWriter, r *http.Request) {
		t, err := s.Install(r.Context(), chi.URLParam(r, "handle"))
		reply(w, r, http.StatusCreated, t, err)
	})
	rt.Post("/theme-store/listings/{handle}/purchase", publish, func(w http.ResponseWriter, r *http.Request) {
		co, err := s.Purchase(r.Context(), userID(r), chi.URLParam(r, "handle"))
		reply(w, r, http.StatusCreated, co, err)
	})
	rt.Put("/theme-store/listings/{handle}/review", publish, func(w http.ResponseWriter, r *http.Request) {
		var in ReviewInput
		if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		rv, err := s.SaveReview(r.Context(), chi.URLParam(r, "handle"), in)
		reply(w, r, http.StatusOK, rv, err)
	})
	rt.Delete("/theme-store/listings/{handle}/review", publish, func(w http.ResponseWriter, r *http.Request) {
		reply(w, r, 0, nil, s.DeleteReview(r.Context(), chi.URLParam(r, "handle")))
	})
	rt.Get("/theme-store/checkouts/{id}", view, withID(func(ctx context.Context, w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		co, err := s.Checkout(ctx, id)
		reply(w, r, http.StatusOK, co, err)
	}))
	rt.Get("/theme-store/licenses", view, func(w http.ResponseWriter, r *http.Request) {
		ls, err := s.Licenses(r.Context())
		reply(w, r, http.StatusOK, map[string]any{"data": ls}, err)
	})
	rt.Post("/theme-store/licenses/{id}/refund", billing, withID(func(ctx context.Context, w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		var in struct {
			Reason string `json:"reason"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		x, err := s.Refund(ctx, id, in.Reason)
		reply(w, r, http.StatusOK, x, err)
	}))
}

func withID(fn func(ctx context.Context, w http.ResponseWriter, r *http.Request, id uuid.UUID)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := param(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		fn(r.Context(), w, r, id)
	}
}

// UserRoutes: the partner dashboard's Themes section.
func (s *Service) UserRoutes(rt *authz.Router) {
	read := authz.Decl{Authenticated: true}
	write := authz.Decl{Authenticated: true, NoAudit: true, Why: "platform audit log"}
	org := func(fn func(w http.ResponseWriter, r *http.Request, org uuid.UUID)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			o, err := param(r, "org")
			if err != nil {
				reply(w, r, 0, nil, err)
				return
			}
			fn(w, r, o)
		}
	}
	listing := func(fn func(w http.ResponseWriter, r *http.Request, org, id uuid.UUID)) http.HandlerFunc {
		return org(func(w http.ResponseWriter, r *http.Request, o uuid.UUID) {
			id, err := param(r, "id")
			if err != nil {
				reply(w, r, 0, nil, err)
				return
			}
			fn(w, r, o, id)
		})
	}
	decodeListing := func(w http.ResponseWriter, r *http.Request) (ListingInput, bool) {
		var in ListingInput
		if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
			reply(w, r, 0, nil, err)
			return in, false
		}
		return in, true
	}
	rt.Get("/partners/{org}/themes", read, org(func(w http.ResponseWriter, r *http.Request, o uuid.UUID) {
		ls, err := s.PartnerListings(r.Context(), userID(r), o)
		reply(w, r, http.StatusOK, map[string]any{"data": ls, "facets": facets()}, err)
	}))
	rt.Get("/partners/{org}/themes/sales", read, org(func(w http.ResponseWriter, r *http.Request, o uuid.UUID) {
		ls, err := s.Sales(r.Context(), userID(r), o)
		reply(w, r, http.StatusOK, map[string]any{"data": ls}, err)
	}))
	rt.Post("/partners/{org}/themes", write, org(func(w http.ResponseWriter, r *http.Request, o uuid.UUID) {
		in, ok := decodeListing(w, r)
		if !ok {
			return
		}
		l, err := s.CreateListing(r.Context(), userID(r), o, in)
		reply(w, r, http.StatusCreated, l, err)
	}))
	rt.Get("/partners/{org}/themes/{id}", read, listing(func(w http.ResponseWriter, r *http.Request, o, id uuid.UUID) {
		l, err := s.PartnerListing(r.Context(), userID(r), o, id)
		reply(w, r, http.StatusOK, l, err)
	}))
	rt.Put("/partners/{org}/themes/{id}", write, listing(func(w http.ResponseWriter, r *http.Request, o, id uuid.UUID) {
		in, ok := decodeListing(w, r)
		if !ok {
			return
		}
		l, err := s.UpdateListing(r.Context(), userID(r), o, id, in)
		reply(w, r, http.StatusOK, l, err)
	}))
	// A version: the theme zip as the body (application/zip), the
	// changelog in ?changelog= (it's short).
	rt.Post("/partners/{org}/themes/{id}/versions", write, listing(func(w http.ResponseWriter, r *http.Request, o, id uuid.UUID) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxPackageBytes))
		if err != nil {
			reply(w, r, 0, nil, errs.Invalid("too_large", "Theme files can be at most 50 MB."))
			return
		}
		v, err := s.SubmitVersion(r.Context(), userID(r), o, id, r.URL.Query().Get("changelog"), body)
		reply(w, r, http.StatusCreated, v, err)
	}))
	rt.Post("/partners/{org}/themes/{id}/versions/{vid}/withdraw", write, listing(func(w http.ResponseWriter, r *http.Request, o, id uuid.UUID) {
		vid, err := param(r, "vid")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		v, err := s.WithdrawVersion(r.Context(), userID(r), o, id, vid)
		reply(w, r, http.StatusOK, v, err)
	}))
	rt.Get("/partners/{org}/themes/{id}/reviews", read, listing(func(w http.ResponseWriter, r *http.Request, o, id uuid.UUID) {
		rs, err := s.PartnerReviews(r.Context(), userID(r), o, id)
		reply(w, r, http.StatusOK, map[string]any{"data": rs}, err)
	}))
	rt.Put("/partners/{org}/themes/{id}/reviews/{rid}/reply", write, listing(func(w http.ResponseWriter, r *http.Request, o, id uuid.UUID) {
		rid, err := param(r, "rid")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		var in struct {
			Reply string `json:"reply"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		rv, err := s.ReplyReview(r.Context(), userID(r), o, id, rid, in.Reply)
		reply(w, r, http.StatusOK, rv, err)
	}))
}
