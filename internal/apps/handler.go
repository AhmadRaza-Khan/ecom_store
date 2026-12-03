package apps

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes: Settings › Apps and API, webhooks (admin).
func (s *Service) StoreRoutes(rt *authz.Router) {
	manage := authz.Decl{Permission: authz.AppsManage}
	rt.Get("/apps", manage, s.httpApps)
	rt.Post("/apps", manage, s.httpCreateApp)
	rt.Get("/apps/install-info", manage, s.httpInstallInfo)
	rt.Post("/apps/install", manage, s.httpInstall)
	rt.Get("/apps/{id}", manage, s.httpApp)
	rt.Put("/apps/{id}", manage, s.httpUpdateApp)
	rt.Delete("/apps/{id}", manage, s.httpUninstall)
	rt.Post("/apps/{id}/tokens", manage, s.httpIssueToken)
	rt.Post("/apps/{id}/tokens/{token_id}/revoke", manage, s.httpRevokeToken)
	rt.Post("/apps/{id}/credentials", manage, s.httpCredentials)
	rt.Get("/apps/{id}/usage", manage, s.httpUsage)
	s.installedRoutes(rt)     // partner apps' pages, blocks and embeds (specs-v2/43)
	s.storeAppStoreRoutes(rt) // the App Store's partner apps and app charges (specs-v2/43 §6)
	rt.Get("/api-catalog", authz.Decl{AnyMember: true}, s.httpCatalog)
	s.webhookRoutes(rt, authz.Decl{AnyMember: true}) // permissions checked in the service (store's or an app's)
	notif := authz.Decl{Permission: authz.SettingsNotifications}
	rt.Get("/webhooks/signing-key", notif, s.httpSigningKey)
	rt.Post("/webhooks/signing-key/rotate", notif, s.httpRotateSigningKey)
}

// webhookRoutes serve both admin and apps (an app manages its own).
func (s *Service) webhookRoutes(rt *authz.Router, d authz.Decl) {
	rt.Get("/webhooks", d, s.httpSubscriptions)
	rt.Get("/webhooks/destinations", d, s.httpDestinationSetup)
	rt.Post("/webhooks", d, s.httpCreateSubscription)
	rt.Get("/webhooks/{id}", d, s.httpSubscription)
	rt.Put("/webhooks/{id}", d, s.httpUpdateSubscription)
	rt.Delete("/webhooks/{id}", d, s.httpDeleteSubscription)
	rt.Post("/webhooks/{id}/enable", d, s.httpSetActive(true))
	rt.Post("/webhooks/{id}/disable", d, s.httpSetActive(false))
	rt.Post("/webhooks/{id}/test", d, s.httpTest)
	rt.Get("/webhooks/{id}/deliveries", d, s.httpDeliveries)
	rt.Post("/webhooks/{id}/deliveries/{webhook_id}/resend", d, s.httpResend)
}

// AppRoutes are public API routes that only apps have (mounted beside the
// store routes on the public router).
func (s *Service) AppRoutes(rt *authz.Router) {
	any := authz.Decl{AnyMember: true}
	rt.Get("/shop", any, s.httpShop)
	rt.Get("/access_scopes", any, s.httpAccessScopes)
	s.webhookRoutes(rt, any)
	rt.Get("/bulk-operations", any, s.httpBulkList)
	rt.Post("/bulk-operations", any, s.httpBulkStart)
	rt.Get("/bulk-operations/{id}", any, s.httpBulkGet)
	rt.Post("/bulk-operations/{id}/cancel", any, s.httpBulkCancel)
	s.appChargeRoutes(rt) // the Billing API (specs-v2/43 §6)
}

// UserRoutes: partner organizations' connected apps.
func (s *Service) UserRoutes(rt *authz.Router) {
	auth := authz.Decl{Authenticated: true, NoAudit: true, Why: "platform audit log"}
	rt.Get("/partners/{org}/apps", authz.Decl{Authenticated: true}, s.httpPartnerApps)
	rt.Post("/partners/{org}/apps", auth, s.httpCreatePartnerApp)
	rt.Put("/partners/{org}/apps/{id}", auth, s.httpUpdatePartnerApp)
	rt.Delete("/partners/{org}/apps/{id}", auth, s.httpDeletePartnerApp)
	rt.Post("/partners/{org}/apps/{id}/secret", auth, s.httpPartnerSecret)
	// Versions (specs-v2/43): the bundle zip as the body, ?message= and
	// ?release=true to release it at once (`sooquna app deploy`).
	rt.Get("/partners/{org}/apps/{id}/versions", authz.Decl{Authenticated: true}, s.httpAppVersions)
	rt.Post("/partners/{org}/apps/{id}/versions", auth, s.httpSubmitVersion)
	rt.Post("/partners/{org}/apps/{id}/versions/{vid}/release", auth, s.httpReleaseVersion)
	// Functions that failed or ran slow in stores (the developer's log).
	rt.Get("/partners/{org}/apps/{id}/function-runs", authz.Decl{Authenticated: true}, s.httpFunctionRuns)
	s.partnerListingRoutes(rt) // App Store listing, reviews and earnings (specs-v2/43 §6)
}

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

func decode[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var v T
	err := httpx.DecodeJSON(w, r, &v, 64<<10)
	return v, err
}

func param(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

// ---------- apps ----------

func (s *Service) httpApps(w http.ResponseWriter, r *http.Request) {
	list, err := s.Apps(r.Context())
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpCreateApp(w http.ResponseWriter, r *http.Request) {
	in, err := decode[AppInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	a, err := s.CreateCustomApp(r.Context(), in)
	reply(w, r, http.StatusCreated, a, err)
}

func (s *Service) httpApp(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	a, err := s.App(r.Context(), id)
	reply(w, r, http.StatusOK, a, err)
}

func (s *Service) httpUpdateApp(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[AppInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	a, err := s.UpdateApp(r.Context(), id, in)
	reply(w, r, http.StatusOK, a, err)
}

func (s *Service) httpUninstall(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err == nil {
		err = s.Uninstall(r.Context(), id)
	}
	reply(w, r, 0, nil, err)
}

func (s *Service) httpIssueToken(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[struct {
		Kind   string `json:"kind"`
		Rotate bool   `json:"rotate"`
	}](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	t, err := s.IssueToken(r.Context(), id, in.Kind, in.Rotate)
	reply(w, r, http.StatusCreated, t, err)
}

func (s *Service) httpRevokeToken(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	tid, err := param(r, "token_id")
	if err == nil {
		err = s.RevokeToken(r.Context(), id, tid)
	}
	reply(w, r, 0, nil, err)
}

func (s *Service) httpCredentials(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[struct {
		Rotate bool `json:"rotate"`
	}](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	c, err := s.Secret(r.Context(), id, in.Rotate)
	reply(w, r, http.StatusOK, c, err)
}

type UsageDay struct {
	Day      string `json:"day"`
	Requests int64  `json:"requests"` // estimated from the 1-in-10 sample
	Errors   int64  `json:"errors"`
}

func (s *Service) httpUsage(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.Usage(r.Context(), id)
	reply(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

// Usage is an app's daily API requests for the last 30 days.
func (s *Service) Usage(ctx context.Context, appID uuid.UUID) ([]UsageDay, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return nil, err
	}
	tz := current(ctx).Timezone
	if tz == "" {
		tz = "UTC"
	}
	var out []UsageDay
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT to_char((created_at AT TIME ZONE $2)::date, 'YYYY-MM-DD'),
			count(*) FILTER (WHERE status < 400) * $3 + count(*) FILTER (WHERE status >= 400), count(*) FILTER (WHERE status >= 400)
			FROM api_request_logs WHERE app_id = $1 AND created_at > now() - interval '30 days' GROUP BY 1 ORDER BY 1`, appID, tz, logSample)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (UsageDay, error) {
			var d UsageDay
			return d, r.Scan(&d.Day, &d.Requests, &d.Errors)
		})
		return err
	})
	if out == nil {
		out = []UsageDay{}
	}
	return out, err
}

func (s *Service) httpInstallInfo(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	out, err := s.InstallInfo(r.Context(), InstallRequest{ClientID: q.Get("client_id"), Scope: q.Get("scope"), RedirectURI: q.Get("redirect_uri")})
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpInstall(w http.ResponseWriter, r *http.Request) {
	in, err := decode[InstallRequest](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	redirect, err := s.Authorize(r.Context(), in)
	reply(w, r, http.StatusOK, map[string]string{"redirect": redirect}, err)
}

// Catalog is what the admin needs to build apps and webhooks.
type Catalog struct {
	Versions []Version      `json:"versions"`
	Current  string         `json:"current"`
	Scopes   []CatalogScope `json:"scopes"`
	Topics   []Topic        `json:"topics"`
	APIURL   string         `json:"api_url"` // the Admin API and the Storefront API live here
	DocsURL  string         `json:"docs_url"`
}

type CatalogScope struct {
	Key         string `json:"key"`
	Description string `json:"description"`
	ReadOnly    bool   `json:"read_only"`
	Special     bool   `json:"special,omitempty"`
}

func ScopeCatalog() []CatalogScope {
	out := make([]CatalogScope, 0, len(authz.APIScopes)+2)
	for _, sc := range authz.APIScopes {
		out = append(out, CatalogScope{Key: sc.Key, Description: sc.Description, ReadOnly: sc.ReadOnly})
	}
	return append(out,
		CatalogScope{Key: authz.ScopeAllOrders, Description: "Orders older than 60 days.", ReadOnly: true, Special: true},
		CatalogScope{Key: authz.ScopeCustomerPII, Description: "Customers' names, emails, phone numbers and addresses.", ReadOnly: true, Special: true})
}

func (s *Service) httpCatalog(w http.ResponseWriter, r *http.Request) {
	var versions []Version
	for _, v := range Versions {
		if v.Supported(s.now()) {
			versions = append(versions, v)
		}
	}
	reply(w, r, http.StatusOK, Catalog{Versions: versions, Current: CurrentVersion, Scopes: ScopeCatalog(), Topics: Topics,
		APIURL: strings.TrimRight(s.cfg.APIURL, "/"), DocsURL: s.cfg.DocsURL}, nil)
}

// ---------- webhooks ----------

func (s *Service) httpSubscriptions(w http.ResponseWriter, r *http.Request) {
	var app *uuid.UUID
	if v := r.URL.Query().Get("app_id"); v != "" {
		if id, err := uuid.Parse(v); err == nil {
			app = &id
		}
	}
	list, err := s.Subscriptions(r.Context(), app)
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpCreateSubscription(w http.ResponseWriter, r *http.Request) {
	in, err := decode[SubscriptionInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.CreateSubscription(r.Context(), in)
	reply(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpSubscription(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.Subscription(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpUpdateSubscription(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[SubscriptionInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.UpdateSubscription(r.Context(), id, in)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDeleteSubscription(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err == nil {
		err = s.DeleteSubscription(r.Context(), id)
	}
	reply(w, r, 0, nil, err)
}

func (s *Service) httpSetActive(active bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := param(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.SetSubscriptionActive(r.Context(), id, active)
		reply(w, r, http.StatusOK, out, err)
	}
}

func (s *Service) httpTest(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.Test(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDeliveries(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	out, err := s.Deliveries(r.Context(), id, limit)
	reply(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpResend(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	wid, err := param(r, "webhook_id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.Resend(r.Context(), id, wid)
	reply(w, r, http.StatusOK, out, err)
}

// httpDestinationSetup: our AWS account and the store's external id, and our
// Google service account, for setting up cloud destinations (specs-v2/67).
func (s *Service) httpDestinationSetup(w http.ResponseWriter, r *http.Request) {
	out, err := s.DestinationSetup(r.Context())
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpSigningKey(w http.ResponseWriter, r *http.Request) {
	k, err := s.WebhookSigningKey(r.Context())
	reply(w, r, http.StatusOK, k, err)
}

func (s *Service) httpRotateSigningKey(w http.ResponseWriter, r *http.Request) {
	k, err := s.RotateSigningKey(r.Context())
	reply(w, r, http.StatusOK, k, err)
}

// ---------- app-only ----------

func (s *Service) httpAccessScopes(w http.ResponseWriter, r *http.Request) {
	c, _ := CallerFrom(r.Context())
	out := make([]map[string]string, 0, len(c.Scopes))
	for _, sc := range c.Scopes {
		out = append(out, map[string]string{"handle": sc})
	}
	reply(w, r, http.StatusOK, map[string]any{"access_scopes": out}, nil)
}

// Shop is the store as apps see it.
type Shop struct {
	ID             uuid.UUID `json:"id"`
	Name           string    `json:"name"`
	Handle         string    `json:"handle"`
	Domain         string    `json:"domain"`
	Email          string    `json:"email"`
	Phone          string    `json:"phone"`
	Country        string    `json:"country"`
	Currency       string    `json:"currency"`
	Timezone       string    `json:"timezone"`
	PrimaryLocale  string    `json:"primary_locale"`
	EnabledLocales []string  `json:"enabled_locales"`
	WeightUnit     string    `json:"weight_unit"`
	Plan           string    `json:"plan"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
}

func (s *Service) httpShop(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc := current(ctx)
	out := Shop{ID: sc.ID, Name: sc.Name, Handle: sc.Handle, Domain: s.storeDomain(sc), Country: sc.Country, Currency: sc.Currency,
		Timezone: sc.Timezone, PrimaryLocale: sc.PrimaryLocale, Status: string(sc.Status)}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT coalesce(contact_email::text, ''), coalesce(support_phone, '') FROM store_settings`).Scan(&out.Email, &out.Phone)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	if err == nil {
		err = s.platform.QueryRow(ctx, `SELECT st.enabled_locales, st.weight_unit, st.created_at,
			coalesce((SELECT p.key FROM subscriptions sub JOIN plans p ON p.id = sub.plan_id WHERE sub.store_id = st.id), '')
			FROM stores st WHERE st.id = $1`, sc.ID).Scan(&out.EnabledLocales, &out.WeightUnit, &out.CreatedAt, &out.Plan)
	}
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpBulkList(w http.ResponseWriter, r *http.Request) {
	out, err := s.BulkOperations(r.Context())
	reply(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpBulkStart(w http.ResponseWriter, r *http.Request) {
	in, err := decode[BulkInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.StartBulk(r.Context(), in)
	reply(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpBulkGet(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.BulkOperation(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpBulkCancel(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.CancelBulk(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}

// ---------- partners ----------

func userID(r *http.Request) uuid.UUID {
	p, _ := oauth.PrincipalFrom(r.Context())
	return p.UserID
}

func (s *Service) httpPartnerApps(w http.ResponseWriter, r *http.Request) {
	org, err := param(r, "org")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.PartnerApps(r.Context(), userID(r), org)
	reply(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpCreatePartnerApp(w http.ResponseWriter, r *http.Request) {
	org, err := param(r, "org")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[PartnerAppInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.CreatePartnerApp(r.Context(), userID(r), org, in)
	reply(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpUpdatePartnerApp(w http.ResponseWriter, r *http.Request) {
	org, err := param(r, "org")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[PartnerAppInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.UpdatePartnerApp(r.Context(), userID(r), org, id, in)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDeletePartnerApp(w http.ResponseWriter, r *http.Request) {
	org, err := param(r, "org")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	id, err := param(r, "id")
	if err == nil {
		err = s.DeletePartnerApp(r.Context(), userID(r), org, id)
	}
	reply(w, r, 0, nil, err)
}

func (s *Service) httpPartnerSecret(w http.ResponseWriter, r *http.Request) {
	org, err := param(r, "org")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[struct {
		Rotate bool `json:"rotate"`
	}](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.PartnerSecret(r.Context(), userID(r), org, id, in.Rotate)
	reply(w, r, http.StatusOK, out, err)
}

func orgApp(w http.ResponseWriter, r *http.Request) (org, id uuid.UUID, ok bool) {
	org, err := param(r, "org")
	if err == nil {
		id, err = param(r, "id")
	}
	if err != nil {
		reply(w, r, 0, nil, err)
		return org, id, false
	}
	return org, id, true
}

func (s *Service) httpAppVersions(w http.ResponseWriter, r *http.Request) {
	org, id, ok := orgApp(w, r)
	if !ok {
		return
	}
	out, err := s.AppVersions(r.Context(), userID(r), org, id)
	reply(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpSubmitVersion(w http.ResponseWriter, r *http.Request) {
	org, id, ok := orgApp(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBundleBytes))
	if err != nil {
		reply(w, r, 0, nil, errs.Invalid("too_large", "An app version can be at most 10 MB."))
		return
	}
	q := r.URL.Query()
	out, err := s.SubmitVersion(r.Context(), userID(r), org, id, body, q.Get("message"), q.Get("release") == "true")
	reply(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpReleaseVersion(w http.ResponseWriter, r *http.Request) {
	org, id, ok := orgApp(w, r)
	if !ok {
		return
	}
	vid, err := param(r, "vid")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.ReleaseVersion(r.Context(), userID(r), org, id, vid)
	reply(w, r, http.StatusOK, out, err)
}
