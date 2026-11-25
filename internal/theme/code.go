package theme

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// The theme code editor (specs 19): saving with conflict detection, file
// history, rename/delete with a references check, live checks, restore
// points and asset uploads. Every change goes through putRaw/removeRaw so
// history, the theme version (render cache) and the audit log stay in step.

var (
	ErrFileExists   = errs.Conflict("theme_file_exists", "A file with this name already exists.")
	ErrRequiredFile = errs.Conflict("theme_file_required", "Every theme needs this file, so it can't be renamed or deleted.")
	ErrSnapshot     = errs.NotFound("theme_snapshot_not_found", "Restore point not found.")
	ErrVersion      = errs.NotFound("theme_file_version_not_found", "Version not found.")
	ErrDevTheme     = errs.Conflict("theme_is_development", "Development themes can't be published. Duplicate it first.")
	ErrAssetType    = errs.Invalid("theme_asset_type", "This file type can't be uploaded to assets.")
)

// required files can't be renamed or deleted (themepkg.Check needs them).
func required(p string) bool {
	return p == "layout/theme.liquid" || p == "config/settings_schema.json" || p == "templates/index.json" || p == "templates/index.liquid"
}

// ConflictError: the file changed since the editor loaded it (base_sha).
// The client gets the saved content to merge against.
type ConflictError struct {
	Path    string
	Sha     string // "" when the file was deleted
	Content string
	Author  string
	At      time.Time
}

func (e *ConflictError) Error() string { return "theme file changed: " + e.Path }

// File is one file as the editor opens it.
type File struct {
	Path      string             `json:"path"`
	Content   string             `json:"content"`
	Sha       string             `json:"sha"`
	UpdatedAt time.Time          `json:"updated_at"`
	UpdatedBy string             `json:"updated_by"`
	Problems  []themepkg.Problem `json:"problems"`
}

// OpenFile returns a text file with its sha (the base for the next save).
func (s *Service) OpenFile(ctx context.Context, id uuid.UUID, p string) (File, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return File{}, err
	}
	f := File{Path: p}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		var b, probs []byte
		err := tx.QueryRow(ctx, `SELECT coalesce(b.data, l.data), f.sha, f.updated_at, f.updated_by, f.problems FROM theme_files f
			LEFT JOIN theme_blobs b ON NOT f.library AND b.store_id = f.store_id AND b.sha = f.sha
			LEFT JOIN library_blobs l ON f.library AND l.sha = f.sha
			WHERE f.theme_id = $1 AND f.path = $2`, id, p).Scan(&b, &f.Sha, &f.UpdatedAt, &f.UpdatedBy, &probs)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrFileNotFound
		}
		if err != nil {
			return err
		}
		f.Content = string(b)
		return json.Unmarshal(probs, &f.Problems)
	})
	return f, err
}

// SaveInput is one editor save. BaseSha is the sha the editor loaded ("" to
// create a new file).
type SaveInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	BaseSha string `json:"base_sha"`
	Create  bool   `json:"create"`
}

type SaveResult struct {
	Sha      string             `json:"sha"`
	Problems []themepkg.Problem `json:"problems"`
}

// Save stores a file from the code editor. The live theme refuses files
// with errors (the store keeps working); drafts keep them, flagged.
func (s *Service) Save(ctx context.Context, id uuid.UUID, in SaveInput) (SaveResult, error) {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
		return SaveResult{}, err
	}
	if !themepkg.ValidPath(in.Path) || themepkg.IsBinary(in.Path) {
		return SaveResult{}, errs.Invalid("invalid_path", "This file can't be part of a theme.")
	}
	if !utf8.ValidString(in.Content) {
		return SaveResult{}, errs.Invalid("invalid_content", "The file isn't valid UTF-8 text.")
	}
	content := []byte(in.Content)
	if strings.HasSuffix(in.Path, ".svg") {
		clean, err := media.SanitizeSVG(content)
		if err != nil {
			return SaveResult{}, errs.Invalid("invalid_svg", "This isn't a valid SVG image.")
		}
		content = clean
	}
	var out SaveResult
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := getTheme(ctx, tx, id, true)
		if err != nil {
			return err
		}
		cur, err := currentFile(ctx, tx, id, in.Path)
		if err != nil {
			return err
		}
		switch {
		case in.Create && cur != nil:
			return ErrFileExists
		case !in.Create && (cur == nil || cur.sha != in.BaseSha):
			return s.conflict(ctx, tx, id, in.Path, cur)
		}
		probs, err := s.checkWith(ctx, tx, id, in.Path, content)
		if err != nil {
			return err
		}
		if e := themepkg.Errors(probs); len(e) > 0 && t.Role == "main" {
			return InvalidTheme(e)
		}
		if err := s.putRaw(ctx, tx, id, in.Path, content); err != nil {
			return err
		}
		if err := setProblems(ctx, tx, id, in.Path, probs); err != nil {
			return err
		}
		if err := s.changed(ctx, tx, id, "theme.file_saved", map[string]any{"path": in.Path, "created": in.Create}); err != nil {
			return err
		}
		out = SaveResult{Sha: themepkg.Sha(content), Problems: nonNil(probs)}
		return nil
	})
	s.announce(ctx, err, id, "theme.file_saved", map[string]any{"path": in.Path})
	return out, err
}

type fileRow struct {
	sha     string
	library bool
	size    int
}

func currentFile(ctx context.Context, tx db.TenantTx, id uuid.UUID, p string) (*fileRow, error) {
	var r fileRow
	err := tx.QueryRow(ctx, `SELECT sha, library, size FROM theme_files WHERE theme_id = $1 AND path = $2`, id, p).Scan(&r.sha, &r.library, &r.size)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &r, err
}

func (s *Service) conflict(ctx context.Context, tx db.TenantTx, id uuid.UUID, p string, cur *fileRow) error {
	ce := &ConflictError{Path: p}
	if cur == nil {
		return ce
	}
	b, sha, err := s.Asset(ctx, tx, id, p)
	if err != nil {
		return err
	}
	ce.Sha, ce.Content = sha, string(b)
	_ = tx.QueryRow(ctx, `SELECT updated_by, updated_at FROM theme_files WHERE theme_id = $1 AND path = $2`, id, p).Scan(&ce.Author, &ce.At)
	return ce
}

// checkWith runs the file check with content in place of the saved file.
func (s *Service) checkWith(ctx context.Context, tx db.TenantTx, id uuid.UUID, p string, content []byte) ([]themepkg.Problem, error) {
	files, err := s.files(ctx, tx, id, false)
	if err != nil {
		return nil, err
	}
	files[p] = content
	return themepkg.CheckFile(files, p), nil
}

func setProblems(ctx context.Context, tx db.TenantTx, id uuid.UUID, p string, probs []themepkg.Problem) error {
	raw, _ := json.Marshal(nonNil(themepkg.Errors(probs)))
	_, err := tx.Exec(ctx, `UPDATE theme_files SET problems = $3 WHERE theme_id = $1 AND path = $2`, id, p, raw)
	return err
}

func nonNil(ps []themepkg.Problem) []themepkg.Problem {
	if ps == nil {
		return []themepkg.Problem{}
	}
	return ps
}

// changed bumps the theme version (render cache), purges cached pages and
// records the change; data goes to open editors (store event stream).
func (s *Service) changed(ctx context.Context, tx db.TenantTx, id uuid.UUID, action string, meta map[string]any) error {
	if _, err := tx.Exec(ctx, `UPDATE themes SET version = version + 1 WHERE id = $1`, id); err != nil {
		return err
	}
	if err := s.events.Emit(ctx, tx, "theme.updated", outbox.Resource{Type: "theme", ID: id.String()}, nil); err != nil {
		return err
	}
	return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "theme", ResourceID: id.String(), Metadata: meta})
}

// announce tells open editors a theme's files changed (after commit, so
// they reload the saved state).
func (s *Service) announce(ctx context.Context, err error, id uuid.UUID, action string, meta map[string]any) {
	if err == nil {
		s.purgePages(ctx)
		s.publish(ctx, current(ctx).ID, "theme.file_changed", map[string]any{"theme_id": id, "action": action, "meta": meta,
			"by": audit.ActorFrom(ctx).Name, "by_id": audit.ActorFrom(ctx).ID})
	}
}

// removeRaw deletes a file and records the deletion in its history.
func (s *Service) removeRaw(ctx context.Context, tx db.TenantTx, id uuid.UUID, p string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM theme_files WHERE theme_id = $1 AND path = $2`, id, p); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO theme_file_versions (store_id, id, theme_id, path, sha, author) VALUES ($1, $2, $3, $4, NULL, $5)`,
		tx.StoreID(), ids.New(), id, p, audit.ActorFrom(ctx).Name)
	return err
}

// pointer copies a file row (content stays shared) to another path, with history.
func pointer(ctx context.Context, tx db.TenantTx, id uuid.UUID, p string, r fileRow) error {
	author := audit.ActorFrom(ctx).Name
	if _, err := tx.Exec(ctx, `INSERT INTO theme_files (store_id, theme_id, path, sha, size, library, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now())
		ON CONFLICT (store_id, theme_id, path) DO UPDATE SET sha = excluded.sha, size = excluded.size, library = excluded.library,
		  updated_by = excluded.updated_by, updated_at = now(), problems = '[]'`, tx.StoreID(), id, p, r.sha, r.size, r.library, author); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO theme_file_versions (store_id, id, theme_id, path, sha, library, author) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		tx.StoreID(), ids.New(), id, p, r.sha, r.library, author)
	return err
}

// Rename moves a file (its history stays with the old path).
func (s *Service) RenameFile(ctx context.Context, id uuid.UUID, from, to string) error {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
		return err
	}
	if !themepkg.ValidPath(to) || themepkg.IsBinary(from) != themepkg.IsBinary(to) {
		return errs.Invalid("invalid_path", "This name can't be used in this folder.", errs.FieldError{Field: "new_path", Code: "invalid"})
	}
	if required(from) {
		return ErrRequiredFile
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := getTheme(ctx, tx, id, true)
		if err != nil {
			return err
		}
		cur, err := currentFile(ctx, tx, id, from)
		if err != nil {
			return err
		}
		if cur == nil {
			return ErrFileNotFound
		}
		if dst, err := currentFile(ctx, tx, id, to); err != nil {
			return err
		} else if dst != nil {
			return ErrFileExists
		}
		if err := pointer(ctx, tx, id, to, *cur); err != nil {
			return err
		}
		if err := s.removeRaw(ctx, tx, id, from); err != nil {
			return err
		}
		if err := s.guardLive(ctx, tx, t, id); err != nil {
			return err
		}
		return s.changed(ctx, tx, id, "theme.file_renamed", map[string]any{"path": from, "new_path": to})
	})
	s.announce(ctx, err, id, "theme.file_renamed", map[string]any{"path": from, "new_path": to})
	return err
}

// DeleteFile removes a file. The editor shows References first.
func (s *Service) DeleteFile(ctx context.Context, id uuid.UUID, p string) error {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
		return err
	}
	if required(p) {
		return ErrRequiredFile
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := getTheme(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur, err := currentFile(ctx, tx, id, p); err != nil {
			return err
		} else if cur == nil {
			return ErrFileNotFound
		}
		if err := s.removeRaw(ctx, tx, id, p); err != nil {
			return err
		}
		if err := s.guardLive(ctx, tx, t, id); err != nil {
			return err
		}
		return s.changed(ctx, tx, id, "theme.file_deleted", map[string]any{"path": p})
	})
	s.announce(ctx, err, id, "theme.file_deleted", map[string]any{"path": p})
	return err
}

// guardLive: a change to the live theme must leave it passing the theme
// check (e.g. not delete a section a template uses).
func (s *Service) guardLive(ctx context.Context, tx db.TenantTx, t Theme, id uuid.UUID) error {
	if t.Role != "main" {
		return nil
	}
	files, err := s.files(ctx, tx, id, false)
	if err != nil {
		return err
	}
	if e := themepkg.Errors(themepkg.Check(files)); len(e) > 0 {
		return InvalidTheme(e)
	}
	return nil
}

// ---------- history ----------

type FileVersion struct {
	ID        uuid.UUID `json:"id"`
	Sha       string    `json:"sha"` // "" = deleted
	Size      int       `json:"size"`
	Author    string    `json:"author"`
	CreatedAt time.Time `json:"created_at"`
	Current   bool      `json:"current"`
}

// Versions lists a file's saves, newest first.
func (s *Service) Versions(ctx context.Context, id uuid.UUID, p string) ([]FileVersion, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	out := []FileVersion{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT v.id, coalesce(v.sha, ''), coalesce(octet_length(coalesce(b.data, l.data)), 0), v.author, v.created_at
			FROM theme_file_versions v
			LEFT JOIN theme_blobs b ON NOT v.library AND b.store_id = v.store_id AND b.sha = v.sha
			LEFT JOIN library_blobs l ON v.library AND l.sha = v.sha
			WHERE v.theme_id = $1 AND v.path = $2 ORDER BY v.created_at DESC, v.id DESC LIMIT 200`, id, p)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (FileVersion, error) {
			var v FileVersion
			return v, r.Scan(&v.ID, &v.Sha, &v.Size, &v.Author, &v.CreatedAt)
		})
		if err != nil {
			return err
		}
		if cur, err := currentFile(ctx, tx, id, p); err == nil && cur != nil && len(out) > 0 && out[0].Sha == cur.sha {
			out[0].Current = true
		}
		return nil
	})
	return out, err
}

func versionContent(ctx context.Context, tx db.TenantTx, id uuid.UUID, p string, vid uuid.UUID) ([]byte, error) {
	var b []byte
	var deleted bool
	err := tx.QueryRow(ctx, `SELECT coalesce(b.data, l.data), v.sha IS NULL FROM theme_file_versions v
		LEFT JOIN theme_blobs b ON NOT v.library AND b.store_id = v.store_id AND b.sha = v.sha
		LEFT JOIN library_blobs l ON v.library AND l.sha = v.sha
		WHERE v.theme_id = $1 AND v.path = $2 AND v.id = $3`, id, p, vid).Scan(&b, &deleted)
	if errors.Is(err, pgx.ErrNoRows) || deleted {
		return nil, ErrVersion
	}
	return b, err
}

// VersionContent returns one saved version (diff view).
func (s *Service) VersionContent(ctx context.Context, id uuid.UUID, p string, vid uuid.UUID) (string, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return "", err
	}
	var out string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		b, err := versionContent(ctx, tx, id, p, vid)
		out = string(b)
		return err
	})
	return out, err
}

// RestoreVersion saves an old version as the newest one (same checks as a save).
func (s *Service) RestoreVersion(ctx context.Context, id uuid.UUID, p string, vid uuid.UUID) (SaveResult, error) {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
		return SaveResult{}, err
	}
	var out SaveResult
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := getTheme(ctx, tx, id, true)
		if err != nil {
			return err
		}
		b, err := versionContent(ctx, tx, id, p, vid)
		if err != nil {
			return err
		}
		probs, err := s.checkWith(ctx, tx, id, p, b)
		if err != nil {
			return err
		}
		if e := themepkg.Errors(probs); len(e) > 0 && t.Role == "main" {
			return InvalidTheme(e)
		}
		if err := s.putRaw(ctx, tx, id, p, b); err != nil {
			return err
		}
		if err := setProblems(ctx, tx, id, p, probs); err != nil {
			return err
		}
		out = SaveResult{Sha: themepkg.Sha(b), Problems: nonNil(probs)}
		return s.changed(ctx, tx, id, "theme.file_restored", map[string]any{"path": p, "version_id": vid})
	})
	s.announce(ctx, err, id, "theme.file_restored", map[string]any{"path": p})
	return out, err
}

// ---------- checks ----------

// CheckTheme runs the full theme check (problems panel).
func (s *Service) CheckTheme(ctx context.Context, id uuid.UUID) ([]themepkg.Problem, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	var out []themepkg.Problem
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		files, err := s.files(ctx, tx, id, true)
		if err != nil {
			return err
		}
		out = themepkg.Check(files)
		return nil
	})
	return nonNil(out), err
}

// CheckFile lints unsaved content (live diagnostics while typing).
func (s *Service) CheckFile(ctx context.Context, id uuid.UUID, p, content string) ([]themepkg.Problem, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	if !themepkg.ValidPath(p) || themepkg.IsBinary(p) {
		return []themepkg.Problem{{Path: p, Severity: "error", Message: "this file can't be part of a theme (unknown folder or file type)"}}, nil
	}
	var out []themepkg.Problem
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		var err error
		out, err = s.checkWith(ctx, tx, id, p, []byte(content))
		return err
	})
	return nonNil(out), err
}

// ---------- references ----------

type Reference struct {
	Path string `json:"path,omitempty"` // a theme file
	Line int    `json:"line,omitempty"`
	Page string `json:"page,omitempty"` // a store page using it (custom pages, page templates)
	Text string `json:"text"`
}

var (
	renderRe  = regexp.MustCompile(`\{%-?\s*(?:render|include)\s+['"]([^'"]+)['"]`)
	sectionRe = regexp.MustCompile(`\{%-?\s*section\s+['"]([^'"]+)['"]`)
	layoutRe  = regexp.MustCompile(`\{%-?\s*layout\s+['"]([^'"]+)['"]`)
	assetRe   = regexp.MustCompile(`['"]([^'"]+)['"]\s*\|\s*asset_(?:url|img_url)`)
)

// References finds what uses a file, so the editor can warn before a
// rename or delete.
func (s *Service) References(ctx context.Context, id uuid.UUID, target string) ([]Reference, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	dir, file, _ := strings.Cut(target, "/")
	name := strings.TrimSuffix(file, path.Ext(file))
	out := []Reference{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		files, err := s.files(ctx, tx, id, false)
		if err != nil {
			return err
		}
		for _, p := range files.Paths() {
			if p == target {
				continue
			}
			src := files[p]
			lines := bytes.Split(src, []byte("\n"))
			for i, l := range lines {
				hit := false
				switch dir {
				case "snippets":
					hit = matchName(renderRe, l, name)
				case "sections":
					hit = matchName(sectionRe, l, name)
				case "layout":
					hit = matchName(layoutRe, l, name)
				case "assets":
					hit = matchName(assetRe, l, file)
				}
				if hit {
					out = append(out, Reference{Path: p, Line: i + 1, Text: strings.TrimSpace(string(l))})
				}
			}
			if strings.HasSuffix(p, ".json") && (dir == "sections" || dir == "blocks" || dir == "layout") {
				out = append(out, jsonRefs(p, src, dir, name)...)
			}
			if dir == "blocks" && strings.HasSuffix(p, ".liquid") && (strings.HasPrefix(p, "sections/") || strings.HasPrefix(p, "blocks/")) {
				if sch, _ := themepkg.ParseSchema(p, src); sch != nil {
					for _, b := range sch.Blocks {
						if b.Type == name {
							out = append(out, Reference{Path: p, Text: fmt.Sprintf("schema block %q", name)})
						}
					}
				}
			}
		}
		// Store pages that use a custom page or a page template.
		var q string
		var arg string
		switch {
		case dir == "custom_pages":
			q, arg = `SELECT title FROM pages WHERE custom_page_name = $1 ORDER BY title LIMIT 50`, name
		case dir == "templates" && strings.HasPrefix(file, "page."):
			q, arg = `SELECT title FROM pages WHERE template_suffix = $1 ORDER BY title LIMIT 50`, strings.TrimPrefix(name, "page.")
		}
		if q != "" {
			rows, err := tx.Query(ctx, q, arg)
			if err != nil {
				return err
			}
			titles, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for _, t := range titles {
				out = append(out, Reference{Page: t, Text: t})
			}
		}
		return nil
	})
	return out, err
}

func matchName(re *regexp.Regexp, line []byte, name string) bool {
	for _, m := range re.FindAllSubmatch(line, -1) {
		if string(m[1]) == name {
			return true
		}
	}
	return false
}

// jsonRefs finds section/block types and layouts in JSON templates.
func jsonRefs(p string, src []byte, dir, name string) []Reference {
	var t struct {
		Layout   any `json:"layout"`
		Sections map[string]struct {
			Type   string `json:"type"`
			Blocks map[string]struct {
				Type string `json:"type"`
			} `json:"blocks"`
		} `json:"sections"`
	}
	if json.Unmarshal(src, &t) != nil {
		return nil
	}
	var out []Reference
	switch dir {
	case "layout":
		if l, ok := t.Layout.(string); ok && l == name {
			out = append(out, Reference{Path: p, Text: fmt.Sprintf(`"layout": %q`, name)})
		}
	case "sections":
		for id, sec := range t.Sections {
			if sec.Type == name {
				out = append(out, Reference{Path: p, Text: fmt.Sprintf("section %q", id)})
			}
		}
	case "blocks":
		for id, sec := range t.Sections {
			for bid, b := range sec.Blocks {
				if b.Type == name {
					out = append(out, Reference{Path: p, Text: fmt.Sprintf("block %q in section %q", bid, id)})
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b Reference) int { return strings.Compare(a.Text, b.Text) })
	return out
}

// ---------- assets ----------

var assetName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,120}$`)

// UploadAsset adds or replaces a file in assets/ (images, fonts, media,
// text). SVGs are sanitized.
func (s *Service) UploadAsset(ctx context.Context, id uuid.UUID, name string, data []byte) (FileInfo, error) {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
		return FileInfo{}, err
	}
	p := "assets/" + name
	if !assetName.MatchString(name) || !themepkg.ValidPath(p) {
		return FileInfo{}, ErrAssetType
	}
	if len(data) > themepkg.MaxAssetBytes {
		return FileInfo{}, errs.Invalid("theme_asset_too_large", "Assets can be at most 20 MB.")
	}
	if !themepkg.IsBinary(p) && !utf8.Valid(data) {
		return FileInfo{}, errs.Invalid("invalid_content", "Text assets must be UTF-8.")
	}
	if strings.HasSuffix(strings.ToLower(p), ".svg") {
		clean, err := media.SanitizeSVG(data)
		if err != nil {
			return FileInfo{}, errs.Invalid("invalid_svg", "This isn't a valid SVG image.")
		}
		data = clean
	}
	var out FileInfo
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := getTheme(ctx, tx, id, true)
		if err != nil {
			return err
		}
		probs, err := s.checkWith(ctx, tx, id, p, data)
		if err != nil {
			return err
		}
		if e := themepkg.Errors(probs); len(e) > 0 && (t.Role == "main" || themepkg.IsBinary(p)) {
			return InvalidTheme(e)
		}
		if err := s.putRaw(ctx, tx, id, p, data); err != nil {
			return err
		}
		if err := setProblems(ctx, tx, id, p, probs); err != nil {
			return err
		}
		out = FileInfo{Path: p, Size: len(data), Sha: themepkg.Sha(data), UpdatedAt: time.Now(), Modified: true}
		return s.changed(ctx, tx, id, "theme.asset_uploaded", map[string]any{"path": p, "size": len(data)})
	})
	s.announce(ctx, err, id, "theme.asset_uploaded", map[string]any{"path": p})
	return out, err
}

// ---------- restore points ----------

type SnapshotInfo struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Automatic bool      `json:"automatic"`
	Files     int       `json:"files"`
	Author    string    `json:"author"`
	CreatedAt time.Time `json:"created_at"`
}

type snapFile struct {
	Path    string `json:"path"`
	Sha     string `json:"sha"`
	Size    int    `json:"size"`
	Library bool   `json:"library"`
}

// keepAutomatic: daily restore points kept per theme.
const keepAutomatic = 30

func (s *Service) snapshot(ctx context.Context, tx db.TenantTx, id uuid.UUID, name string, automatic bool) (SnapshotInfo, error) {
	rows, err := tx.Query(ctx, `SELECT path, sha, size, library FROM theme_files WHERE theme_id = $1 ORDER BY path`, id)
	if err != nil {
		return SnapshotInfo{}, err
	}
	files, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (snapFile, error) {
		var f snapFile
		return f, r.Scan(&f.Path, &f.Sha, &f.Size, &f.Library)
	})
	if err != nil {
		return SnapshotInfo{}, err
	}
	raw, _ := json.Marshal(files)
	info := SnapshotInfo{ID: ids.New(), Name: name, Automatic: automatic, Files: len(files), Author: audit.ActorFrom(ctx).Name}
	if err := tx.QueryRow(ctx, `INSERT INTO theme_snapshots (store_id, id, theme_id, name, automatic, theme_version, files, author)
		VALUES ($1, $2, $3, $4, $5, (SELECT version FROM themes WHERE id = $3), $6, $7) RETURNING created_at`,
		tx.StoreID(), info.ID, id, name, automatic, raw, info.Author).Scan(&info.CreatedAt); err != nil {
		return SnapshotInfo{}, err
	}
	if automatic {
		if _, err := tx.Exec(ctx, `DELETE FROM theme_snapshots WHERE theme_id = $1 AND automatic AND id NOT IN (
			SELECT id FROM theme_snapshots WHERE theme_id = $1 AND automatic ORDER BY created_at DESC LIMIT $2)`, id, keepAutomatic); err != nil {
			return SnapshotInfo{}, err
		}
	}
	return info, nil
}

// CreateSnapshot saves a named restore point.
func (s *Service) CreateSnapshot(ctx context.Context, id uuid.UUID, name string) (SnapshotInfo, error) {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
		return SnapshotInfo{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Restore point"
	}
	if utf8.RuneCountInString(name) > 100 {
		return SnapshotInfo{}, errs.Invalid("invalid_name", "Use at most 100 characters.", errs.FieldError{Field: "name", Code: "too_long"})
	}
	var out SnapshotInfo
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, true); err != nil {
			return err
		}
		var err error
		if out, err = s.snapshot(ctx, tx, id, name, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.snapshot_created", ResourceType: "theme", ResourceID: id.String(),
			Metadata: map[string]any{"snapshot_id": out.ID, "name": name}})
	})
	return out, err
}

// Snapshots lists a theme's restore points, newest first.
func (s *Service) Snapshots(ctx context.Context, id uuid.UUID) ([]SnapshotInfo, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	out := []SnapshotInfo{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, name, automatic, jsonb_array_length(files), author, created_at FROM theme_snapshots
			WHERE theme_id = $1 ORDER BY created_at DESC LIMIT 100`, id)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (SnapshotInfo, error) {
			var v SnapshotInfo
			return v, r.Scan(&v.ID, &v.Name, &v.Automatic, &v.Files, &v.Author, &v.CreatedAt)
		})
		return err
	})
	return out, err
}

// RestoreSnapshot puts every file back as it was. The current state is
// saved as a restore point first, so a restore can itself be undone.
func (s *Service) RestoreSnapshot(ctx context.Context, id, sid uuid.UUID) error {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
		return err
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := getTheme(ctx, tx, id, true)
		if err != nil {
			return err
		}
		var raw []byte
		var name string
		err = tx.QueryRow(ctx, `SELECT files, name FROM theme_snapshots WHERE theme_id = $1 AND id = $2`, id, sid).Scan(&raw, &name)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSnapshot
		}
		if err != nil {
			return err
		}
		var want []snapFile
		if err := json.Unmarshal(raw, &want); err != nil {
			return err
		}
		if _, err := s.snapshot(ctx, tx, id, "Before restoring “"+name+"”", false); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT path, sha FROM theme_files WHERE theme_id = $1`, id)
		if err != nil {
			return err
		}
		have := map[string]string{}
		for rows.Next() {
			var p, sha string
			if err := rows.Scan(&p, &sha); err != nil {
				rows.Close()
				return err
			}
			have[p] = sha
		}
		rows.Close()
		keep := map[string]bool{}
		for _, f := range want {
			keep[f.Path] = true
			if have[f.Path] == f.Sha {
				continue
			}
			if err := pointer(ctx, tx, id, f.Path, fileRow{sha: f.Sha, library: f.Library, size: f.Size}); err != nil {
				return err
			}
		}
		for p := range have {
			if !keep[p] {
				if err := s.removeRaw(ctx, tx, id, p); err != nil {
					return err
				}
			}
		}
		if err := s.guardLive(ctx, tx, t, id); err != nil {
			return err
		}
		return s.changed(ctx, tx, id, "theme.snapshot_restored", map[string]any{"snapshot_id": sid, "name": name})
	})
	s.announce(ctx, err, id, "theme.snapshot_restored", map[string]any{"snapshot_id": sid})
	return err
}

// DailySnapshot takes the live theme's automatic restore point if it
// changed since the last one (worker, once a day per store).
func (s *Service) DailySnapshot(ctx context.Context, tx db.TenantTx) (bool, error) {
	var id uuid.UUID
	var version int
	err := tx.QueryRow(ctx, `SELECT id, version FROM themes WHERE role = 'main'`).Scan(&id, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var last *int
	if err := tx.QueryRow(ctx, `SELECT max(theme_version) FILTER (WHERE automatic) FROM theme_snapshots WHERE theme_id = $1`, id).Scan(&last); err != nil {
		return false, err
	}
	if last != nil && *last == version {
		return false, nil
	}
	_, err = s.snapshot(ctx, tx, id, "Daily backup "+time.Now().UTC().Format("2006-01-02"), true)
	return err == nil, err
}
