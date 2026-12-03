package theme

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// For the sooquna CLI and other tools (specs-v2/47): development themes
// (a developer's working copy, never published), batch file writes with
// checksums, and raw file reads (images and fonts too).

// MaxBatchFiles is how many files one batch may write or delete.
const MaxBatchFiles = 50

// BatchFile is one change: text content, base64 content (images, fonts),
// or a deletion.
type BatchFile struct {
	Path          string  `json:"path"`
	Content       *string `json:"content,omitempty"`
	ContentBase64 *string `json:"content_base64,omitempty"`
	Delete        bool    `json:"delete,omitempty"`
}

type BatchResult struct {
	Path     string             `json:"path"`
	Status   string             `json:"status"` // saved | deleted | unchanged | failed
	Sha      string             `json:"sha,omitempty"`
	Errors   []themepkg.Problem `json:"errors,omitempty"`
	Warnings []themepkg.Problem `json:"warnings,omitempty"`
}

// WriteBatch saves up to 50 files at once. Each file is checked with the
// theme around it (the batch applied); a file with errors isn't saved and
// says why, the others are.
func (s *Service) WriteBatch(ctx context.Context, id uuid.UUID, in []BatchFile) ([]BatchResult, error) {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
		return nil, err
	}
	if len(in) == 0 || len(in) > MaxBatchFiles {
		return nil, errs.Invalid("invalid_batch", "Send 1 to 50 files at a time.")
	}
	type change struct {
		path    string
		content []byte
		del     bool
	}
	changes := make([]change, 0, len(in))
	seen := map[string]bool{}
	for _, f := range in {
		if !themepkg.ValidPath(f.Path) {
			return nil, errs.Invalid("invalid_path", f.Path+" can't be part of a theme.", errs.FieldError{Field: f.Path, Code: "invalid_path", Message: "Not a theme file."})
		}
		if seen[f.Path] {
			return nil, errs.Invalid("duplicate_path", f.Path+" is in the batch twice.")
		}
		seen[f.Path] = true
		c := change{path: f.Path, del: f.Delete}
		switch {
		case f.Delete:
		case f.ContentBase64 != nil:
			b, err := base64.StdEncoding.DecodeString(*f.ContentBase64)
			if err != nil {
				return nil, errs.Invalid("invalid_content", f.Path+": content_base64 isn't base64.")
			}
			c.content = b
		case f.Content != nil:
			if themepkg.IsBinary(f.Path) {
				return nil, errs.Invalid("invalid_content", f.Path+": send images and fonts as content_base64.")
			}
			c.content = []byte(*f.Content)
		default:
			return nil, errs.Invalid("invalid_content", f.Path+": give content, content_base64 or delete.")
		}
		limit := themepkg.MaxTextBytes
		if themepkg.IsBinary(f.Path) {
			limit = themepkg.MaxAssetBytes
		}
		if len(c.content) > limit {
			return nil, errs.Invalid("too_large", f.Path+" is too large.")
		}
		changes = append(changes, c)
	}
	out := make([]BatchResult, 0, len(changes))
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, true); err != nil {
			return err
		}
		files, err := s.files(ctx, tx, id, false)
		if err != nil {
			return err
		}
		shas := map[string]string{}
		rows, err := tx.Query(ctx, `SELECT path, sha FROM theme_files WHERE theme_id = $1`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var p, sha string
			if err := rows.Scan(&p, &sha); err != nil {
				rows.Close()
				return err
			}
			shas[p] = sha
		}
		rows.Close()
		for _, c := range changes {
			if c.del {
				delete(files, c.path)
			} else if !themepkg.IsBinary(c.path) {
				files[c.path] = c.content
			}
		}
		saved := 0
		for _, c := range changes {
			r := BatchResult{Path: c.path}
			switch {
			case c.del:
				if _, ok := shas[c.path]; !ok {
					r.Status = "unchanged"
					break
				}
				if err := s.removeRaw(ctx, tx, id, c.path); err != nil {
					return err
				}
				r.Status = "deleted"
				saved++
			case shas[c.path] == themepkg.Sha(c.content):
				r.Status, r.Sha = "unchanged", shas[c.path]
			default:
				var probs []themepkg.Problem
				if !themepkg.IsBinary(c.path) {
					probs = themepkg.CheckFile(files, c.path)
				}
				if e := themepkg.Errors(probs); len(e) > 0 {
					r.Status, r.Errors = "failed", e
					break
				}
				if err := s.putRaw(ctx, tx, id, c.path, c.content); err != nil {
					return err
				}
				if err := setProblems(ctx, tx, id, c.path, probs); err != nil {
					return err
				}
				r.Status, r.Sha, r.Warnings = "saved", themepkg.Sha(c.content), probs
				saved++
			}
			out = append(out, r)
		}
		failed := len(out) - saved
		for _, r := range out {
			if r.Status == "unchanged" {
				failed--
			}
		}
		if saved == 0 {
			// Nothing changed (or every file was refused): the attempt is
			// still on record.
			return audit.Write(ctx, tx, audit.Entry{Action: "theme.files_batch", ResourceType: "theme", ResourceID: id.String(),
				Metadata: map[string]any{"files": 0, "failed": failed}})
		}
		return s.changed(ctx, tx, id, "theme.files_batch", map[string]any{"files": saved, "failed": failed})
	})
	if slices.ContainsFunc(out, func(r BatchResult) bool { return r.Status == "saved" || r.Status == "deleted" }) {
		s.announce(ctx, err, id, "theme.files_batch", map[string]any{"files": len(out)})
	}
	return out, err
}

// RawFile reads any file of a theme, images and fonts included.
func (s *Service) RawFile(ctx context.Context, id uuid.UUID, path string) ([]byte, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	if !themepkg.ValidPath(path) {
		return nil, ErrFileNotFound
	}
	var b []byte
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT coalesce(b.data, l.data) FROM theme_files f
			LEFT JOIN theme_blobs b ON NOT f.library AND b.store_id = f.store_id AND b.sha = f.sha
			LEFT JOIN library_blobs l ON f.library AND l.sha = f.sha
			WHERE f.theme_id = $1 AND f.path = $2`, id, path).Scan(&b)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrFileNotFound
		}
		return err
	})
	return b, err
}

// CreateDevelopment makes a development theme from a .zip: a developer's
// working copy (the CLI's `theme dev`), previewable but never published,
// and not counted against the store's themes.
func (s *Service) CreateDevelopment(ctx context.Context, name string, data []byte) (Theme, error) {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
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
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Development"
	}
	if utf8.RuneCountInString(name) > 100 {
		name = string([]rune(name)[:100])
	}
	var t Theme
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM themes WHERE role = 'development'`).Scan(&n); err != nil {
			return err
		}
		if n >= themepkg.MaxThemes {
			return errs.Invalid("too_many_development_themes", "This store has 20 development themes: delete some first.")
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO themes (store_id, id, name, role, source) VALUES ($1, $2, $3, 'development', 'upload')`,
			tx.StoreID(), id, name); err != nil {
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
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.development_created", ResourceType: "theme", ResourceID: id.String(),
			Metadata: map[string]any{"name": name, "files": len(files)}})
	})
	return t, err
}

func (s *Service) cliRoutes(rt *authz.Router, view, code authz.Decl) {
	rt.Post("/themes/development", code, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 50<<20))
		if err != nil {
			httpx.WriteError(w, r, errs.Invalid("too_large", "Theme files can be at most 50 MB."))
			return
		}
		t, err := s.CreateDevelopment(r.Context(), r.URL.Query().Get("name"), body)
		respond(w, r, http.StatusCreated, t, err)
	})
	rt.Post("/themes/{id}/files/batch", code, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			var in struct {
				Files []BatchFile `json:"files"`
			}
			if err := httpx.DecodeJSON(w, r, &in, 60<<20); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			out, err := s.WriteBatch(ctx, id, in.Files)
			respond(w, r, http.StatusOK, map[string]any{"files": out}, err)
		})
	})
	rt.Get("/themes/{id}/files/raw", view, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			b, err := s.RawFile(ctx, id, r.URL.Query().Get("path"))
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Disposition", "attachment")
			_, _ = w.Write(b)
		})
	})
}
