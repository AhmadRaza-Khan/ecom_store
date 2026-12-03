package apps

// Partner apps in a store's admin (specs-v2/43): what each installed app
// adds (admin pages, theme blocks and embeds), its embeds' switches and
// settings, an update waiting for approval, and session tokens for its
// embedded pages.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// InstalledApp is a partner app installed in the store.
type InstalledApp struct {
	ID          uuid.UUID       `json:"id"`
	Name        string          `json:"name"`
	Handle      string          `json:"handle"`
	Developer   string          `json:"developer"`
	ClientID    string          `json:"client_id"`
	AppURL      string          `json:"app_url"`
	Embedded    bool            `json:"embedded"`
	Version     string          `json:"version"`
	Scopes      []string        `json:"scopes"`
	InstalledAt time.Time       `json:"installed_at"`
	Disabled    bool            `json:"disabled"` // switched off by Sooquna
	Links       []AdminLink     `json:"links"`
	Blocks      []AppBlock      `json:"blocks"`
	Embeds      []EmbedState    `json:"embeds"`
	Functions   []FunctionState `json:"functions"`
	// CheckoutExtensions and Pixels: checkout UI extensions and pixels.
	CheckoutExtensions []ExtensionState `json:"checkout_extensions"`
	Pixels             []ExtensionState `json:"pixels"`
	Update             *PendingWhich    `json:"update,omitempty"`
}

type AppBlock struct {
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Type   string `json:"type"` // @app/<app>/<block>
}

// EmbedState is an app embed and whether the store has it on.
type EmbedState struct {
	Handle   string             `json:"handle"`
	Name     string             `json:"name"`
	Target   string             `json:"target"`
	Enabled  bool               `json:"enabled"`
	Settings map[string]any     `json:"settings"`
	Schema   []themepkg.Setting `json:"schema"`
}

// PendingWhich is a released version that needs more access.
type PendingWhich struct {
	Version   string   `json:"version"`
	Message   string   `json:"message"`
	Scopes    []string `json:"scopes"`
	NewScopes []string `json:"new_scopes"`
}

type installRow struct {
	appID, partner        uuid.UUID
	version, pending      *uuid.UUID
	name, email, clientID string
	scopes                []string
	installedAt           time.Time
}

// InstalledApps lists the store's partner apps (every member: the sidebar
// shows their admin pages).
func (s *Service) InstalledApps(ctx context.Context) ([]InstalledApp, error) {
	var rowsOut []installRow
	var embeds map[string]embedRow
	var fnCfgs map[string]fnConfig
	var exts map[string]extRow
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id, partner_app_id, app_version_id, pending_version_id, name, coalesce(developer_email::text, ''), client_id,
			scopes, installed_at FROM apps WHERE status = 'active' AND partner_app_id IS NOT NULL ORDER BY name`)
		if err != nil {
			return err
		}
		rowsOut, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (installRow, error) {
			var a installRow
			err := r.Scan(&a.appID, &a.partner, &a.version, &a.pending, &a.name, &a.email, &a.clientID, &a.scopes, &a.installedAt)
			return a, err
		})
		if err != nil {
			return err
		}
		if embeds, err = s.embedRows(ctx, tx); err != nil {
			return err
		}
		if fnCfgs, err = fnConfigs(ctx, tx); err != nil {
			return err
		}
		exts, err = extRows(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := []InstalledApp{}
	for _, r := range rowsOut {
		a, err := s.installedApp(ctx, r, embeds, fnCfgs, exts)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

func (s *Service) installedApp(ctx context.Context, r installRow, embeds map[string]embedRow, fnCfgs map[string]fnConfig,
	extCfgs map[string]extRow) (InstalledApp, error) {
	a := InstalledApp{ID: r.appID, Name: r.name, Developer: r.email, ClientID: r.clientID, Scopes: r.scopes, InstalledAt: r.installedAt,
		Links: []AdminLink{}, Blocks: []AppBlock{}, Embeds: []EmbedState{}, Functions: []FunctionState{},
		CheckoutExtensions: []ExtensionState{}, Pixels: []ExtensionState{}}
	if err := s.platform.QueryRow(ctx, `SELECT handle, app_url, disabled_at IS NOT NULL FROM partner_apps WHERE id = $1`, r.partner).
		Scan(&a.Handle, &a.AppURL, &a.Disabled); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return a, err
	}
	m, err := s.installedManifest(ctx, r.version)
	if err != nil {
		return a, err
	}
	if m != nil {
		a.Version, a.Embedded = m.Version, m.Embedded
		if m.AppURL != "" {
			a.AppURL = m.AppURL
		}
		exts, err := s.extensions(ctx, *r.version)
		if err != nil {
			return a, err
		}
		for _, e := range exts {
			switch e.Kind {
			case "admin_link":
				a.Links = append(a.Links, AdminLink{Label: e.Name, Path: e.Target})
			case "theme_block":
				a.Blocks = append(a.Blocks, AppBlock{Handle: e.Handle, Name: e.Name, Type: themepkg.AppBlockPrefix + a.Handle + "/" + e.Handle})
			case "theme_embed":
				es := EmbedState{Handle: e.Handle, Name: e.Name, Target: e.Target, Settings: map[string]any{}, Schema: schemaSettings(e.Config)}
				es.Enabled, _ = e.Config["default_on"].(bool)
				if row, ok := embeds[r.appID.String()+"/"+e.Handle]; ok {
					es.Enabled = row.enabled
					if row.settings != nil {
						es.Settings = row.settings
					}
				}
				a.Embeds = append(a.Embeds, es)
			case "function":
				a.Functions = append(a.Functions, functionState(e, fnCfgs, r.appID))
			case KindCheckoutUI:
				a.CheckoutExtensions = append(a.CheckoutExtensions, extensionState(e, extCfgs, r.appID))
			case KindWebPixel:
				a.Pixels = append(a.Pixels, extensionState(e, extCfgs, r.appID))
			}
		}
	}
	if r.pending != nil {
		var pm Manifest
		var raw []byte
		var msg string
		if err := s.platform.QueryRow(ctx, `SELECT manifest, message FROM app_versions WHERE id = $1`, *r.pending).Scan(&raw, &msg); err == nil {
			_ = json.Unmarshal(raw, &pm)
			u := &PendingWhich{Version: pm.Version, Message: msg, Scopes: pm.Scopes, NewScopes: []string{}}
			for _, sc := range pm.Scopes {
				if !covers(r.scopes, []string{sc}) {
					u.NewScopes = append(u.NewScopes, sc)
				}
			}
			a.Update = u
		}
	}
	return a, nil
}

// schemaSettings is the settings list of an extension's schema (config).
func schemaSettings(cfg map[string]any) []themepkg.Setting {
	raw, _ := json.Marshal(cfg["settings"])
	var out []themepkg.Setting
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = []themepkg.Setting{}
	}
	return out
}

// EmbedInput switches an app embed on or off, with its settings.
type EmbedInput struct {
	Enabled  bool           `json:"enabled"`
	Settings map[string]any `json:"settings"`
}

// SetEmbed saves a store's app embed (theme permission: it changes every page).
func (s *Service) SetEmbed(ctx context.Context, appID uuid.UUID, handle string, in EmbedInput) (EmbedState, error) {
	if err := authz.Require(ctx, authz.ThemesCustomize); err != nil {
		return EmbedState{}, err
	}
	var out EmbedState
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var version *uuid.UUID
		err := tx.QueryRow(ctx, `SELECT app_version_id FROM apps WHERE id = $1 AND status = 'active'`, appID).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && version == nil) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		exts, err := s.extensions(ctx, *version)
		if err != nil {
			return err
		}
		var ext *Extension
		for i := range exts {
			if exts[i].Kind == "theme_embed" && exts[i].Handle == handle {
				ext = &exts[i]
			}
		}
		if ext == nil {
			return errs.NotFound("embed_not_found", "This app has no such embed.")
		}
		defs := schemaSettings(ext.Config)
		if in.Settings == nil {
			in.Settings = map[string]any{}
		}
		if probs := themepkg.CheckSettingValues(defs, in.Settings); len(probs) > 0 {
			return errs.Invalid("invalid_settings", probs[0])
		}
		settings, _ := json.Marshal(in.Settings)
		if _, err := tx.Exec(ctx, `INSERT INTO store_app_embeds (store_id, app_id, handle, enabled, settings) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (store_id, app_id, handle) DO UPDATE SET enabled = EXCLUDED.enabled, settings = EXCLUDED.settings`,
			tx.StoreID(), appID, handle, in.Enabled, settings); err != nil {
			return err
		}
		out = EmbedState{Handle: handle, Name: ext.Name, Target: ext.Target, Enabled: in.Enabled, Settings: in.Settings, Schema: defs}
		action := "app.embed_disabled"
		if in.Enabled {
			action = "app.embed_enabled"
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "app", ResourceID: appID.String(), Metadata: map[string]any{"embed": handle}})
	})
	if err == nil {
		s.bumpStorefront(ctx, current(ctx).ID)
	}
	return out, err
}

// SessionToken is what an embedded app page gets from App Bridge: a JWT
// (HS256, the app's client secret) naming the store and the staff member.
type SessionToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

const sessionTokenTTL = time.Minute

// IssueSessionToken signs a session token for an installed partner app.
func (s *Service) IssueSessionToken(ctx context.Context, appID uuid.UUID) (SessionToken, error) {
	// Only staff signed in to this store get one (any member: the app
	// checks its own access).
	if _, ok := authz.FromContext(ctx); !ok {
		return SessionToken{}, errs.Forbidden("forbidden", "Sign in to this store to open its apps.")
	}
	var partner *uuid.UUID
	var clientID string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		err := tx.QueryRow(ctx, `SELECT partner_app_id, client_id FROM apps WHERE id = $1 AND status = 'active'`, appID).Scan(&partner, &clientID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	if err != nil {
		return SessionToken{}, err
	}
	if partner == nil {
		return SessionToken{}, errs.Invalid("not_embedded", "Only apps from the App Store have embedded pages.")
	}
	var disabled bool
	if err := s.platform.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM partner_apps WHERE id = $1`, *partner).Scan(&disabled); err != nil {
		return SessionToken{}, err
	}
	if disabled {
		return SessionToken{}, errAppDisabled
	}
	secret, err := s.partnerSecret(ctx, *partner)
	if err != nil {
		return SessionToken{}, err
	}
	sc := current(ctx)
	now := s.now().UTC()
	exp := now.Add(sessionTokenTTL)
	sub := ""
	if u := actorUser(ctx); u != nil {
		sub = u.String()
	}
	dest := ""
	if s.cfg.StorefrontURL != nil {
		dest = s.cfg.StorefrontURL(sc.Handle)
	}
	claims := map[string]any{
		"iss":  strings.TrimRight(s.cfg.AdminURL, "/") + "/store/" + sc.Handle,
		"dest": dest, "aud": clientID, "sub": sub, "store_id": sc.ID, "store": sc.Handle,
		"exp": exp.Unix(), "nbf": now.Add(-5 * time.Second).Unix(), "iat": now.Unix(), "jti": ids.New().String(),
	}
	return SessionToken{Token: signJWT(secret, claims), ExpiresAt: exp}, nil
}

// signJWT is a compact HS256 JWT.
func signJWT(secret string, claims map[string]any) string {
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	body, _ := json.Marshal(claims)
	msg := head + "." + enc.EncodeToString(body)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(msg))
	return msg + "." + enc.EncodeToString(m.Sum(nil))
}

// ---------- routes ----------

func (s *Service) installedRoutes(rt *authz.Router) {
	any := authz.Decl{AnyMember: true}
	rt.Get("/installed-apps", any, s.httpInstalledApps)
	rt.Put("/installed-apps/{id}/embeds/{handle}", authz.Decl{Permission: authz.ThemesCustomize}, s.httpSetEmbed)
	rt.Put("/installed-apps/{id}/functions/{handle}", authz.Decl{Permission: authz.AppsManage}, s.httpSetFunction)
	rt.Put("/installed-apps/{id}/checkout-extensions/{handle}", authz.Decl{Permission: authz.AppsManage}, s.httpSetExtension(KindCheckoutUI))
	rt.Put("/installed-apps/{id}/pixels/{handle}", authz.Decl{Permission: authz.AppsManage}, s.httpSetExtension(KindWebPixel))
	rt.Post("/installed-apps/{id}/session-token", authz.Decl{AnyMember: true, NoAudit: true, Why: "issues a short-lived token, changes nothing"},
		s.httpSessionToken)
}

func (s *Service) httpInstalledApps(w http.ResponseWriter, r *http.Request) {
	out, err := s.InstalledApps(r.Context())
	reply(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpSetEmbed(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[EmbedInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.SetEmbed(r.Context(), id, chi.URLParam(r, "handle"), in)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpSessionToken(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.IssueSessionToken(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}
