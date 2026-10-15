package theme

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// codeRoutes: the code editor API (specs 19 §5). File paths contain "/",
// so they travel as ?path= / JSON rather than as URL segments.
func (s *Service) codeRoutes(rt *authz.Router, spec func() any) {
	view := authz.Decl{Permission: authz.ThemesView}
	code := authz.Decl{Permission: authz.ThemesEditCode}
	readOnly := func(why string) authz.Decl {
		return authz.Decl{Permission: authz.ThemesView, NoAudit: true, Why: why}
	}

	rt.Get("/liquid/spec.json", view, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, max-age=3600")
		httpx.WriteJSON(w, http.StatusOK, spec())
	})
	rt.Get("/themes/{id}/code/file", view, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			p := r.URL.Query().Get("path")
			if !themepkg.ValidPath(p) || themepkg.IsBinary(p) {
				httpx.WriteError(w, r, ErrFileNotFound)
				return
			}
			f, err := s.OpenFile(ctx, id, p)
			respond(w, r, http.StatusOK, f, err)
		})
	})
	rt.Put("/themes/{id}/code/file", code, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			var in SaveInput
			if err := httpx.DecodeJSON(w, r, &in, themepkg.MaxTextBytes+4<<10); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			out, err := s.Save(ctx, id, in)
			var ce *ConflictError
			if errors.As(err, &ce) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]any{
					"status": http.StatusConflict, "title": "Conflict", "code": "theme_file_conflict",
					"detail": "Someone else saved this file since you opened it.",
					"path":   ce.Path, "sha": ce.Sha, "content": ce.Content, "author": ce.Author, "updated_at": ce.At, "deleted": ce.Sha == "",
				})
				return
			}
			respond(w, r, http.StatusOK, out, err)
		})
	})
	rt.Delete("/themes/{id}/code/file", code, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			if err := s.DeleteFile(ctx, id, r.URL.Query().Get("path")); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	})
	rt.Post("/themes/{id}/code/rename", code, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			var in struct {
				Path    string `json:"path"`
				NewPath string `json:"new_path"`
			}
			if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			if err := s.RenameFile(ctx, id, in.Path, in.NewPath); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	})
	rt.Get("/themes/{id}/code/versions", view, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			out, err := s.Versions(ctx, id, r.URL.Query().Get("path"))
			respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
		})
	})
	rt.Get("/themes/{id}/code/versions/{vid}", view, func(w http.ResponseWriter, r *http.Request) {
		withVersion(w, r, func(ctx context.Context, id, vid uuid.UUID) {
			c, err := s.VersionContent(ctx, id, r.URL.Query().Get("path"), vid)
			respond(w, r, http.StatusOK, map[string]any{"content": c}, err)
		})
	})
	rt.Post("/themes/{id}/code/versions/{vid}/restore", code, func(w http.ResponseWriter, r *http.Request) {
		withVersion(w, r, func(ctx context.Context, id, vid uuid.UUID) {
			var in struct {
				Path string `json:"path"`
			}
			if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			out, err := s.RestoreVersion(ctx, id, in.Path, vid)
			respond(w, r, http.StatusOK, out, err)
		})
	})
	rt.Post("/themes/{id}/check", readOnly("runs the theme check; changes nothing"), func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			out, err := s.CheckTheme(ctx, id)
			respond(w, r, http.StatusOK, map[string]any{"problems": out}, err)
		})
	})
	rt.Post("/themes/{id}/check/file", readOnly("lints unsaved content; changes nothing"), func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			var in struct {
				Path    string `json:"path"`
				Content string `json:"content"`
			}
			if err := httpx.DecodeJSON(w, r, &in, themepkg.MaxTextBytes+4<<10); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			out, err := s.CheckFile(ctx, id, in.Path, in.Content)
			respond(w, r, http.StatusOK, map[string]any{"problems": out}, err)
		})
	})
	rt.Get("/themes/{id}/references", view, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			out, err := s.References(ctx, id, r.URL.Query().Get("target"))
			respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
		})
	})
	rt.Get("/themes/{id}/snapshots", view, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			out, err := s.Snapshots(ctx, id)
			respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
		})
	})
	rt.Post("/themes/{id}/snapshots", code, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			var in struct {
				Name string `json:"name"`
			}
			if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			out, err := s.CreateSnapshot(ctx, id, in.Name)
			respond(w, r, http.StatusCreated, out, err)
		})
	})
	rt.Post("/themes/{id}/snapshots/{sid}/restore", code, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			sid, err := uuid.Parse(chi.URLParam(r, "sid"))
			if err != nil {
				httpx.WriteError(w, r, ErrSnapshot)
				return
			}
			if err := s.RestoreSnapshot(ctx, id, sid); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	})
	// Assets: the raw file as the body, its name in ?name=.
	rt.Post("/themes/{id}/assets", code, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, themepkg.MaxAssetBytes+1))
			if err != nil || len(body) > themepkg.MaxAssetBytes {
				httpx.WriteError(w, r, errs.Invalid("theme_asset_too_large", "Assets can be at most 20 MB."))
				return
			}
			out, err := s.UploadAsset(ctx, id, r.URL.Query().Get("name"), body)
			respond(w, r, http.StatusCreated, out, err)
		})
	})
	rt.Post("/themes/{id}/presence", readOnly("editor presence heartbeat; nothing is stored in the database"), func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			var in struct {
				File    string `json:"file"`
				Leaving bool   `json:"leaving"`
			}
			if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			if in.File != "" && !themepkg.ValidPath(in.File) {
				in.File = ""
			}
			out, err := s.Heartbeat(ctx, id, in.File, in.Leaving)
			respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
		})
	})
}

func withVersion(w http.ResponseWriter, r *http.Request, fn func(context.Context, uuid.UUID, uuid.UUID)) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		vid, err := uuid.Parse(chi.URLParam(r, "vid"))
		if err != nil {
			httpx.WriteError(w, r, ErrVersion)
			return
		}
		fn(ctx, id, vid)
	})
}
