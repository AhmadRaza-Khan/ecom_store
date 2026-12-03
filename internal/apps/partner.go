package apps

// Partner apps (30 §2): an agency builds one app (an Odoo connector, say)
// and several of its clients install it. Not listed anywhere: the partner
// sends the install link. Install is OAuth's authorization-code flow: the
// merchant approves the scopes in admin, the browser goes back to the
// partner with a one-time code, and the partner's server exchanges it (with
// its client secret) for that store's access token.

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

var (
	errOrg            = errs.NotFound("org_not_found", "Organization not found.")
	errOrgRole        = errs.Forbidden("org_permission_denied", "Your role in this organization doesn't allow this.")
	errPartnerOnly    = errs.Forbidden("partner_only", "Only partner organizations can build connected apps.")
	errUnknownClient  = errs.NotFound("unknown_app", "This app doesn't exist or was deleted.")
	errRedirect       = errs.Invalid("invalid_redirect_uri", "The redirect address isn't one the app registered.")
	errInstalledApps  = errs.Conflict("app_installed", "Stores still have this app installed. They need to uninstall it first.")
	codeTTL           = 10 * time.Minute
	partnerBuildRoles = []string{"owner", "admin", "builder"}
)

type PartnerApp struct {
	ID             uuid.UUID `json:"id"`
	OrgID          uuid.UUID `json:"org_id"`
	Name           string    `json:"name"`
	DeveloperEmail string    `json:"developer_email"`
	AppURL         string    `json:"app_url"`
	ClientID       string    `json:"client_id"`
	RedirectURLs   []string  `json:"redirect_urls"`
	Scopes         []string  `json:"scopes"`
	APIVersion     string    `json:"api_version"`
	Installs       int       `json:"installs"`
	CreatedAt      time.Time `json:"created_at"`
	Version        int       `json:"version"`
	InstallURL     string    `json:"install_url"`
	// Handle names the app in stores' themes (app blocks) and URLs.
	Handle string `json:"handle"`
	// Distribution: unlisted (anyone with the install link) or custom (one
	// store, CustomStore); public listing comes with App Store review.
	Distribution string `json:"distribution"`
	CustomStore  string `json:"custom_store,omitempty"`
	// CurrentVersion: the released version stores run ("" before the first).
	CurrentVersion string `json:"current_version,omitempty"`
	// Disabled: switched off by Sooquna (DisabledReason says why).
	Disabled       bool   `json:"disabled"`
	DisabledReason string `json:"disabled_reason,omitempty"`
	// ClientSecret is set when created, revealed or rotated.
	ClientSecret string `json:"client_secret,omitempty"`
}

type PartnerAppInput struct {
	Name           string   `json:"name"`
	DeveloperEmail string   `json:"developer_email"`
	AppURL         string   `json:"app_url"`
	RedirectURLs   []string `json:"redirect_urls"`
	Scopes         []string `json:"scopes"`
	APIVersion     string   `json:"api_version"`
	Version        int      `json:"version"`
	// Handle: set once, when the app is created (blank: from the name).
	Handle       string `json:"handle"`
	Distribution string `json:"distribution"`
	// CustomStore: the store handle a custom app is for.
	CustomStore string `json:"custom_store"`
}

func (in *PartnerAppInput) validate() error {
	in.Distribution = strings.TrimSpace(in.Distribution)
	in.CustomStore = strings.ToLower(strings.TrimSpace(in.CustomStore))
	switch in.Distribution {
	case "":
		in.Distribution = "unlisted"
	case "unlisted", "custom", "public": // public only as it is (UpdatePartnerApp): apps become public through App Store review
	default:
		return fieldErr("distribution", "invalid", "Choose unlisted or custom.")
	}
	if in.Distribution == "custom" && in.CustomStore == "" {
		return fieldErr("custom_store", "required", "Enter the store a custom app is for.")
	}
	if in.Distribution != "custom" {
		in.CustomStore = ""
	}
	base := AppInput{Name: in.Name, DeveloperEmail: in.DeveloperEmail, Scopes: in.Scopes, APIVersion: in.APIVersion}
	if err := base.validate(); err != nil {
		return err
	}
	in.Name, in.DeveloperEmail, in.Scopes, in.APIVersion = base.Name, base.DeveloperEmail, base.Scopes, base.APIVersion
	if in.DeveloperEmail == "" {
		return fieldErr("developer_email", "required", "Enter the developer's email (we write there about the app).")
	}
	if len(in.Scopes) == 0 {
		return fieldErr("scopes", "required", "Choose the access the app needs.")
	}
	in.AppURL = strings.TrimSpace(in.AppURL)
	if in.AppURL != "" && !strings.HasPrefix(in.AppURL, "https://") {
		return fieldErr("app_url", "invalid", "Use an https:// address.")
	}
	if len(in.RedirectURLs) == 0 || len(in.RedirectURLs) > 10 {
		return fieldErr("redirect_urls", "required", "Add 1 to 10 redirect addresses.")
	}
	for i, r := range in.RedirectURLs {
		r = strings.TrimSpace(r)
		u, err := url.Parse(r)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.Fragment != "" || utf8.RuneCountInString(r) > 2048 {
			return fieldErr("redirect_urls", "invalid", "Redirect addresses must be https:// without a #fragment.")
		}
		in.RedirectURLs[i] = r
	}
	return nil
}

// requireOrg checks the user's role in a partner organization.
func (s *Service) requireOrg(ctx context.Context, userID, orgID uuid.UUID, roles ...string) error {
	var role, typ, status string
	err := s.platform.QueryRow(ctx, `SELECT m.role::text, o.type::text, coalesce(o.partner_status::text, '') FROM organization_members m
		JOIN organizations o ON o.id = m.org_id WHERE m.org_id = $1 AND m.user_id = $2`, orgID, userID).Scan(&role, &typ, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return errOrg
	}
	if err != nil {
		return err
	}
	if typ != "partner" {
		return errPartnerOnly
	}
	if len(roles) > 0 && status != "approved" {
		return errs.Forbidden("partner_not_approved", "Your partner account needs to be approved before you build apps.")
	}
	if len(roles) > 0 && !slices.Contains(roles, role) {
		return errOrgRole
	}
	return nil
}

func (s *Service) installURL(clientID string) string {
	return strings.TrimRight(s.cfg.AdminURL, "/") + "/apps/install?client_id=" + url.QueryEscape(clientID)
}

const partnerCols = `p.id, p.org_id, p.name, p.developer_email::text, p.app_url, p.client_id, p.redirect_urls, p.scopes, p.api_version, p.created_at, p.version,
	(SELECT count(*) FROM apps a WHERE a.partner_app_id = p.id AND a.status = 'active'), p.handle, p.distribution,
	coalesce((SELECT st.handle FROM stores st WHERE st.id = p.custom_store_id), ''),
	coalesce((SELECT v.version FROM app_versions v WHERE v.id = p.current_version_id), ''), p.disabled_at IS NOT NULL, p.disabled_reason`

func (s *Service) scanPartner(r pgx.CollectableRow) (PartnerApp, error) {
	var p PartnerApp
	err := r.Scan(&p.ID, &p.OrgID, &p.Name, &p.DeveloperEmail, &p.AppURL, &p.ClientID, &p.RedirectURLs, &p.Scopes, &p.APIVersion, &p.CreatedAt,
		&p.Version, &p.Installs, &p.Handle, &p.Distribution, &p.CustomStore, &p.CurrentVersion, &p.Disabled, &p.DisabledReason)
	p.InstallURL = s.installURL(p.ClientID)
	return p, err
}

func (s *Service) PartnerApps(ctx context.Context, userID, orgID uuid.UUID) ([]PartnerApp, error) {
	if err := s.requireOrg(ctx, userID, orgID); err != nil {
		return nil, err
	}
	rows, err := s.platform.Query(ctx, `SELECT `+partnerCols+` FROM partner_apps p WHERE p.org_id = $1 ORDER BY p.created_at DESC`, orgID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, s.scanPartner)
	if out == nil {
		out = []PartnerApp{}
	}
	return out, err
}

func (s *Service) partnerApp(ctx context.Context, orgID, id uuid.UUID) (PartnerApp, error) {
	rows, err := s.platform.Query(ctx, `SELECT `+partnerCols+` FROM partner_apps p WHERE p.id = $1 AND p.org_id = $2`, id, orgID)
	if err != nil {
		return PartnerApp{}, err
	}
	p, err := pgx.CollectExactlyOneRow(rows, s.scanPartner)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

func (s *Service) platformAudit(ctx context.Context, action string, userID, orgID, appID uuid.UUID, meta map[string]any) error {
	if meta == nil {
		meta = map[string]any{}
	}
	meta["org_id"], meta["partner_app_id"] = orgID, appID
	a := audit.ActorFrom(ctx)
	audit.PlatformRecorder{Pool: s.platform, Log: s.log}.Record(ctx, audit.Event{Action: action, ActorType: "user", ActorID: userID.String(),
		Resource: "partner_app:" + appID.String(), Data: meta, IP: a.IP.String(), UserAgent: a.UserAgent})
	return nil
}

func (s *Service) CreatePartnerApp(ctx context.Context, userID, orgID uuid.UUID, in PartnerAppInput) (PartnerApp, error) {
	if err := s.requireOrg(ctx, userID, orgID, partnerBuildRoles...); err != nil {
		return PartnerApp{}, err
	}
	if err := in.validate(); err != nil {
		return PartnerApp{}, err
	}
	if in.Distribution == "public" {
		return PartnerApp{}, errPublicByReview
	}
	id := ids.New()
	secret := prefixSecret + random62(40)
	enc, err := s.seal(secret, id)
	if err != nil {
		return PartnerApp{}, err
	}
	handle := strings.ToLower(strings.TrimSpace(in.Handle))
	if handle == "" {
		handle = slugHandle(in.Name)
	}
	if !handleRe.MatchString(handle) {
		return PartnerApp{}, fieldErr("handle", "invalid", "Use 3–50 lowercase letters, digits and dashes.")
	}
	customStore, err := s.customStoreID(ctx, in.CustomStore)
	if err != nil {
		return PartnerApp{}, err
	}
	if _, err := s.platform.Exec(ctx, `INSERT INTO partner_apps (id, org_id, name, developer_email, app_url, client_id, client_secret_enc, redirect_urls,
		scopes, api_version, created_by, handle, distribution, custom_store_id) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		id, orgID, in.Name, in.DeveloperEmail, in.AppURL, prefixClientID+random62(24), enc, in.RedirectURLs, in.Scopes, in.APIVersion, userID,
		handle, in.Distribution, customStore); err != nil {
		if isUnique(err) {
			return PartnerApp{}, fieldErr("handle", "taken", "Another app uses this handle.")
		}
		return PartnerApp{}, err
	}
	if err := s.platformAudit(ctx, "partner_app.created", userID, orgID, id, map[string]any{"name": in.Name}); err != nil {
		return PartnerApp{}, err
	}
	p, err := s.partnerApp(ctx, orgID, id)
	p.ClientSecret = secret
	return p, err
}

func (s *Service) UpdatePartnerApp(ctx context.Context, userID, orgID, id uuid.UUID, in PartnerAppInput) (PartnerApp, error) {
	if err := s.requireOrg(ctx, userID, orgID, partnerBuildRoles...); err != nil {
		return PartnerApp{}, err
	}
	if err := in.validate(); err != nil {
		return PartnerApp{}, err
	}
	cur, err := s.partnerApp(ctx, orgID, id)
	if err != nil {
		return PartnerApp{}, err
	}
	// Public comes from App Store review, and a public app leaves the App
	// Store by withdrawing its listing (WithdrawListing).
	if (in.Distribution == "public") != (cur.Distribution == "public") {
		if in.Distribution == "public" {
			return PartnerApp{}, errPublicByReview
		}
		return PartnerApp{}, fieldErr("distribution", "listed", "This app is in the App Store. Withdraw its listing to make it unlisted.")
	}
	if reviewed, public, err := s.reviewedScopes(ctx, id); err != nil {
		return PartnerApp{}, err
	} else if public && !covers(reviewed, in.Scopes) {
		return PartnerApp{}, errScopeReview
	}
	customStore, err := s.customStoreID(ctx, in.CustomStore)
	if err != nil {
		return PartnerApp{}, err
	}
	tag, err := s.platform.Exec(ctx, `UPDATE partner_apps SET name = $3, developer_email = $4, app_url = $5, redirect_urls = $6, scopes = $7,
		api_version = $8, distribution = $10, custom_store_id = $11, version = version + 1 WHERE id = $1 AND org_id = $2 AND version = $9`,
		id, orgID, in.Name, in.DeveloperEmail, in.AppURL, in.RedirectURLs, in.Scopes, in.APIVersion, in.Version, in.Distribution, customStore)
	if err != nil {
		return PartnerApp{}, err
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.partnerApp(ctx, orgID, id); err != nil {
			return PartnerApp{}, err
		}
		return PartnerApp{}, ErrVersion
	}
	// Stores keep the scopes they approved; a wider set needs a new install.
	if err := s.platformAudit(ctx, "partner_app.updated", userID, orgID, id, map[string]any{"scopes": in.Scopes}); err != nil {
		return PartnerApp{}, err
	}
	return s.partnerApp(ctx, orgID, id)
}

// PartnerSecret reveals (or rotates) a partner app's client secret.
func (s *Service) PartnerSecret(ctx context.Context, userID, orgID, id uuid.UUID, rotate bool) (PartnerApp, error) {
	if err := s.requireOrg(ctx, userID, orgID, "owner", "admin"); err != nil {
		return PartnerApp{}, err
	}
	p, err := s.partnerApp(ctx, orgID, id)
	if err != nil {
		return p, err
	}
	if rotate {
		p.ClientSecret = prefixSecret + random62(40)
		enc, err := s.seal(p.ClientSecret, id)
		if err != nil {
			return p, err
		}
		if _, err := s.platform.Exec(ctx, `UPDATE partner_apps SET client_secret_enc = $2, version = version + 1 WHERE id = $1`, id, enc); err != nil {
			return p, err
		}
	} else if p.ClientSecret, err = s.partnerSecret(ctx, id); err != nil {
		return p, err
	}
	action := map[bool]string{true: "partner_app.secret_rotated", false: "partner_app.secret_revealed"}[rotate]
	return p, s.platformAudit(ctx, action, userID, orgID, id, nil)
}

func (s *Service) DeletePartnerApp(ctx context.Context, userID, orgID, id uuid.UUID) error {
	if err := s.requireOrg(ctx, userID, orgID, "owner", "admin"); err != nil {
		return err
	}
	p, err := s.partnerApp(ctx, orgID, id)
	if err != nil {
		return err
	}
	if p.Installs > 0 {
		return errInstalledApps
	}
	if _, err := s.platform.Exec(ctx, `DELETE FROM partner_apps WHERE id = $1`, id); err != nil {
		return err
	}
	return s.platformAudit(ctx, "partner_app.deleted", userID, orgID, id, map[string]any{"name": p.Name})
}

// customStoreID finds the store a custom app is for.
func (s *Service) customStoreID(ctx context.Context, handle string) (*uuid.UUID, error) {
	if handle == "" {
		return nil, nil
	}
	handle = strings.TrimSuffix(strings.TrimSuffix(handle, ".sooquna.store"), ".sooquna.test")
	var id uuid.UUID
	err := s.platform.QueryRow(ctx, `SELECT id FROM stores WHERE handle = $1`, handle).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fieldErr("custom_store", "not_found", "No store has this address.")
	}
	return &id, err
}

// slugHandle makes an app handle from its name.
func slugHandle(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	h := strings.Trim(b.String(), "-")
	if len(h) > 40 {
		h = strings.Trim(h[:40], "-")
	}
	if h == "" {
		h = "app" // a name in another script
	}
	return h + "-" + strings.ToLower(random62(5))
}

func isUnique(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

func (s *Service) partnerSecret(ctx context.Context, id uuid.UUID) (string, error) {
	var enc []byte
	if err := s.platform.QueryRow(ctx, `SELECT client_secret_enc FROM partner_apps WHERE id = $1`, id).Scan(&enc); err != nil {
		return "", err
	}
	return s.open(enc, id)
}

// ---------- install (merchant side) ----------

type ScopeInfo struct {
	Key         string `json:"key"`
	Description string `json:"description"`
	Write       bool   `json:"write"`
}

func scopeInfo(scopes []string) []ScopeInfo {
	out := make([]ScopeInfo, 0, len(scopes))
	for _, sc := range scopes {
		switch sc {
		case authz.ScopeAllOrders:
			out = append(out, ScopeInfo{Key: sc, Description: "Orders older than 60 days."})
			continue
		case authz.ScopeCustomerPII:
			out = append(out, ScopeInfo{Key: sc, Description: "Customers' names, emails, phone numbers and addresses."})
			continue
		}
		kind, key, _ := strings.Cut(sc, "_")
		if r, ok := authz.ScopeResource(key); ok {
			out = append(out, ScopeInfo{Key: sc, Description: r.Description, Write: kind == "write"})
		}
	}
	return out
}

type InstallRequest struct {
	ClientID    string `json:"client_id"`
	Scope       string `json:"scope"` // comma separated; empty: everything the app registered
	RedirectURI string `json:"redirect_uri"`
	State       string `json:"state"`
}

type InstallInfo struct {
	Name           string      `json:"name"`
	DeveloperEmail string      `json:"developer_email"`
	AppURL         string      `json:"app_url"`
	Scopes         []ScopeInfo `json:"scopes"`
	Installed      bool        `json:"installed"`
	RedirectURI    string      `json:"redirect_uri"`
}

type partnerRow struct {
	id                  uuid.UUID
	name, email, appURL string
	redirects, scopes   []string
	version             string
	secretEnc           []byte
	clientID            string
	disabled            bool
	customStore         *uuid.UUID
	currentVersion      *uuid.UUID
}

func (s *Service) partnerByClient(ctx context.Context, clientID string) (partnerRow, error) {
	var p partnerRow
	err := s.platform.QueryRow(ctx, `SELECT id, name, developer_email::text, app_url, redirect_urls, scopes, api_version, client_secret_enc, client_id,
		disabled_at IS NOT NULL, custom_store_id, current_version_id
		FROM partner_apps WHERE client_id = $1`, clientID).Scan(&p.id, &p.name, &p.email, &p.appURL, &p.redirects, &p.scopes, &p.version, &p.secretEnc, &p.clientID,
		&p.disabled, &p.customStore, &p.currentVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, errUnknownClient
	}
	return p, err
}

// resolve checks an install request against the app's registration.
func (s *Service) resolve(ctx context.Context, in InstallRequest) (partnerRow, []string, string, error) {
	p, err := s.partnerByClient(ctx, strings.TrimSpace(in.ClientID))
	if err != nil {
		return p, nil, "", err
	}
	if p.disabled {
		return p, nil, "", errAppDisabled
	}
	// A custom app installs only in the store it was made for.
	if p.customStore != nil && *p.customStore != current(ctx).ID {
		return p, nil, "", errUnknownClient
	}
	redirect := strings.TrimSpace(in.RedirectURI)
	if redirect == "" {
		redirect = p.redirects[0]
	}
	if !slices.Contains(p.redirects, redirect) {
		return p, nil, "", errRedirect
	}
	scopes := p.scopes
	if in.Scope != "" {
		scopes = nil
		for _, sc := range strings.Split(in.Scope, ",") {
			if sc = strings.TrimSpace(sc); sc != "" {
				if !slices.Contains(p.scopes, sc) && !slices.Contains(p.scopes, "write_"+strings.TrimPrefix(sc, "read_")) {
					return p, nil, "", errs.Invalid("invalid_scope", "The app asked for access it didn't register: "+sc+".")
				}
				scopes = append(scopes, sc)
			}
		}
	}
	scopes, err = cleanScopes(scopes)
	return p, scopes, redirect, err
}

// InstallInfo is what the consent screen shows.
func (s *Service) InstallInfo(ctx context.Context, in InstallRequest) (InstallInfo, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return InstallInfo{}, err
	}
	p, scopes, redirect, err := s.resolve(ctx, in)
	if err != nil {
		return InstallInfo{}, err
	}
	out := InstallInfo{Name: p.name, DeveloperEmail: p.email, AppURL: p.appURL, Scopes: scopeInfo(scopes), RedirectURI: redirect}
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE partner_app_id = $1 AND status = 'active')`, p.id).Scan(&out.Installed)
	})
	return out, err
}

// Authorize installs (or updates) the app in the store and returns where to
// send the browser: the partner's redirect with a one-time code.
func (s *Service) Authorize(ctx context.Context, in InstallRequest) (string, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return "", err
	}
	p, scopes, redirect, err := s.resolve(ctx, in)
	if err != nil {
		return "", err
	}
	if len(in.State) > 512 {
		return "", errs.Invalid("invalid_state", "The state parameter is too long.")
	}
	code := "sooquna_code_" + random62(40)
	sc := current(ctx)
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var appID uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM apps WHERE partner_app_id = $1 AND status = 'active' FOR UPDATE`, p.id).Scan(&appID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			appID = ids.New()
			if _, err := tx.Exec(ctx, `INSERT INTO apps (store_id, id, kind, partner_app_id, name, developer_email, scopes, api_version, client_id,
				installed_by, created_by) VALUES ($1, $2, 'partner', $3, $4, $5, $6, $7, $8, $9, $10)`, tx.StoreID(), appID, p.id, p.name, p.email, scopes,
				p.version, p.clientID, actorUser(ctx), audit.ActorFrom(ctx).Name); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if _, err := tx.Exec(ctx, `UPDATE apps SET scopes = $2, name = $3, version = version + 1 WHERE id = $1`, appID, scopes, p.name); err != nil {
				return err
			}
		}
		// The store runs the app's current version (and approves a pending one).
		if p.currentVersion != nil {
			m, err := s.installedManifest(ctx, p.currentVersion)
			if err != nil {
				return err
			}
			if m != nil {
				if err := s.setVersion(ctx, tx, appID, *p.currentVersion, *m); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app_authorization_codes (store_id, code_hash, partner_app_id, app_id, scopes, redirect_uri, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, tx.StoreID(), HashToken(code), p.id, appID, scopes, redirect, s.now().Add(codeTTL)); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "app.installed", ResourceType: "app", ResourceID: appID.String(),
			Metadata: map[string]any{"name": p.name, "scopes": scopes, "partner_app_id": p.id}})
	})
	if err != nil {
		return "", err
	}
	s.bumpStorefront(ctx, sc.ID)
	u, _ := url.Parse(redirect)
	q := u.Query()
	q.Set("code", code)
	q.Set("store", sc.Handle)
	q.Set("store_id", sc.ID.String())
	if in.State != "" {
		q.Set("state", in.State)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func actorUser(ctx context.Context) *uuid.UUID {
	if e, ok := authz.FromContext(ctx); ok && e.UserID != uuid.Nil {
		id := e.UserID
		return &id
	}
	return nil
}

// TokenResponse is the code exchange's answer.
type TokenResponse struct {
	AccessToken string `json:"access_token"`
	Scope       string `json:"scope"`
	StoreID     string `json:"store_id"`
	Store       string `json:"store"`
}

type oauthError struct {
	Error       string `json:"error"`
	Description string `json:"error_description"`
}

// HTTPAccessToken is POST /admin/oauth/access_token (client_id,
// client_secret, code; JSON or form).
func (s *Service) HTTPAccessToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		Code         string `json:"code"`
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		if err := httpx.DecodeJSON(w, r, &in, 8<<10); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, oauthError{"invalid_request", "Send client_id, client_secret and code."})
			return
		}
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		_ = r.ParseForm()
		in.ClientID, in.ClientSecret, in.Code = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret"), r.PostForm.Get("code")
	}
	if id, secret, ok := r.BasicAuth(); ok && in.ClientID == "" {
		in.ClientID, in.ClientSecret = id, secret
	}
	if s.limiter != nil {
		key := "rl:oauth_code:" + httpx.ClientIP(r, s.cfg.ClientIPSource).String()
		if res, err := s.limiter.Allow(r.Context(), key, ratelimit.PerMinute(30, 10)); err == nil && !res.Allowed {
			httpx.WriteJSON(w, http.StatusTooManyRequests, oauthError{"slow_down", "Too many requests."})
			return
		}
	}
	out, err := s.Exchange(r.Context(), in.ClientID, in.ClientSecret, in.Code)
	switch {
	case errors.Is(err, errInvalidClient):
		httpx.WriteJSON(w, http.StatusUnauthorized, oauthError{"invalid_client", "The client id or secret is wrong."})
	case errors.Is(err, errInvalidGrant):
		httpx.WriteJSON(w, http.StatusBadRequest, oauthError{"invalid_grant", "The code is invalid, expired or already used."})
	case err != nil:
		s.log.ErrorContext(r.Context(), "app code exchange", "error", err)
		httpx.WriteJSON(w, http.StatusInternalServerError, oauthError{"server_error", "Try again."})
	default:
		httpx.WriteJSON(w, http.StatusOK, out)
	}
}

var (
	errInvalidClient = errors.New("invalid client")
	errInvalidGrant  = errors.New("invalid grant")
)

// Exchange turns a code into the store's offline access token.
func (s *Service) Exchange(ctx context.Context, clientID, clientSecret, code string) (TokenResponse, error) {
	p, err := s.partnerByClient(ctx, strings.TrimSpace(clientID))
	if errors.Is(err, errUnknownClient) {
		return TokenResponse{}, errInvalidClient
	}
	if err != nil {
		return TokenResponse{}, err
	}
	secret, err := s.open(p.secretEnc, p.id)
	if err != nil {
		return TokenResponse{}, err
	}
	if subtle.ConstantTimeCompare([]byte(secret), []byte(clientSecret)) != 1 {
		return TokenResponse{}, errInvalidClient
	}
	var storeID, partnerID uuid.UUID
	// nosemgrep: tenant-query-on-raw-pool -- the install code identifies the store: a SECURITY DEFINER lookup by hash
	err = s.tdb.Pool().QueryRow(ctx, `SELECT store_id, partner_app_id FROM app_code_by_hash($1)`, HashToken(code)).Scan(&storeID, &partnerID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && partnerID != p.id) {
		return TokenResponse{}, errInvalidGrant
	}
	if err != nil {
		return TokenResponse{}, err
	}
	ctx, err = s.forStore(ctx, storeID)
	if err != nil {
		return TokenResponse{}, err
	}
	ctx = audit.WithActor(ctx, audit.Actor{Type: "api_client", Name: p.name})
	var out TokenResponse
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var appID uuid.UUID
		var scopes []string
		err := tx.QueryRow(ctx, `UPDATE app_authorization_codes SET used_at = now() WHERE code_hash = $1 AND used_at IS NULL AND expires_at > now()
			RETURNING app_id, scopes`, HashToken(code)).Scan(&appID, &scopes)
		if errors.Is(err, pgx.ErrNoRows) {
			return errInvalidGrant
		}
		if err != nil {
			return err
		}
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM apps WHERE id = $1`, appID).Scan(&status); err != nil {
			return err
		}
		if status != "active" {
			return errInvalidGrant
		}
		// One live token per installation: a new exchange replaces the old.
		if _, err := tx.Exec(ctx, `UPDATE api_tokens SET revoked_at = now() WHERE app_id = $1 AND kind = 'admin' AND revoked_at IS NULL`, appID); err != nil {
			return err
		}
		t, err := s.issueToken(ctx, tx, appID, "admin", scopes)
		if err != nil {
			return err
		}
		out = TokenResponse{AccessToken: t.Value, Scope: strings.Join(scopes, ","), StoreID: storeID.String(), Store: current(ctx).Handle}
		return audit.Write(ctx, tx, audit.Entry{Action: "app.token_created", ResourceType: "app", ResourceID: appID.String(),
			Metadata: map[string]any{"kind": "admin", "last4": t.Last4, "via": "oauth"}})
	})
	return out, err
}
