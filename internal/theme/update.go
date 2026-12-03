package theme

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// ---------- licenses (specs-v2/47 §3) ----------

// LicenseCheck says whether the store may install (publish false) or
// publish a library theme: paid theme store themes need a license. Set by
// the theme store.
type LicenseCheck func(ctx context.Context, tx db.TenantTx, key string, publish bool) error

func (s *Service) SetLicenseCheck(fn LicenseCheck) { s.license = fn }

func (s *Service) checkLicense(ctx context.Context, tx db.TenantTx, key string, publish bool) error {
	if s.license == nil || key == "" {
		return nil
	}
	return s.license(ctx, tx, key, publish)
}

// ---------- updates (specs 18 §9) ----------

// VersionNote is one newer version of a library theme.
type VersionNote struct {
	Version   string    `json:"version"`
	Changelog string    `json:"changelog"`
	CreatedAt time.Time `json:"created_at"`
}

// UpdateInfo: what updating a theme brings.
type UpdateInfo struct {
	From     string        `json:"from"`
	To       string        `json:"to"`
	Versions []VersionNote `json:"versions"` // newest first
}

// UpdateConflict: a file the merchant changed that the new version changed too.
type UpdateConflict struct {
	Path   string `json:"path"`
	Reason string `json:"reason"` // code_replaced | kept_yours
}

type UpdateResult struct {
	Theme     Theme            `json:"theme"`
	Conflicts []UpdateConflict `json:"conflicts"`
}

var ErrNoUpdate = errs.Conflict("no_update", "This theme is on its latest version.")

// published versions of a library theme: not partner versions still in review.
const publishedVersions = `NOT EXISTS (SELECT 1 FROM theme_store_versions v JOIN theme_store_listings l ON l.id = v.listing_id
	WHERE l.theme_key = lt.key AND v.version = lt.version AND v.status <> 'approved')`

func (s *Service) updateInfo(ctx context.Context, tx db.TenantTx, t Theme) (UpdateInfo, error) {
	if !t.UpdateAvailable {
		return UpdateInfo{}, ErrNoUpdate
	}
	info := UpdateInfo{From: t.LibraryVersion, To: t.LatestVersion, Versions: []VersionNote{}}
	rows, err := tx.Query(ctx, `SELECT lt.version, coalesce(nullif(lt.changelog, ''), lt.manifest->>'changelog', ''), lt.created_at FROM library_themes lt
		WHERE lt.key = $1 AND `+publishedVersions+`
		  AND lt.created_at > coalesce((SELECT created_at FROM library_themes WHERE key = $1 AND version = $2), '-infinity')
		  AND lt.created_at <= (SELECT created_at FROM library_themes WHERE key = $1 AND latest)
		ORDER BY lt.created_at DESC LIMIT 50`, t.LibraryKey, t.LibraryVersion)
	if err != nil {
		return info, err
	}
	info.Versions, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (VersionNote, error) {
		var v VersionNote
		return v, r.Scan(&v.Version, &v.Changelog, &v.CreatedAt)
	})
	return info, err
}

// UpdateInfo lists the versions an update brings, with their changelogs.
func (s *Service) UpdateInfo(ctx context.Context, id uuid.UUID) (UpdateInfo, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return UpdateInfo{}, err
	}
	var info UpdateInfo
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := getTheme(ctx, tx, id, false)
		if err != nil {
			return err
		}
		info, err = s.updateInfo(ctx, tx, t)
		return err
	})
	return info, err
}

type mergeFile struct {
	sha       string
	size      int
	library   bool
	updatedBy string
}

func libraryFiles(ctx context.Context, tx db.TenantTx, key, version string) (map[string]mergeFile, error) {
	rows, err := tx.Query(ctx, `SELECT path, sha, size FROM library_theme_files WHERE key = $1 AND version = $2`, key, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]mergeFile{}
	for rows.Next() {
		var p string
		var f mergeFile
		if err := rows.Scan(&p, &f.sha, &f.size); err != nil {
			return nil, err
		}
		f.library = true
		out[p] = f
	}
	return out, rows.Err()
}

// keepsYours: files that hold the merchant's customizations (settings,
// template and section group JSON), which an update never takes away.
func keepsYours(p string) bool {
	return p == "config/settings_data.json" || (strings.HasPrefix(p, "templates/") || strings.HasPrefix(p, "sections/")) && strings.HasSuffix(p, ".json")
}

var versionSuffix = regexp.MustCompile(`\s*\([0-9]+\.[0-9]+\.[0-9]+\)$`)

// Update makes an updated copy of a library theme (first-party or from the
// theme store), unpublished, for the merchant to check and publish: a 3-way
// merge of the version it was installed from, the newest version and the
// store's changes. Files the merchant never touched take the new version;
// the merchant's changes are kept where the new version didn't change the
// file; where both changed, settings and template JSON keep the merchant's
// and code takes the new version (listed as a conflict: the original theme
// still has the merchant's code).
func (s *Service) Update(ctx context.Context, id uuid.UUID) (UpdateResult, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return UpdateResult{}, err
	}
	res := UpdateResult{Conflicts: []UpdateConflict{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := getTheme(ctx, tx, id, false)
		if err != nil {
			return err
		}
		if cur.Role == "development" {
			return ErrDevTheme
		}
		if _, err := s.updateInfo(ctx, tx, cur); err != nil {
			return err
		}
		if err := s.checkLicense(ctx, tx, cur.LibraryKey, false); err != nil {
			return err
		}
		if err := s.count(ctx, tx); err != nil {
			return err
		}
		base, err := libraryFiles(ctx, tx, cur.LibraryKey, cur.LibraryVersion)
		if err != nil {
			return err
		}
		next, err := libraryFiles(ctx, tx, cur.LibraryKey, cur.LatestVersion)
		if err != nil {
			return err
		}
		mine := map[string]mergeFile{}
		rows, err := tx.Query(ctx, `SELECT path, sha, size, library, updated_by FROM theme_files WHERE theme_id = $1`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var p string
			var f mergeFile
			if err := rows.Scan(&p, &f.sha, &f.size, &f.library, &f.updatedBy); err != nil {
				rows.Close()
				return err
			}
			mine[p] = f
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		paths := map[string]bool{}
		for _, m := range []map[string]mergeFile{base, next, mine} {
			for p := range m {
				paths[p] = true
			}
		}
		out := map[string]mergeFile{}
		for p := range paths {
			b, inBase := base[p]
			n, inNext := next[p]
			m, inMine := mine[p]
			mineChanged := inMine != inBase || inMine && m.sha != b.sha
			nextChanged := inNext != inBase || inNext && n.sha != b.sha
			takeNext := func() {
				if inNext {
					out[p] = n
				}
			}
			keepMine := func() {
				if inMine {
					out[p] = m
				}
			}
			switch {
			case !mineChanged:
				takeNext()
			case !nextChanged:
				keepMine()
			case inMine && inNext && m.sha == n.sha:
				takeNext()
			case keepsYours(p) && inMine:
				keepMine()
				res.Conflicts = append(res.Conflicts, UpdateConflict{Path: p, Reason: "kept_yours"})
			case !inNext:
				keepMine() // removed from the theme, but edited here: harmless to keep
				res.Conflicts = append(res.Conflicts, UpdateConflict{Path: p, Reason: "kept_yours"})
			default:
				takeNext()
				res.Conflicts = append(res.Conflicts, UpdateConflict{Path: p, Reason: "code_replaced"})
			}
		}
		sort.Slice(res.Conflicts, func(i, j int) bool { return res.Conflicts[i].Path < res.Conflicts[j].Path })

		nid := ids.New()
		name := versionSuffix.ReplaceAllString(cur.Name, "") + " (" + cur.LatestVersion + ")"
		if utf8.RuneCountInString(name) > 100 {
			name = string([]rune(name)[:100])
		}
		if _, err := tx.Exec(ctx, `INSERT INTO themes (store_id, id, name, role, source, library_key, library_version)
			VALUES ($1, $2, $3, 'unpublished', 'library', $4, $5)`, tx.StoreID(), nid, name, cur.LibraryKey, cur.LatestVersion); err != nil {
			return err
		}
		ps, shas, sizes, libs, by := make([]string, 0, len(out)), make([]string, 0, len(out)), make([]int32, 0, len(out)), make([]bool, 0, len(out)), make([]string, 0, len(out))
		for p, f := range out {
			ps, shas, sizes, libs, by = append(ps, p), append(shas, f.sha), append(sizes, int32(f.size)), append(libs, f.library), append(by, f.updatedBy) //nolint:gosec // theme files are under 20 MB
		}
		if _, err := tx.Exec(ctx, `INSERT INTO theme_files (store_id, theme_id, path, sha, size, library, updated_by)
			SELECT $1, $2, p, s, z, l, b FROM unnest($3::text[], $4::text[], $5::int[], $6::bool[], $7::text[]) AS x(p, s, z, l, b)`,
			tx.StoreID(), nid, ps, shas, sizes, libs, by); err != nil {
			return err
		}
		if res.Theme, err = getTheme(ctx, tx, nid, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.update_copied", ResourceType: "theme", ResourceID: nid.String(),
			Metadata: map[string]any{"from": id, "library": cur.LibraryKey, "from_version": cur.LibraryVersion, "to_version": cur.LatestVersion,
				"conflicts": len(res.Conflicts)}})
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return res, ErrNotFound
	}
	return res, err
}
