package apps

// App versions and releases (specs-v2/43, pass 2). A partner uploads a
// version (dashboard or `sooquna app deploy`), the automated checks run,
// and a release makes it the app's current version: stores that installed
// the app move to it, unless it asks for access they didn't approve — those
// keep the version they run and see an update to approve.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

var (
	errVersionNotFound = errs.NotFound("app_version_not_found", "No such app version.")
	errAppDisabled     = errs.Forbidden("app_disabled", "Sooquna has switched this app off.")
)

// AppVersion is a version of a partner app.
type AppVersion struct {
	ID         uuid.UUID   `json:"id"`
	AppID      uuid.UUID   `json:"app_id"`
	Version    string      `json:"version"`
	Message    string      `json:"message"`
	Manifest   Manifest    `json:"manifest"`
	Checks     []Check     `json:"checks"`
	Status     string      `json:"status"` // draft | released
	Current    bool        `json:"current"`
	FileCount  int         `json:"file_count"`
	SizeBytes  int64       `json:"size_bytes"`
	Extensions []Extension `json:"extensions"`
	CreatedAt  time.Time   `json:"created_at"`
	ReleasedAt *time.Time  `json:"released_at,omitempty"`
	// Stores running it, and those waiting to approve it.
	Stores  int `json:"stores"`
	Pending int `json:"pending"`
}

const versionCols = `v.id, v.partner_app_id, v.version, v.message, v.manifest, v.checks, v.status, v.id IS NOT DISTINCT FROM p.current_version_id, v.file_count, v.size_bytes,
	v.created_at, v.released_at`

func scanVersion(r pgx.Row) (AppVersion, error) {
	var v AppVersion
	var manifest, checks []byte
	err := r.Scan(&v.ID, &v.AppID, &v.Version, &v.Message, &manifest, &checks, &v.Status, &v.Current, &v.FileCount, &v.SizeBytes, &v.CreatedAt, &v.ReleasedAt)
	if err != nil {
		return v, err
	}
	_ = json.Unmarshal(manifest, &v.Manifest)
	_ = json.Unmarshal(checks, &v.Checks)
	if v.Checks == nil {
		v.Checks = []Check{}
	}
	return v, nil
}

func (s *Service) extensions(ctx context.Context, versionID uuid.UUID) ([]Extension, error) {
	rows, err := s.platform.Query(ctx, `SELECT kind, handle, name, target, config FROM app_extensions WHERE version_id = $1 ORDER BY kind, handle`, versionID)
	if err != nil {
		return nil, err
	}
	out := []Extension{}
	for rows.Next() {
		var e Extension
		var cfg []byte
		if err := rows.Scan(&e.Kind, &e.Handle, &e.Name, &e.Target, &cfg); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal(cfg, &e.Config)
		out = append(out, e)
	}
	rows.Close()
	return out, rows.Err()
}

// semverCmp compares a and b (1.2.3): -1, 0 or 1.
func semverCmp(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// AppVersions lists a partner app's versions, newest first.
func (s *Service) AppVersions(ctx context.Context, userID, orgID, appID uuid.UUID) ([]AppVersion, error) {
	if err := s.requireOrg(ctx, userID, orgID); err != nil {
		return nil, err
	}
	if _, err := s.partnerApp(ctx, orgID, appID); err != nil {
		return nil, err
	}
	rows, err := s.platform.Query(ctx, `SELECT `+versionCols+`,
		(SELECT count(*) FROM apps a WHERE a.partner_app_id = p.id AND a.status = 'active' AND a.app_version_id = v.id),
		(SELECT count(*) FROM apps a WHERE a.partner_app_id = p.id AND a.status = 'active' AND a.pending_version_id = v.id)
		FROM app_versions v JOIN partner_apps p ON p.id = v.partner_app_id WHERE v.partner_app_id = $1`, appID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (AppVersion, error) {
		var v AppVersion
		var manifest, checks []byte
		err := r.Scan(&v.ID, &v.AppID, &v.Version, &v.Message, &manifest, &checks, &v.Status, &v.Current, &v.FileCount, &v.SizeBytes, &v.CreatedAt,
			&v.ReleasedAt, &v.Stores, &v.Pending)
		_ = json.Unmarshal(manifest, &v.Manifest)
		_ = json.Unmarshal(checks, &v.Checks)
		return v, err
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b AppVersion) int { return semverCmp(b.Version, a.Version) })
	for i := range out {
		if out[i].Extensions, err = s.extensions(ctx, out[i].ID); err != nil {
			return nil, err
		}
		if out[i].Checks == nil {
			out[i].Checks = []Check{}
		}
	}
	if out == nil {
		out = []AppVersion{}
	}
	return out, nil
}

func (s *Service) appVersion(ctx context.Context, appID, versionID uuid.UUID) (AppVersion, error) {
	v, err := scanVersion(s.platform.QueryRow(ctx, `SELECT `+versionCols+` FROM app_versions v JOIN partner_apps p ON p.id = v.partner_app_id
		WHERE v.id = $1 AND v.partner_app_id = $2`, versionID, appID))
	if errors.Is(err, pgx.ErrNoRows) {
		return v, errVersionNotFound
	}
	if err != nil {
		return v, err
	}
	v.Extensions, err = s.extensions(ctx, v.ID)
	return v, err
}

// SubmitVersion uploads a version (a zip, see bundle.go). Failed checks are
// returned as field errors (checks.<key>) and nothing is kept. With release
// it is released at once.
func (s *Service) SubmitVersion(ctx context.Context, userID, orgID, appID uuid.UUID, raw []byte, message string, release bool) (AppVersion, error) {
	if err := s.requireOrg(ctx, userID, orgID, partnerBuildRoles...); err != nil {
		return AppVersion{}, err
	}
	p, err := s.partnerApp(ctx, orgID, appID)
	if err != nil {
		return AppVersion{}, err
	}
	if len(message) > 2000 {
		return AppVersion{}, fieldErr("message", "too_long", "Keep the message under 2,000 characters.")
	}
	b, err := ReadBundle(raw)
	if err != nil {
		return AppVersion{}, errs.Invalid("invalid_bundle", err.Error())
	}
	s.checkFunctions(ctx, &b)
	m := b.Manifest
	if m.Handle != "" && m.Handle != p.Handle {
		b.Checks = append(b.Checks, Check{Key: "handle", Status: "fail", Detail: "handle is " + m.Handle + " but this app's is " + p.Handle + "."})
	}
	if Failed(b.Checks) {
		var fes []errs.FieldError
		for _, c := range b.Checks {
			if c.Status == "fail" {
				fes = append(fes, errs.FieldError{Field: "checks." + c.Key, Code: "failed", Message: c.Detail})
			}
		}
		return AppVersion{}, errs.Invalid("checks_failed", "The version didn't pass the automated checks.", fes...)
	}
	versions, err := s.allVersions(ctx, appID)
	if err != nil {
		return AppVersion{}, err
	}
	for _, v := range versions {
		if semverCmp(m.Version, v) <= 0 {
			return AppVersion{}, fieldErr("version", "not_newer", "Version "+m.Version+" isn't newer than "+v+": raise version in sooquna.app.toml.")
		}
	}
	id := ids.New()
	manifest, _ := json.Marshal(m)
	checks, _ := json.Marshal(b.Checks)
	err = pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO app_versions (id, partner_app_id, version, message, manifest, checks, file_count, size_bytes, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, id, appID, m.Version, strings.TrimSpace(message), manifest, checks, len(b.Files), b.Size, userID); err != nil {
			return err
		}
		for p, data := range b.Files {
			if _, err := tx.Exec(ctx, `INSERT INTO app_version_files (version_id, path, content, sha256) VALUES ($1, $2, $3, $4)`, id, p, data, sha(data)); err != nil {
				return err
			}
		}
		for _, e := range b.Extensions {
			cfg, _ := json.Marshal(e.Config)
			if e.Config == nil {
				cfg = []byte("{}")
			}
			if _, err := tx.Exec(ctx, `INSERT INTO app_extensions (id, version_id, kind, handle, name, target, config) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				ids.New(), id, e.Kind, e.Handle, e.Name, e.Target, cfg); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return AppVersion{}, err
	}
	if err := s.platformAudit(ctx, "partner_app.version_created", userID, orgID, appID, map[string]any{"version": m.Version}); err != nil {
		return AppVersion{}, err
	}
	if release {
		return s.ReleaseVersion(ctx, userID, orgID, appID, id)
	}
	return s.appVersion(ctx, appID, id)
}

func (s *Service) allVersions(ctx context.Context, appID uuid.UUID) ([]string, error) {
	rows, err := s.platform.Query(ctx, `SELECT version FROM app_versions WHERE partner_app_id = $1`, appID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ReleaseVersion makes a version the app's current one: the app's settings
// follow its manifest, and stores move to it (UpgradeArgs).
func (s *Service) ReleaseVersion(ctx context.Context, userID, orgID, appID, versionID uuid.UUID) (AppVersion, error) {
	if err := s.requireOrg(ctx, userID, orgID, partnerBuildRoles...); err != nil {
		return AppVersion{}, err
	}
	p, err := s.partnerApp(ctx, orgID, appID)
	if err != nil {
		return AppVersion{}, err
	}
	if p.Disabled {
		return AppVersion{}, errAppDisabled
	}
	v, err := s.appVersion(ctx, appID, versionID)
	if err != nil {
		return v, err
	}
	if v.Current {
		return v, errs.Conflict("already_current", "This version is already released.")
	}
	if p.CurrentVersion != "" && semverCmp(v.Version, p.CurrentVersion) <= 0 {
		return v, errs.Conflict("not_newer", "Release a version newer than "+p.CurrentVersion+".")
	}
	// A public app's release that asks for more access is reviewed first
	// (specs-v2/43 §6): SubmitListing with the version, released on approval.
	if reviewed, public, err := s.reviewedScopes(ctx, appID); err != nil {
		return v, err
	} else if public && !covers(reviewed, v.Manifest.Scopes) {
		return v, errScopeReview
	}
	if err := s.release(ctx, appID, v); err != nil {
		return v, err
	}
	if err := s.platformAudit(ctx, "partner_app.version_released", userID, orgID, appID, map[string]any{"version": v.Version}); err != nil {
		return v, err
	}
	return s.appVersion(ctx, appID, versionID)
}

// release makes v the version stores run (they move to it in the
// background; more access waits for each merchant).
func (s *Service) release(ctx context.Context, appID uuid.UUID, v AppVersion) error {
	versionID := v.ID
	var off bool
	if err := s.platform.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM app_versions WHERE id = $1`, versionID).Scan(&off); err != nil {
		return err
	}
	if off {
		return errs.Conflict("version_disabled", "Sooquna switched this version off.")
	}
	m := v.Manifest
	return pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE app_versions SET status = 'released', released_at = now() WHERE id = $1`, versionID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE partner_apps SET current_version_id = $2, name = $3, app_url = $4, redirect_urls = $5, scopes = $6,
			api_version = $7, version = version + 1 WHERE id = $1`, appID, versionID, m.Name, m.AppURL, m.RedirectURLs, m.Scopes, m.APIVersion); err != nil {
			return err
		}
		_, err := s.jobs.InsertTx(ctx, tx, UpgradeArgs{PartnerAppID: appID, VersionID: versionID}, nil)
		return err
	})
}

// covers reports whether the approved scopes include every wanted one
// (write_x includes read_x).
func covers(approved, wanted []string) bool {
	for _, w := range wanted {
		if slices.Contains(approved, w) {
			continue
		}
		if r, ok := strings.CutPrefix(w, "read_"); ok && slices.Contains(approved, "write_"+r) {
			continue
		}
		return false
	}
	return true
}

// UpgradeArgs moves a partner app's installs to a released version.
type UpgradeArgs struct {
	PartnerAppID uuid.UUID `json:"partner_app_id"`
	VersionID    uuid.UUID `json:"version_id"`
}

func (UpgradeArgs) Kind() string { return "apps.upgrade" }
func (UpgradeArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

type UpgradeWorker struct {
	river.WorkerDefaults[UpgradeArgs]
	Apps *Service
}

func (w *UpgradeWorker) Work(ctx context.Context, j *river.Job[UpgradeArgs]) error {
	return w.Apps.upgrade(ctx, j.Args.PartnerAppID, j.Args.VersionID)
}

func (s *Service) upgrade(ctx context.Context, appID, versionID uuid.UUID) error {
	var current uuid.UUID
	if err := s.platform.QueryRow(ctx, `SELECT coalesce(current_version_id, '00000000-0000-0000-0000-000000000000') FROM partner_apps WHERE id = $1`,
		appID).Scan(&current); err != nil {
		return err
	}
	if current != versionID {
		return nil // a newer release took over
	}
	var m Manifest
	var raw []byte
	if err := s.platform.QueryRow(ctx, `SELECT manifest FROM app_versions WHERE id = $1`, versionID).Scan(&raw); err != nil {
		return err
	}
	_ = json.Unmarshal(raw, &m)
	// The platform pool reads across stores; each store changes in its own tx.
	rows, err := s.platform.Query(ctx, `SELECT store_id FROM apps WHERE partner_app_id = $1 AND status = 'active'
		AND app_version_id IS DISTINCT FROM $2 AND pending_version_id IS DISTINCT FROM $2`, appID, versionID)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, storeID := range stores {
		sctx, err := s.forStore(ctx, storeID)
		if err != nil {
			s.log.WarnContext(ctx, "app upgrade: store", "store_id", storeID, "error", err)
			continue
		}
		sctx = audit.WithActor(sctx, audit.Actor{Type: "system", Name: "app release"})
		err = s.tdb.WithStore(sctx, storeID, func(tx db.TenantTx) error {
			var appRow uuid.UUID
			var scopes []string
			err := tx.QueryRow(sctx, `SELECT id, scopes FROM apps WHERE partner_app_id = $1 AND status = 'active' FOR UPDATE`, appID).Scan(&appRow, &scopes)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if !covers(scopes, m.Scopes) {
				_, err := tx.Exec(sctx, `UPDATE apps SET pending_version_id = $2, version = version + 1 WHERE id = $1`, appRow, versionID)
				if err == nil {
					err = audit.Write(sctx, tx, audit.Entry{Action: "app.update_needs_approval", ResourceType: "app", ResourceID: appRow.String(),
						Metadata: map[string]any{"version": m.Version, "scopes": m.Scopes}})
				}
				return err
			}
			return s.setVersion(sctx, tx, appRow, versionID, m)
		})
		if err != nil {
			s.log.WarnContext(ctx, "app upgrade", "store_id", storeID, "app", appID, "error", err)
			continue
		}
		s.bumpStorefront(ctx, storeID)
	}
	return nil
}

// setVersion runs a version in a store: its name, its manifest webhooks.
func (s *Service) setVersion(ctx context.Context, tx db.TenantTx, appRow, versionID uuid.UUID, m Manifest) error {
	if _, err := tx.Exec(ctx, `UPDATE apps SET app_version_id = $2, pending_version_id = NULL, name = $3, api_version = $4, version = version + 1
		WHERE id = $1`, appRow, versionID, m.Name, m.APIVersion); err != nil {
		return err
	}
	if err := s.syncManifestWebhooks(ctx, tx, appRow, m); err != nil {
		return err
	}
	return audit.Write(ctx, tx, audit.Entry{Action: "app.version_changed", ResourceType: "app", ResourceID: appRow.String(),
		Metadata: map[string]any{"version": m.Version}})
}

// syncManifestWebhooks makes the app's manifest subscriptions match m
// (subscriptions the app made through the API stay).
func (s *Service) syncManifestWebhooks(ctx context.Context, tx db.TenantTx, appRow uuid.UUID, m Manifest) error {
	type key struct{ topic, uri string }
	want := map[key]bool{}
	for _, sub := range m.Webhooks.Subscriptions {
		for _, t := range sub.Topics {
			want[key{t, sub.URI}] = true
		}
	}
	rows, err := tx.Query(ctx, `SELECT id, topic, endpoint FROM webhook_subscriptions WHERE app_id = $1 AND source = 'manifest'`, appRow)
	if err != nil {
		return err
	}
	have := map[key]uuid.UUID{}
	for rows.Next() {
		var id uuid.UUID
		var k key
		if err := rows.Scan(&id, &k.topic, &k.uri); err != nil {
			rows.Close()
			return err
		}
		have[k] = id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for k, id := range have {
		if !want[k] {
			if _, err := tx.Exec(ctx, `DELETE FROM webhook_subscriptions WHERE id = $1`, id); err != nil {
				return err
			}
		}
	}
	version := m.Webhooks.APIVersion
	if version == "" {
		version = m.APIVersion
	}
	for k := range want {
		if _, ok := have[k]; ok {
			if _, err := tx.Exec(ctx, `UPDATE webhook_subscriptions SET api_version = $2, status = 'active', disabled_at = NULL WHERE id = $1`,
				have[k], version); err != nil {
				return err
			}
			continue
		}
		// One the app made itself for the same topic and address is kept as is.
		if _, err := tx.Exec(ctx, `INSERT INTO webhook_subscriptions (store_id, id, app_id, topic, endpoint, api_version, source)
			VALUES ($1, $2, $3, $4, $5, $6, 'manifest') ON CONFLICT DO NOTHING`, tx.StoreID(), ids.New(), appRow, k.topic, k.uri, version); err != nil {
			return err
		}
	}
	return nil
}

// installedManifest is the manifest of the version a store runs (nil for
// custom apps and partner apps released before versions).
func (s *Service) installedManifest(ctx context.Context, versionID *uuid.UUID) (*Manifest, error) {
	if versionID == nil {
		return nil, nil
	}
	var raw []byte
	err := s.platform.QueryRow(ctx, `SELECT manifest FROM app_versions WHERE id = $1`, *versionID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m Manifest
	return &m, json.Unmarshal(raw, &m)
}
