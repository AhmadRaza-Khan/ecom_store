// Package theme stores each store's themes (specs 18 §2): installs from the
// first-party library, content-addressed files with history, publish,
// duplicate, upload/download and preview links. The package format and
// theme check are in themepkg; rendering is internal/render.
package theme

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/store/storedb"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

var (
	ErrNotFound     = errs.NotFound("theme_not_found", "Theme not found.")
	ErrFileNotFound = errs.NotFound("theme_file_not_found", "File not found.")
	ErrMainTheme    = errs.Conflict("theme_is_live", "The live theme can't be deleted. Publish another theme first.")
	ErrTooMany      = errs.Conflict("theme_limit", "A store can have at most 20 themes. Delete one first.")
	ErrNoLibrary    = errs.NotFound("library_theme_not_found", "Theme not found in the theme library.")
)

// InvalidTheme carries theme-check errors (file + line) to the client.
func InvalidTheme(probs []themepkg.Problem) error {
	fes := make([]errs.FieldError, 0, len(probs))
	for _, p := range probs {
		fes = append(fes, errs.FieldError{Field: p.Path, Code: "theme_check", Message: p.Error()})
	}
	msg := "The theme has errors."
	if len(probs) > 0 {
		msg = "The theme has errors: " + probs[0].Error()
	}
	return errs.Invalid("invalid_theme", msg, fes...)
}

type Service struct {
	tdb    *db.TenantDB
	rc     redis.Cmdable
	events outbox.Emitter
	log    *slog.Logger
	spec   func() any // Liquid reference for the code editor (internal/render)
	// features: which store features are on (specs 39); the editor hides
	// sections, blocks and settings of features that are off.
	features func(ctx context.Context, tx db.TenantTx) (map[string]bool, error)
	license  LicenseCheck // theme store licenses (specs-v2/47)
	apps     func(ctx context.Context, tx db.TenantTx) (*themepkg.AppLayer, error)
}

// SetApps connects installed apps: the editor offers their blocks (specs-v2/43).
func (s *Service) SetApps(fn func(ctx context.Context, tx db.TenantTx) (*themepkg.AppLayer, error)) {
	s.apps = fn
}

// SetFeatures connects store features to the editor.
func (s *Service) SetFeatures(fn func(ctx context.Context, tx db.TenantTx) (map[string]bool, error)) {
	s.features = fn
}

// SetLiquidSpec installs the code editor's Liquid reference (render imports
// this package, so it's passed in).
func (s *Service) SetLiquidSpec(fn func() any) { s.spec = fn }

func NewService(tdb *db.TenantDB, rc redis.Cmdable, jc *jobs.Client, log *slog.Logger) *Service {
	return &Service{tdb: tdb, rc: rc, events: outbox.Emitter{Jobs: jc}, log: log}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

// ---------- views ----------

type Theme struct {
	ID              uuid.UUID `json:"id"`
	Name            string    `json:"name"`
	Role            string    `json:"role"`
	Source          string    `json:"source"`
	LibraryKey      string    `json:"library_key,omitempty"`
	LibraryVersion  string    `json:"library_version,omitempty"`
	LatestVersion   string    `json:"latest_version,omitempty"`
	UpdateAvailable bool      `json:"update_available"`
	Version         int       `json:"version"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type LibraryTheme struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	Author      string `json:"author"`
	Default     bool   `json:"default"`
}

const themeCols = `t.id, t.name, t.role::text, t.source, coalesce(t.library_key, ''), coalesce(t.library_version, ''),
	coalesce((SELECT l.version FROM library_themes l WHERE l.key = t.library_key AND l.latest), ''), t.version, t.created_at, t.updated_at`

func scanTheme(r pgx.Row) (Theme, error) {
	var t Theme
	err := r.Scan(&t.ID, &t.Name, &t.Role, &t.Source, &t.LibraryKey, &t.LibraryVersion, &t.LatestVersion, &t.Version, &t.CreatedAt, &t.UpdatedAt)
	t.UpdateAvailable = t.LibraryKey != "" && t.LatestVersion != "" && t.LatestVersion != t.LibraryVersion
	return t, err
}

func getTheme(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Theme, error) {
	q := `SELECT ` + themeCols + ` FROM themes t WHERE t.id = $1`
	if lock {
		q += " FOR UPDATE OF t"
	}
	t, err := scanTheme(tx.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// List returns the store's themes, live first.
func (s *Service) List(ctx context.Context) ([]Theme, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	out := []Theme{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+themeCols+` FROM themes t ORDER BY t.role = 'main' DESC, t.updated_at DESC`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Theme, error) { return scanTheme(r) })
		return err
	})
	return out, err
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (Theme, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return Theme{}, err
	}
	var t Theme
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		t, err = getTheme(ctx, tx, id, false)
		return err
	})
	return t, err
}

// Library lists the first-party themes merchants can add.
func (s *Service) Library(ctx context.Context) ([]LibraryTheme, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	out := []LibraryTheme{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT key, name, version, coalesce(manifest->>'description', ''), coalesce(manifest->>'author', ''), is_default
			FROM library_themes WHERE latest AND partner_org_id IS NULL ORDER BY is_default DESC, name`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (LibraryTheme, error) {
			var l LibraryTheme
			return l, r.Scan(&l.Key, &l.Name, &l.Version, &l.Description, &l.Author, &l.Default)
		})
		return err
	})
	return out, err
}

// ---------- installing ----------

func (s *Service) count(ctx context.Context, tx db.TenantTx) error {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM themes`).Scan(&n); err != nil {
		return err
	}
	if n >= themepkg.MaxThemes {
		return ErrTooMany
	}
	return nil
}

// install adds a library theme (key "" = the default one) by pointing at
// its files.
func (s *Service) install(ctx context.Context, tx db.TenantTx, key, role string) (uuid.UUID, error) {
	var name, version string
	q := `SELECT key, name, version FROM library_themes WHERE latest AND key = $1`
	args := []any{key}
	if key == "" {
		q, args = `SELECT key, name, version FROM library_themes WHERE latest AND partner_org_id IS NULL ORDER BY is_default DESC, key LIMIT 1`, nil
	}
	if err := tx.QueryRow(ctx, q, args...).Scan(&key, &name, &version); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrNoLibrary
		}
		return uuid.Nil, err
	}
	if err := s.checkLicense(ctx, tx, key, role == "main"); err != nil {
		return uuid.Nil, err
	}
	id := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO themes (store_id, id, name, role, source, library_key, library_version)
		VALUES ($1, $2, $3, $4::theme_role, 'library', $5, $6)`, tx.StoreID(), id, name, role, key, version); err != nil {
		return uuid.Nil, err
	}
	_, err := tx.Exec(ctx, `INSERT INTO theme_files (store_id, theme_id, path, sha, size, library)
		SELECT $1, $2, path, sha, size, true FROM library_theme_files WHERE key = $3 AND version = $4`, tx.StoreID(), id, key, version)
	return id, err
}

// EnsureMain returns the live theme, installing the default library theme
// on stores that have none (stores created before themes existed).
func (s *Service) EnsureMain(ctx context.Context, tx db.TenantTx) (uuid.UUID, int, error) {
	var id uuid.UUID
	var version int
	err := tx.QueryRow(ctx, `SELECT id, version FROM themes WHERE role = 'main'`).Scan(&id, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		if id, err = s.install(ctx, tx, "", "main"); err != nil {
			return uuid.Nil, 0, err
		}
		return id, 1, nil
	}
	return id, version, err
}

// ProvisioningStep installs and publishes the chosen (or default) theme on
// new stores (specs 06 §2 step 9).
func (s *Service) ProvisioningStep() store.Step {
	return store.Step{Name: "theme", Run: func(ctx context.Context, st storedb.Store, p store.ProvisionParams) error {
		return s.tdb.WithStore(ctx, st.ID, func(tx db.TenantTx) error {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM themes WHERE role = 'main')`).Scan(&exists); err != nil || exists {
				return err
			}
			_, err := s.install(ctx, tx, p.ThemeKey, "main")
			if errors.Is(err, ErrNoLibrary) && p.ThemeKey != "" {
				_, err = s.install(ctx, tx, "", "main")
			}
			return err
		})
	}}
}

// AddFromLibrary adds an unpublished copy of a library theme.
func (s *Service) AddFromLibrary(ctx context.Context, key string) (Theme, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return Theme{}, err
	}
	var t Theme
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.count(ctx, tx); err != nil {
			return err
		}
		if key == "" {
			return ErrNoLibrary
		}
		id, err := s.install(ctx, tx, key, "unpublished")
		if err != nil {
			return err
		}
		if t, err = getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.added", ResourceType: "theme", ResourceID: id.String(), Metadata: map[string]any{"library": key}})
	})
	return t, err
}

// ---------- actions ----------

// Publish makes a theme live. Themes with check errors can't go live.
func (s *Service) Publish(ctx context.Context, id uuid.UUID) (Theme, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return Theme{}, err
	}
	var t Theme
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		t, err = s.PublishIn(ctx, tx, id)
		return err
	})
	if err == nil {
		s.purgePages(ctx)
	}
	return t, err
}

// PublishIn makes a theme live in the caller's transaction (scheduled
// publishing and launch events, specs-v2/57). The caller purges cached
// pages after its commit.
func (s *Service) PublishIn(ctx context.Context, tx db.TenantTx, id uuid.UUID) (Theme, error) {
	cur, err := getTheme(ctx, tx, id, true)
	if err != nil {
		return Theme{}, err
	}
	if cur.Role == "main" {
		return cur, nil
	}
	if cur.Role == "development" {
		return Theme{}, ErrDevTheme
	}
	if err := s.checkLicense(ctx, tx, cur.LibraryKey, true); err != nil {
		return Theme{}, err
	}
	files, err := s.files(ctx, tx, id, true)
	if err != nil {
		return Theme{}, err
	}
	if probs := themepkg.Errors(themepkg.Check(files)); len(probs) > 0 {
		return Theme{}, InvalidTheme(probs)
	}
	if _, err := tx.Exec(ctx, `UPDATE themes SET role = 'unpublished' WHERE role = 'main'`); err != nil {
		return Theme{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE themes SET role = 'main' WHERE id = $1`, id); err != nil {
		return Theme{}, err
	}
	t, err := getTheme(ctx, tx, id, false)
	if err != nil {
		return Theme{}, err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "theme.published", ResourceType: "theme", ResourceID: id.String(),
		Metadata: map[string]any{"name": t.Name}}); err != nil {
		return Theme{}, err
	}
	return t, s.events.Emit(ctx, tx, "theme.published", outbox.Resource{Type: "theme", ID: id.String()}, nil)
}

// purgePages drops the store's cached storefront pages as soon as a theme
// change commits, so "View store" shows it at once. The theme event does
// it again on the worker; this one doesn't wait for the worker.
func (s *Service) purgePages(ctx context.Context) {
	if s.rc == nil {
		return
	}
	if err := cache.ForStore(current(ctx).ID).BumpEpoch(ctx, s.rc); err != nil && !errors.Is(err, redis.Nil) {
		s.log.WarnContext(ctx, "page cache purge failed", "error", err)
	}
}

// Duplicate copies a theme (file pointers only).
func (s *Service) Duplicate(ctx context.Context, id uuid.UUID) (Theme, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return Theme{}, err
	}
	var t Theme
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		src, err := getTheme(ctx, tx, id, false)
		if err != nil {
			return err
		}
		if err := s.count(ctx, tx); err != nil {
			return err
		}
		nid := ids.New()
		name := "Copy of " + src.Name
		if utf8.RuneCountInString(name) > 100 {
			name = string([]rune(name)[:100])
		}
		if _, err := tx.Exec(ctx, `INSERT INTO themes (store_id, id, name, role, source, library_key, library_version)
			SELECT store_id, $2, $3, 'unpublished', 'duplicate', library_key, library_version FROM themes WHERE id = $1`, id, nid, name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO theme_files (store_id, theme_id, path, sha, size, library, updated_by)
			SELECT store_id, $2, path, sha, size, library, updated_by FROM theme_files WHERE theme_id = $1`, id, nid); err != nil {
			return err
		}
		if t, err = getTheme(ctx, tx, nid, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.duplicated", ResourceType: "theme", ResourceID: nid.String(),
			Metadata: map[string]any{"from": id}})
	})
	return t, err
}

func (s *Service) Rename(ctx context.Context, id uuid.UUID, name string) (Theme, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return Theme{}, err
	}
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return Theme{}, errs.Invalid("invalid_name", "Enter a name of up to 100 characters.", errs.FieldError{Field: "name", Code: "invalid"})
	}
	var t Theme
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, true); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE themes SET name = $2 WHERE id = $1`, id, name); err != nil {
			return err
		}
		var err error
		if t, err = getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.renamed", ResourceType: "theme", ResourceID: id.String(), Metadata: map[string]any{"name": name}})
	})
	return t, err
}

func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := getTheme(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if t.Role == "main" {
			return ErrMainTheme
		}
		if _, err := tx.Exec(ctx, `DELETE FROM themes WHERE id = $1`, id); err != nil {
			return err
		}
		// Blobs no theme points at any more.
		if _, err := tx.Exec(ctx, `DELETE FROM theme_blobs b WHERE NOT EXISTS (SELECT 1 FROM theme_files f WHERE f.store_id = b.store_id AND f.sha = b.sha AND NOT f.library)
			AND NOT EXISTS (SELECT 1 FROM theme_file_versions v WHERE v.store_id = b.store_id AND v.sha = b.sha AND NOT v.library)`); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.deleted", ResourceType: "theme", ResourceID: id.String(), Metadata: map[string]any{"name": t.Name}})
	})
}

// ---------- files ----------

// files reads a theme's files (binary assets too when all).
func (s *Service) files(ctx context.Context, tx db.TenantTx, id uuid.UUID, all bool) (themepkg.Files, error) {
	q := `SELECT f.path, coalesce(b.data, l.data) FROM theme_files f
		LEFT JOIN theme_blobs b ON NOT f.library AND b.store_id = f.store_id AND b.sha = f.sha
		LEFT JOIN library_blobs l ON f.library AND l.sha = f.sha
		WHERE f.theme_id = $1`
	rows, err := tx.Query(ctx, q, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := themepkg.Files{}
	for rows.Next() {
		var p string
		var b []byte
		if err := rows.Scan(&p, &b); err != nil {
			return nil, err
		}
		if all || !themepkg.IsBinary(p) {
			out[p] = b
		}
	}
	return out, rows.Err()
}

// Snapshot is what the renderer caches per theme version.
type Snapshot struct {
	ID      uuid.UUID
	Version int
	Name    string
	Files   themepkg.Files // text files only
}

// LoadSnapshot reads a theme's text files (renderer cache miss).
func (s *Service) LoadSnapshot(ctx context.Context, tx db.TenantTx, id uuid.UUID) (Snapshot, error) {
	var snap Snapshot
	err := tx.QueryRow(ctx, `SELECT id, version, name FROM themes WHERE id = $1`, id).Scan(&snap.ID, &snap.Version, &snap.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return snap, ErrNotFound
	}
	if err != nil {
		return snap, err
	}
	snap.Files, err = s.files(ctx, tx, id, false)
	return snap, err
}

// Version returns a theme's current version (cache key), or ErrNotFound.
func (s *Service) Version(ctx context.Context, tx db.TenantTx, id uuid.UUID) (int, error) {
	var v int
	err := tx.QueryRow(ctx, `SELECT version FROM themes WHERE id = $1`, id).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return v, err
}

// Asset returns one file's content and sha (served with immutable caching).
func (s *Service) Asset(ctx context.Context, tx db.TenantTx, themeID uuid.UUID, path string) ([]byte, string, error) {
	var b []byte
	var sha string
	err := tx.QueryRow(ctx, `SELECT coalesce(b.data, l.data), f.sha FROM theme_files f
		LEFT JOIN theme_blobs b ON NOT f.library AND b.store_id = f.store_id AND b.sha = f.sha
		LEFT JOIN library_blobs l ON f.library AND l.sha = f.sha
		WHERE f.theme_id = $1 AND f.path = $2`, themeID, path).Scan(&b, &sha)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrFileNotFound
	}
	return b, sha, err
}

// AssetShas maps assets/* paths to content shas (cache-busting ?v= in asset_url).
func (s *Service) AssetShas(ctx context.Context, tx db.TenantTx, themeID uuid.UUID) (map[string]string, error) {
	rows, err := tx.Query(ctx, `SELECT path, sha FROM theme_files WHERE theme_id = $1 AND path LIKE 'assets/%'`, themeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var p, sha string
		if err := rows.Scan(&p, &sha); err != nil {
			return nil, err
		}
		out[p] = sha
	}
	return out, rows.Err()
}

type FileInfo struct {
	Path      string    `json:"path"`
	Size      int       `json:"size"`
	Sha       string    `json:"sha"`
	UpdatedAt time.Time `json:"updated_at"`
	Modified  bool      `json:"modified"` // differs from the library version
}

// Files lists a theme's files (code editor tree).
func (s *Service) Files(ctx context.Context, id uuid.UUID) ([]FileInfo, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	out := []FileInfo{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT path, size, sha, updated_at, NOT library FROM theme_files WHERE theme_id = $1 ORDER BY path`, id)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (FileInfo, error) {
			var f FileInfo
			return f, r.Scan(&f.Path, &f.Size, &f.Sha, &f.UpdatedAt, &f.Modified)
		})
		return err
	})
	return out, err
}

// ReadFile returns one file (text files only through the API).
func (s *Service) ReadFile(ctx context.Context, id uuid.UUID, path string) ([]byte, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	var b []byte
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		var err error
		b, _, err = s.Asset(ctx, tx, id, path)
		return err
	})
	return b, err
}

// WriteFile saves one file after checking it; settings and template JSON
// edited by the customizer go through here too (specs 18 §3).
func (s *Service) WriteFile(ctx context.Context, id uuid.UUID, path string, content []byte) ([]themepkg.Problem, error) {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
		if !strings.HasSuffix(path, ".json") || authz.Require(ctx, authz.ThemesCustomize) != nil {
			return nil, err
		}
	}
	var warnings []themepkg.Problem
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, true); err != nil {
			return err
		}
		files, err := s.files(ctx, tx, id, false)
		if err != nil {
			return err
		}
		files[path] = content
		probs := themepkg.CheckFile(files, path)
		if e := themepkg.Errors(probs); len(e) > 0 {
			return InvalidTheme(e)
		}
		warnings = probs
		return s.put(ctx, tx, id, path, content)
	})
	if err == nil {
		s.purgePages(ctx)
	}
	return warnings, err
}

func (s *Service) put(ctx context.Context, tx db.TenantTx, id uuid.UUID, path string, content []byte) error {
	if err := s.putRaw(ctx, tx, id, path, content); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE themes SET version = version + 1 WHERE id = $1`, id); err != nil {
		return err
	}
	// A theme changed: cached storefront pages go (a cheap epoch bump).
	if err := s.events.Emit(ctx, tx, "theme.updated", outbox.Resource{Type: "theme", ID: id.String()}, nil); err != nil {
		return err
	}
	return audit.Write(ctx, tx, audit.Entry{Action: "theme.file_saved", ResourceType: "theme", ResourceID: id.String(), Metadata: map[string]any{"path": path}})
}

// putRaw stores one file and its history row.
func (s *Service) putRaw(ctx context.Context, tx db.TenantTx, id uuid.UUID, path string, content []byte) error {
	sha := themepkg.Sha(content)
	// Unchanged from the library: keep pointing at the shared blob.
	var lib bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM library_blobs WHERE sha = $1)`, sha).Scan(&lib); err != nil {
		return err
	}
	if !lib {
		if _, err := tx.Exec(ctx, `INSERT INTO theme_blobs (store_id, sha, size, data) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
			tx.StoreID(), sha, len(content), content); err != nil {
			return err
		}
	}
	// A file's first change keeps what it replaces (as installed) as its
	// oldest version, so "Older versions" can always take it back.
	if _, err := tx.Exec(ctx, `INSERT INTO theme_file_versions (store_id, id, theme_id, path, sha, library, author, created_at)
		SELECT f.store_id, $3, f.theme_id, f.path, f.sha, f.library, f.updated_by, f.updated_at FROM theme_files f
		WHERE f.theme_id = $1 AND f.path = $2 AND f.sha <> $4
		  AND NOT EXISTS (SELECT 1 FROM theme_file_versions v WHERE v.theme_id = $1 AND v.path = $2)`, id, path, ids.New(), sha); err != nil {
		return err
	}
	author := audit.ActorFrom(ctx).Name
	if _, err := tx.Exec(ctx, `INSERT INTO theme_files (store_id, theme_id, path, sha, size, library, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now())
		ON CONFLICT (store_id, theme_id, path) DO UPDATE SET sha = excluded.sha, size = excluded.size, library = excluded.library,
		  updated_by = excluded.updated_by, updated_at = now(), problems = '[]'`, tx.StoreID(), id, path, sha, len(content), lib, author); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO theme_file_versions (store_id, id, theme_id, path, sha, library, author) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		tx.StoreID(), ids.New(), id, path, sha, lib, author); err != nil {
		return err
	}
	return nil
}

// ---------- upload / download ----------

// Upload adds an unpublished theme from a .zip.
func (s *Service) Upload(ctx context.Context, data []byte) (Theme, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return Theme{}, err
	}
	files, probs, err := themepkg.ReadZip(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return Theme{}, errs.Invalid("invalid_theme", err.Error())
	}
	probs = append(probs, themepkg.Check(files)...)
	if e := themepkg.Errors(probs); len(e) > 0 {
		return Theme{}, InvalidTheme(e)
	}
	name := "Uploaded theme"
	var m themepkg.Manifest
	if json.Unmarshal(files["theme.json"], &m) == nil && strings.TrimSpace(m.Name) != "" {
		name = strings.TrimSpace(m.Name)
	}
	return s.create(ctx, name, "upload", "theme.uploaded", files)
}

// Import makes an unpublished theme from files read elsewhere (a GitHub
// branch, specs-v2/47), checked like an upload.
func (s *Service) Import(ctx context.Context, name string, files themepkg.Files) (Theme, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return Theme{}, err
	}
	if e := themepkg.Errors(themepkg.Check(files)); len(e) > 0 {
		return Theme{}, InvalidTheme(e)
	}
	return s.create(ctx, name, "github", "theme.imported", files)
}

func (s *Service) create(ctx context.Context, name, source, action string, files themepkg.Files) (Theme, error) {
	if name = strings.TrimSpace(name); name == "" {
		name = "Theme"
	}
	if utf8.RuneCountInString(name) > 100 {
		name = string([]rune(name)[:100])
	}
	var t Theme
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.count(ctx, tx); err != nil {
			return err
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO themes (store_id, id, name, role, source) VALUES ($1, $2, $3, 'unpublished', $4)`,
			tx.StoreID(), id, name, source); err != nil {
			return err
		}
		for _, p := range files.Paths() {
			if err := s.putRaw(ctx, tx, id, p, files[p]); err != nil {
				return err
			}
		}
		var err error
		if t, err = getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "theme", ResourceID: id.String(),
			Metadata: map[string]any{"name": name, "files": len(files)}})
	})
	return t, err
}

// FileShas is a theme's files (path → sha256) and its version, for sync
// tools to see what changed without reading content.
func (s *Service) FileShas(ctx context.Context, id uuid.UUID) (map[string]string, Theme, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, Theme{}, err
	}
	out := map[string]string{}
	var t Theme
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if t, err = getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT path, sha FROM theme_files WHERE theme_id = $1`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p, sha string
			if err := rows.Scan(&p, &sha); err != nil {
				return err
			}
			out[p] = sha
		}
		return rows.Err()
	})
	return out, t, err
}

// AllFiles is every file of a theme with its content.
func (s *Service) AllFiles(ctx context.Context, id uuid.UUID) (themepkg.Files, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	var out themepkg.Files
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		var err error
		out, err = s.files(ctx, tx, id, true)
		return err
	})
	return out, err
}

// Download packs a theme as a .zip.
func (s *Service) Download(ctx context.Context, id uuid.UUID) (string, []byte, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return "", nil, err
	}
	var name string
	var buf bytes.Buffer
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := getTheme(ctx, tx, id, false)
		if err != nil {
			return err
		}
		name = t.Name
		files, err := s.files(ctx, tx, id, true)
		if err != nil {
			return err
		}
		return themepkg.WriteZip(&buf, files)
	})
	return name, buf.Bytes(), err
}

// ---------- preview ----------

// Preview is a link staff use to see an unpublished theme (or the store
// behind its password) on the storefront.
type Preview struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

const previewTTL = 24 * time.Hour

// CreatePreview issues a preview token kept in Valkey (the storefront reads it).
func (s *Service) CreatePreview(ctx context.Context, id uuid.UUID, storefrontURL string) (Preview, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return Preview{}, err
	}
	if err := s.inStore(ctx, func(tx db.TenantTx) error { _, err := getTheme(ctx, tx, id, false); return err }); err != nil {
		return Preview{}, err
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return Preview{}, err
	}
	token := hex.EncodeToString(b)
	key := cache.ForStore(current(ctx).ID).Key("theme_preview", token)
	if err := s.rc.Set(ctx, key, id.String(), previewTTL).Err(); err != nil {
		return Preview{}, err
	}
	return Preview{URL: strings.TrimRight(storefrontURL, "/") + "/?preview_theme=" + token, ExpiresAt: time.Now().Add(previewTTL)}, nil
}

// LivePreview is a preview link for the live theme: staff see their store
// even while it's behind its password (Sooquna's "View your online store").
func (s *Service) LivePreview(ctx context.Context, storefrontURL string) (Preview, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return Preview{}, err
	}
	var id uuid.UUID
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		id, _, err = s.EnsureMain(ctx, tx)
		return err
	}); err != nil {
		return Preview{}, err
	}
	return s.CreatePreview(ctx, id, storefrontURL)
}

// ResolvePreview returns the theme a preview token shows.
func (s *Service) ResolvePreview(ctx context.Context, storeID uuid.UUID, token string) (uuid.UUID, bool) {
	if len(token) != 48 {
		return uuid.Nil, false
	}
	v, err := s.rc.Get(ctx, cache.ForStore(storeID).Key("theme_preview", token)).Result()
	if err != nil {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(v)
	return id, err == nil
}

// IsCustomized reports whether the live theme has been changed since it was
// installed (any file edit, editor or code, bumps its version): the setup
// guide's "Customize your storefront" (specs 06 §4).
func (s *Service) IsCustomized(ctx context.Context, storeID uuid.UUID) (bool, error) {
	var ok bool
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM themes WHERE role = 'main' AND version > 1)`).Scan(&ok)
	})
	return ok, err
}
