package apps

// Routes of the App Store (specs-v2/43 §6, pass 5): merchants browse,
// review and approve charges; apps charge through the Billing API;
// developers edit listings, answer reviews and see earnings.

import (
	"io"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

func listingFilter(r *http.Request) ListingFilter {
	q := r.URL.Query()
	built, _ := strconv.ParseBool(q.Get("built_for_sooquna"))
	return ListingFilter{Query: q.Get("q"), Category: q.Get("category"), Language: q.Get("language"), Price: q.Get("price"), Built: built, Sort: q.Get("sort")}
}

// PublicRoutes: listing images (shown in the admin and on the marketing
// site) and the public App Store list.
func (s *Service) PublicRoutes(rt *authz.Router) {
	public := authz.Decl{Public: true}
	rt.Get("/app-store/images/{id}", public, func(w http.ResponseWriter, r *http.Request) {
		id, err := param(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		b, typ, sha, err := s.ListingImageBytes(r.Context(), id)
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		etag := `"` + sha + `"`
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "public, max-age=86400, immutable")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", typ)
		_, _ = w.Write(b)
	})
	rt.Get("/app-store/listings", public, func(w http.ResponseWriter, r *http.Request) {
		ls, err := s.StoreListings(r.Context(), listingFilter(r))
		reply(w, r, http.StatusOK, map[string]any{"data": ls, "categories": ListingCategories}, err)
	})
}

// storeAppStoreRoutes: the App Store and app charges in a store's admin.
func (s *Service) storeAppStoreRoutes(rt *authz.Router) {
	member := authz.Decl{AnyMember: true}
	manage := authz.Decl{Permission: authz.AppsManage}
	rt.Get("/app-store/listings", member, func(w http.ResponseWriter, r *http.Request) {
		ls, err := s.StoreListings(r.Context(), listingFilter(r))
		reply(w, r, http.StatusOK, map[string]any{"data": ls, "categories": ListingCategories}, err)
	})
	rt.Get("/app-store/listings/{handle}", member, func(w http.ResponseWriter, r *http.Request) {
		l, reviews, err := s.StoreListing(r.Context(), chi.URLParam(r, "handle"))
		reply(w, r, http.StatusOK, map[string]any{"listing": l, "reviews": reviews}, err)
	})
	rt.Put("/app-store/listings/{handle}/review", manage, func(w http.ResponseWriter, r *http.Request) {
		in, err := decode[ReviewInput](w, r)
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		rv, err := s.SaveReview(r.Context(), chi.URLParam(r, "handle"), in)
		reply(w, r, http.StatusOK, rv, err)
	})
	rt.Delete("/app-store/listings/{handle}/review", manage, func(w http.ResponseWriter, r *http.Request) {
		reply(w, r, 0, nil, s.DeleteReview(r.Context(), chi.URLParam(r, "handle")))
	})
	// Charges an app asks the merchant to approve (its confirmation URL).
	rt.Get("/app-charges/{id}", authz.Decl{Permission: authz.BillingView}, func(w http.ResponseWriter, r *http.Request) {
		id, err := param(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		a, err := s.ChargeForApproval(r.Context(), id, r.URL.Query().Get("token"))
		reply(w, r, http.StatusOK, a, err)
	})
	decide := func(approve bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			id, err := param(r, "id")
			if err != nil {
				reply(w, r, 0, nil, err)
				return
			}
			in, err := decode[struct {
				Token string `json:"token"`
			}](w, r)
			if err != nil {
				reply(w, r, 0, nil, err)
				return
			}
			c, back, err := s.SetChargeDecision(r.Context(), id, in.Token, approve)
			reply(w, r, http.StatusOK, map[string]any{"charge": c, "return_url": back}, err)
		}
	}
	rt.Post("/app-charges/{id}/approve", authz.Decl{Permission: authz.BillingManage}, decide(true))
	rt.Post("/app-charges/{id}/decline", authz.Decl{Permission: authz.BillingManage}, decide(false))
	rt.Get("/installed-apps/{id}/charges", authz.Decl{Permission: authz.BillingView}, func(w http.ResponseWriter, r *http.Request) {
		id, err := param(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		cs, err := s.InstalledAppCharges(r.Context(), id)
		reply(w, r, http.StatusOK, map[string]any{"data": cs}, err)
	})
}

// appChargeRoutes: the Billing API (public Admin API, apps only).
func (s *Service) appChargeRoutes(rt *authz.Router) {
	member := authz.Decl{AnyMember: true}
	rt.Get("/app/charges", member, func(w http.ResponseWriter, r *http.Request) {
		cs, err := s.AppCharges(r.Context())
		reply(w, r, http.StatusOK, map[string]any{"data": cs}, err)
	})
	rt.Post("/app/charges", member, func(w http.ResponseWriter, r *http.Request) {
		in, err := decode[ChargeInput](w, r)
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		c, err := s.CreateCharge(r.Context(), in)
		reply(w, r, http.StatusCreated, c, err)
	})
	withCharge := func(fn func(w http.ResponseWriter, r *http.Request, id uuid.UUID)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			id, err := param(r, "id")
			if err != nil {
				reply(w, r, 0, nil, errChargeNotFound)
				return
			}
			fn(w, r, id)
		}
	}
	rt.Get("/app/charges/{id}", member, withCharge(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		c, err := s.AppCharge(r.Context(), id)
		reply(w, r, http.StatusOK, c, err)
	}))
	rt.Post("/app/charges/{id}/cancel", member, withCharge(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		c, err := s.CancelCharge(r.Context(), id)
		reply(w, r, http.StatusOK, c, err)
	}))
	rt.Get("/app/charges/{id}/usage", member, withCharge(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		us, err := s.UsageRecords(r.Context(), id)
		reply(w, r, http.StatusOK, map[string]any{"data": us}, err)
	}))
	// Usage records are their own log (app_usage_records), often thousands a day.
	rt.Post("/app/charges/{id}/usage", authz.Decl{AnyMember: true, NoAudit: true, Why: "usage records are their own log"}, withCharge(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[UsageInput](w, r)
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		u, created, err := s.CreateUsage(r.Context(), id, in)
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		reply(w, r, status, u, err)
	}))
}

// partnerListingRoutes: the partner dashboard's App Store pages.
func (s *Service) partnerListingRoutes(rt *authz.Router) {
	read := authz.Decl{Authenticated: true}
	write := authz.Decl{Authenticated: true, NoAudit: true, Why: "platform audit log"}
	app := func(fn func(w http.ResponseWriter, r *http.Request, org, id uuid.UUID)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			org, id, ok := orgApp(w, r)
			if ok {
				fn(w, r, org, id)
			}
		}
	}
	rt.Get("/partners/{org}/apps/{id}/listing", read, app(func(w http.ResponseWriter, r *http.Request, org, id uuid.UUID) {
		l, err := s.PartnerListing(r.Context(), userID(r), org, id)
		reply(w, r, http.StatusOK, l, err)
	}))
	rt.Put("/partners/{org}/apps/{id}/listing", write, app(func(w http.ResponseWriter, r *http.Request, org, id uuid.UUID) {
		in, err := decode[ListingInput](w, r)
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		l, err := s.SaveListing(r.Context(), userID(r), org, id, in)
		reply(w, r, http.StatusOK, l, err)
	}))
	// The image is the body; ?kind=icon|screenshot&alt=…
	rt.Post("/partners/{org}/apps/{id}/listing/images", write, app(func(w http.ResponseWriter, r *http.Request, org, id uuid.UUID) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxShotBytes))
		if err != nil {
			reply(w, r, 0, nil, errs.Invalid("too_large", "Upload an image up to 2 MB."))
			return
		}
		q := r.URL.Query()
		img, err := s.AddListingImage(r.Context(), userID(r), org, id, q.Get("kind"), q.Get("alt"), body)
		reply(w, r, http.StatusCreated, img, err)
	}))
	rt.Delete("/partners/{org}/apps/{id}/listing/images/{image}", write, app(func(w http.ResponseWriter, r *http.Request, org, id uuid.UUID) {
		img, err := param(r, "image")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		reply(w, r, 0, nil, s.DeleteListingImage(r.Context(), userID(r), org, id, img))
	}))
	rt.Post("/partners/{org}/apps/{id}/listing/submit", write, app(func(w http.ResponseWriter, r *http.Request, org, id uuid.UUID) {
		in, err := decode[struct {
			Message   string     `json:"message"`
			VersionID *uuid.UUID `json:"version_id"`
		}](w, r)
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		sub, err := s.SubmitListing(r.Context(), userID(r), org, id, in.VersionID, in.Message)
		reply(w, r, http.StatusCreated, sub, err)
	}))
	rt.Post("/partners/{org}/apps/{id}/listing/withdraw", write, app(func(w http.ResponseWriter, r *http.Request, org, id uuid.UUID) {
		l, err := s.WithdrawListing(r.Context(), userID(r), org, id)
		reply(w, r, http.StatusOK, l, err)
	}))
	rt.Get("/partners/{org}/apps/{id}/reviews", read, app(func(w http.ResponseWriter, r *http.Request, org, id uuid.UUID) {
		rs, err := s.PartnerReviews(r.Context(), userID(r), org, id)
		reply(w, r, http.StatusOK, map[string]any{"data": rs}, err)
	}))
	rt.Put("/partners/{org}/apps/{id}/reviews/{review}/reply", write, app(func(w http.ResponseWriter, r *http.Request, org, id uuid.UUID) {
		rid, err := param(r, "review")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		in, err := decode[struct {
			Reply string `json:"reply"`
		}](w, r)
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		rv, err := s.ReplyReview(r.Context(), userID(r), org, id, rid, in.Reply)
		reply(w, r, http.StatusOK, rv, err)
	}))
	rt.Get("/partners/{org}/app-earnings", read, func(w http.ResponseWriter, r *http.Request) {
		org, err := param(r, "org")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		es, total, err := s.AppEarnings(r.Context(), userID(r), org)
		reply(w, r, http.StatusOK, map[string]any{"data": es, "revenue_minor": total, "free_threshold_minor": AppFeeFreeMinor}, err)
	})
}
