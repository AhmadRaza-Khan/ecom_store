package theme

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// StoreRoutes mounts Online Store > Themes under /admin/v1/stores/{store_id}.
func (s *Service) StoreRoutes(rt *authz.Router, storefrontURL func(handle string) string) {
	view := authz.Decl{Permission: authz.ThemesView}
	publish := authz.Decl{Permission: authz.ThemesPublish}
	rt.Get("/themes", view, s.httpList)
	rt.Get("/themes/library", view, s.httpLibrary)
	rt.Post("/themes", publish, s.httpAdd)
	rt.Post("/themes/upload", publish, s.httpUpload)
	rt.Get("/themes/{id}", view, s.httpGet)
	rt.Patch("/themes/{id}", publish, s.httpRename)
	rt.Delete("/themes/{id}", publish, s.httpDelete)
	rt.Post("/themes/{id}/publish", publish, s.httpPublish)
	rt.Post("/themes/{id}/duplicate", publish, s.httpDuplicate)
	rt.Get("/themes/{id}/download", view, s.httpDownload)
	rt.Post("/themes/{id}/preview", authz.Decl{Permission: authz.ThemesView, NoAudit: true, Why: "issues a read-only preview link"},
		func(w http.ResponseWriter, r *http.Request) {
			withID(w, r, func(ctx context.Context, id uuid.UUID) {
				p, err := s.CreatePreview(ctx, id, storefrontURL(current(ctx).Handle))
				respond(w, r, http.StatusOK, p, err)
			})
		})
	rt.Get("/themes/{id}/errors", view, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			out, err := s.Errors(ctx, id)
			respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
		})
	})
	rt.Delete("/themes/{id}/errors", authz.Decl{Permission: authz.ThemesEditCode, NoAudit: true, Why: "clears a diagnostics list, not store data"},
		func(w http.ResponseWriter, r *http.Request) {
			withID(w, r, func(ctx context.Context, id uuid.UUID) {
				if err := s.ClearErrors(ctx, id); err != nil {
					httpx.WriteError(w, r, err)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			})
		})
	rt.Post("/themes/live/preview", authz.Decl{Permission: authz.ThemesView, NoAudit: true, Why: "issues a read-only preview link"},
		func(w http.ResponseWriter, r *http.Request) {
			p, err := s.LivePreview(r.Context(), storefrontURL(current(r.Context()).Handle))
			respond(w, r, http.StatusOK, p, err)
		})
	rt.Get("/themes/{id}/files", view, s.httpFiles)
	// Updates of library themes (specs 18 §9): what's new, and an updated copy.
	rt.Get("/themes/{id}/update", view, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			info, err := s.UpdateInfo(ctx, id)
			respond(w, r, http.StatusOK, info, err)
		})
	})
	rt.Post("/themes/{id}/update", authz.Decl{Permission: authz.ThemesPublish}, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			res, err := s.Update(ctx, id)
			respond(w, r, http.StatusCreated, res, err)
		})
	})
	s.cliRoutes(rt, view, authz.Decl{Permission: authz.ThemesEditCode}) // specs-v2/47
	rt.Get("/themes/{id}/file", view, s.httpReadFile)
	// Code edits need edit_code, template/settings JSON customize: checked in the service.
	rt.Put("/themes/{id}/file", authz.Decl{AnyMember: true}, s.httpWriteFile)
	s.editorRoutes(rt, storefrontURL)
	s.codeRoutes(rt, func() any {
		if s.spec == nil {
			return map[string]any{"tags": []any{}, "filters": []any{}, "objects": []any{}}
		}
		return s.spec()
	})
}

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func withID(w http.ResponseWriter, r *http.Request, fn func(context.Context, uuid.UUID)) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, ErrNotFound)
		return
	}
	fn(r.Context(), id)
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	out, err := s.List(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpLibrary(w http.ResponseWriter, r *http.Request) {
	out, err := s.Library(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpAdd(w http.ResponseWriter, r *http.Request) {
	var in struct {
		LibraryKey string `json:"library_key"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	t, err := s.AddFromLibrary(r.Context(), in.LibraryKey)
	respond(w, r, http.StatusCreated, t, err)
}

// httpUpload takes the .zip as the raw request body (Content-Type
// application/zip), up to 50 MB.
func (s *Service) httpUpload(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 50<<20))
	if err != nil {
		httpx.WriteError(w, r, errs.Invalid("too_large", "Theme files can be at most 50 MB."))
		return
	}
	t, err := s.Upload(r.Context(), body)
	respond(w, r, http.StatusCreated, t, err)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		t, err := s.Get(ctx, id)
		respond(w, r, http.StatusOK, t, err)
	})
}

func (s *Service) httpRename(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		var in struct {
			Name string `json:"name"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		t, err := s.Rename(ctx, id, in.Name)
		respond(w, r, http.StatusOK, t, err)
	})
}

func (s *Service) httpDelete(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		if err := s.Delete(ctx, id); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func (s *Service) httpPublish(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		t, err := s.Publish(ctx, id)
		respond(w, r, http.StatusOK, t, err)
	})
}

func (s *Service) httpDuplicate(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		t, err := s.Duplicate(ctx, id)
		respond(w, r, http.StatusCreated, t, err)
	})
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (s *Service) httpDownload(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		name, b, err := s.Download(ctx, id)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		file := unsafeName.ReplaceAllString(name, "-") + ".zip"
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, file, url.PathEscape(name+".zip")))
		_, _ = w.Write(b)
	})
}

func (s *Service) httpFiles(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		out, err := s.Files(ctx, id)
		respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})
}

func (s *Service) httpReadFile(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		p := r.URL.Query().Get("path")
		if !themepkg.ValidPath(p) || themepkg.IsBinary(p) {
			httpx.WriteError(w, r, ErrFileNotFound)
			return
		}
		b, err := s.ReadFile(ctx, id, p)
		respond(w, r, http.StatusOK, map[string]any{"path": p, "content": string(b)}, err)
	})
}

func (s *Service) httpWriteFile(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		var in struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := httpx.DecodeJSON(w, r, &in, themepkg.MaxTextBytes+4<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if !themepkg.ValidPath(in.Path) || themepkg.IsBinary(in.Path) {
			httpx.WriteError(w, r, errs.Invalid("invalid_path", "This file can't be part of a theme."))
			return
		}
		warnings, err := s.WriteFile(ctx, id, in.Path, []byte(in.Content))
		if warnings == nil {
			warnings = []themepkg.Problem{}
		}
		respond(w, r, http.StatusOK, map[string]any{"warnings": warnings}, err)
	})
}
