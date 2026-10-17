package content

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
)

// StoreRoutes mounts Content and Online Store > Navigation/Preferences.
func (s *Service) StoreRoutes(rt *authz.Router) {
	c := authz.Decl{Permission: authz.OnlineContent}
	rt.Get("/pages", c, s.httpPages)
	rt.Post("/pages", c, s.httpCreatePage)
	rt.Post("/pages/bulk", c, s.httpPagesBulk)
	rt.Get("/pages/{id}", c, s.httpPage)
	rt.Put("/pages/{id}", c, s.httpUpdatePage)

	rt.Get("/blogs", c, s.httpBlogs)
	rt.Post("/blogs", c, s.httpCreateBlog)
	rt.Put("/blogs/{id}", c, s.httpUpdateBlog)
	rt.Delete("/blogs/{id}", c, s.httpDeleteBlog)
	rt.Get("/articles", c, s.httpArticles)
	rt.Post("/articles", c, s.httpCreateArticle)
	rt.Post("/articles/bulk", c, s.httpArticlesBulk)
	rt.Get("/articles/{id}", c, s.httpArticle)
	rt.Put("/articles/{id}", c, s.httpUpdateArticle)
	rt.Get("/comments", c, s.httpComments)
	rt.Post("/comments/moderate", c, s.httpModerate)

	rt.Get("/menus", c, s.httpMenus)
	rt.Post("/menus", c, s.httpCreateMenu)
	rt.Get("/menus/{id}", c, s.httpMenu)
	rt.Put("/menus/{id}", c, s.httpUpdateMenu)
	rt.Delete("/menus/{id}", c, s.httpDeleteMenu)
	rt.Get("/link-targets", c, s.httpLinkTargets)
	// The link picker (specs 20 §3): menus and the theme editor.
	rt.Get("/link-picker/search", authz.Decl{AnyMember: true}, func(w http.ResponseWriter, r *http.Request) {
		if authz.Require(r.Context(), authz.OnlineContent) != nil && authz.Require(r.Context(), authz.ThemesCustomize) != nil {
			httpx.WriteError(w, r, authz.ErrForbidden)
			return
		}
		typ, q := r.URL.Query().Get("type"), strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
		out, err := s.linkTargets(r.Context(), typ, q)
		respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})
	rt.Get("/theme-templates", c, s.httpThemeTemplates)

	rt.Get("/redirects", c, s.httpRedirects)
	rt.Post("/redirects", c, s.httpCreateRedirect)
	rt.Post("/redirects/delete", c, s.httpDeleteRedirects)
	rt.Get("/redirects/export", authz.Decl{Permission: authz.OnlineContent, NoAudit: true, Why: "audited in the service"}, s.httpExportRedirects)
	rt.Post("/redirects/import", c, s.httpImportRedirects)
	rt.Put("/redirects/{id}", c, s.httpUpdateRedirect)

	rt.Get("/policies", authz.Decl{Permission: authz.SettingsGeneral}, s.httpPolicies)
	rt.Put("/policies/{kind}", authz.Decl{Permission: authz.SettingsGeneral}, s.httpUpdatePolicy)

	rt.Get("/online-store/preferences", c, s.httpPrefs)
	rt.Put("/online-store/preferences", c, s.httpUpdatePrefs)

	rt.Get("/form-submissions", c, s.httpSubmissions)
	rt.Post("/form-submissions/mark", c, s.httpMarkSubmissions)
	rt.Get("/form-submissions/export", authz.Decl{Permission: authz.OnlineContent, NoAudit: true, Why: "audited in the service"}, s.httpExportSubmissions)
}

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func decode[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
	var in T
	if err := httpx.DecodeJSON(w, r, &in, 2<<20); err != nil {
		httpx.WriteError(w, r, err)
		return in, false
	}
	return in, true
}

func withID(w http.ResponseWriter, r *http.Request, fn func(context.Context, uuid.UUID)) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, errs.NotFound("not_found", "Not found."))
		return
	}
	fn(r.Context(), id)
}

func qint(r *http.Request, k string) int {
	n, _ := strconv.Atoi(r.URL.Query().Get(k))
	return n
}

type bulkInput struct {
	Action string      `json:"action"`
	IDs    []uuid.UUID `json:"ids"`
	Status string      `json:"status"`
}

// ---------- pages ----------

func (s *Service) httpPages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	out, err := s.Pages(r.Context(), PageFilter{Query: q.Get("q"), Visibility: q.Get("visibility"), Limit: qint(r, "limit"), Offset: qint(r, "offset")})
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCreatePage(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[PageInput](w, r)
	if !ok {
		return
	}
	p, err := s.SavePage(r.Context(), nil, in)
	respond(w, r, http.StatusCreated, p, err)
}

func (s *Service) httpPage(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		p, err := s.Page(ctx, id)
		respond(w, r, http.StatusOK, p, err)
	})
}

func (s *Service) httpUpdatePage(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		in, ok := decode[PageInput](w, r)
		if !ok {
			return
		}
		p, err := s.SavePage(ctx, &id, in)
		respond(w, r, http.StatusOK, p, err)
	})
}

func (s *Service) httpPagesBulk(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[bulkInput](w, r)
	if !ok {
		return
	}
	var err error
	switch in.Action {
	case "delete":
		err = s.DeletePages(r.Context(), in.IDs)
	case "show", "hide":
		err = s.SetPagesVisible(r.Context(), in.IDs, in.Action == "show")
	default:
		err = fieldErr("action", "invalid", "Unknown action.")
	}
	respond(w, r, http.StatusOK, map[string]any{"ok": true}, err)
}

// ---------- blogs & articles ----------

func (s *Service) httpBlogs(w http.ResponseWriter, r *http.Request) {
	out, err := s.Blogs(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpCreateBlog(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[BlogInput](w, r)
	if !ok {
		return
	}
	b, err := s.SaveBlog(r.Context(), nil, in)
	respond(w, r, http.StatusCreated, b, err)
}

func (s *Service) httpUpdateBlog(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		in, ok := decode[BlogInput](w, r)
		if !ok {
			return
		}
		b, err := s.SaveBlog(ctx, &id, in)
		respond(w, r, http.StatusOK, b, err)
	})
}

func (s *Service) httpDeleteBlog(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		if err := s.DeleteBlog(ctx, id); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func (s *Service) httpArticles(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := ArticleFilter{Query: q.Get("q"), Visibility: q.Get("visibility"), Limit: qint(r, "limit"), Offset: qint(r, "offset")}
	if id, err := uuid.Parse(q.Get("blog_id")); err == nil {
		f.BlogID = &id
	}
	out, err := s.Articles(r.Context(), f)
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCreateArticle(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[ArticleInput](w, r)
	if !ok {
		return
	}
	a, err := s.SaveArticle(r.Context(), nil, in)
	respond(w, r, http.StatusCreated, a, err)
}

func (s *Service) httpArticle(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		a, err := s.Article(ctx, id)
		respond(w, r, http.StatusOK, a, err)
	})
}

func (s *Service) httpUpdateArticle(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		in, ok := decode[ArticleInput](w, r)
		if !ok {
			return
		}
		a, err := s.SaveArticle(ctx, &id, in)
		respond(w, r, http.StatusOK, a, err)
	})
}

func (s *Service) httpArticlesBulk(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[bulkInput](w, r)
	if !ok {
		return
	}
	if in.Action != "delete" {
		httpx.WriteError(w, r, fieldErr("action", "invalid", "Unknown action."))
		return
	}
	respond(w, r, http.StatusOK, map[string]any{"ok": true}, s.DeleteArticles(r.Context(), in.IDs))
}

func (s *Service) httpComments(w http.ResponseWriter, r *http.Request) {
	out, total, err := s.Comments(r.Context(), r.URL.Query().Get("status"), qint(r, "limit"), qint(r, "offset"))
	respond(w, r, http.StatusOK, map[string]any{"data": out, "total": total}, err)
}

func (s *Service) httpModerate(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[bulkInput](w, r)
	if !ok {
		return
	}
	respond(w, r, http.StatusOK, map[string]any{"ok": true}, s.ModerateComments(r.Context(), in.IDs, in.Status))
}

// ---------- menus ----------

func (s *Service) httpMenus(w http.ResponseWriter, r *http.Request) {
	out, err := s.Menus(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpCreateMenu(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[MenuInput](w, r)
	if !ok {
		return
	}
	m, err := s.SaveMenu(r.Context(), nil, in)
	respond(w, r, http.StatusCreated, m, err)
}

func (s *Service) httpMenu(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		m, err := s.Menu(ctx, id)
		respond(w, r, http.StatusOK, m, err)
	})
}

func (s *Service) httpUpdateMenu(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		in, ok := decode[MenuInput](w, r)
		if !ok {
			return
		}
		m, err := s.SaveMenu(ctx, &id, in)
		respond(w, r, http.StatusOK, m, err)
	})
}

func (s *Service) httpDeleteMenu(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		if err := s.DeleteMenu(ctx, id); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// LinkTarget is one result in the link picker.
type LinkTarget struct {
	Type  string `json:"type"`
	Ref   string `json:"ref"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

// httpLinkTargets searches what a menu item (or button) can link to.
func (s *Service) httpLinkTargets(w http.ResponseWriter, r *http.Request) {
	typ, q := r.URL.Query().Get("type"), strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	out, err := s.LinkTargets(r.Context(), typ, q)
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) LinkTargets(ctx context.Context, typ, q string) ([]LinkTarget, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, err
	}
	return s.linkTargets(ctx, typ, q)
}

// fixedLinks are the picker's pages without a resource behind them.
var fixedLinks = []LinkTarget{
	{Type: "home", Title: "Home page", URL: "/"}, {Type: "catalog", Title: "All products", URL: "/collections/all"},
	{Type: "collections", Title: "All collections", URL: "/collections"}, {Type: "search", Title: "Search", URL: "/search"},
	{Type: "cart", Title: "Cart", URL: "/cart"}, {Type: "account", Title: "Customer account", URL: "/account"},
}

func (s *Service) linkTargets(ctx context.Context, typ, q string) ([]LinkTarget, error) {
	if typ == "fixed" {
		out := []LinkTarget{}
		for _, l := range fixedLinks {
			if q == "" || strings.Contains(strings.ToLower(l.Title), q) {
				out = append(out, l)
			}
		}
		return out, nil
	}
	like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(q) + "%"
	queries := map[string]string{
		"product":    `SELECT id::text, title, '/products/' || handle FROM products WHERE deleted_at IS NULL AND lower(title) LIKE $1 ORDER BY title LIMIT 25`,
		"collection": `SELECT id::text, title, '/collections/' || handle FROM collections WHERE lower(title) LIKE $1 ORDER BY title LIMIT 25`,
		"page":       `SELECT id::text, title, '/pages/' || handle FROM pages WHERE deleted_at IS NULL AND lower(title) LIKE $1 ORDER BY title LIMIT 25`,
		"blog":       `SELECT id::text, title, '/blogs/' || handle FROM blogs WHERE lower(title) LIKE $1 ORDER BY title LIMIT 25`,
		"article": `SELECT a.id::text, a.title, '/blogs/' || b.handle || '/' || a.handle FROM articles a JOIN blogs b ON b.store_id = a.store_id AND b.id = a.blog_id
			WHERE lower(a.title) LIKE $1 ORDER BY a.title LIMIT 25`,
		"custom_page": `SELECT replace(replace(f.path, 'custom_pages/', ''), '.liquid', ''), replace(replace(f.path, 'custom_pages/', ''), '.liquid', ''),
			'/custom/' || replace(replace(f.path, 'custom_pages/', ''), '.liquid', '')
			FROM theme_files f JOIN themes t ON t.store_id = f.store_id AND t.id = f.theme_id AND t.role = 'main'
			WHERE f.path LIKE 'custom_pages/%' AND lower(f.path) LIKE $1 ORDER BY f.path LIMIT 25`,
	}
	out := []LinkTarget{}
	if typ == "policy" {
		for _, k := range PolicyKinds {
			title := policyTitle(i18n.Default, k)
			if q == "" || strings.Contains(strings.ToLower(title), q) {
				out = append(out, LinkTarget{Type: "policy", Ref: k, Title: title, URL: "/policies/" + policyHandles[k]})
			}
		}
		return out, nil
	}
	sql, ok := queries[typ]
	if !ok {
		return nil, fieldErr("type", "invalid", "Unknown link type.")
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, sql, like)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t LinkTarget
			if err := rows.Scan(&t.Ref, &t.Title, &t.URL); err != nil {
				return err
			}
			t.Type = typ
			out = append(out, t)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) httpThemeTemplates(w http.ResponseWriter, r *http.Request) {
	out, err := s.ThemeTemplates(r.Context(), r.URL.Query().Get("type"))
	respond(w, r, http.StatusOK, out, err)
}

// ThemeTemplates lists the live theme's alternate templates for a resource
// (the editor's "Theme template" select): suffixes of
// templates/{type}.{suffix}.json|liquid, plus custom pages for pages.
func (s *Service) ThemeTemplates(ctx context.Context, typ string) (map[string][]string, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, err
	}
	if typ != "page" && typ != "blog" && typ != "article" {
		return nil, fieldErr("type", "invalid", "Unknown template type.")
	}
	out := map[string][]string{"suffixes": {}, "custom_pages": {}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT f.path FROM theme_files f JOIN themes t ON t.store_id = f.store_id AND t.id = f.theme_id AND t.role = 'main'
			WHERE f.path LIKE 'templates/' || $1 || '.%' OR f.path LIKE 'custom_pages/%' ORDER BY f.path`, typ)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			if name, ok := strings.CutPrefix(p, "custom_pages/"); ok {
				if typ == "page" {
					out["custom_pages"] = append(out["custom_pages"], strings.TrimSuffix(name, ".liquid"))
				}
				continue
			}
			base := strings.TrimSuffix(strings.TrimSuffix(p, ".json"), ".liquid") // templates/page.json is the default
			if name, ok := strings.CutPrefix(base, "templates/"+typ+"."); ok && name != "" && !strings.Contains(name, "/") {
				out["suffixes"] = append(out["suffixes"], name)
			}
		}
		return rows.Err()
	})
	return out, err
}

// ---------- redirects ----------

func (s *Service) httpRedirects(w http.ResponseWriter, r *http.Request) {
	out, err := s.Redirects(r.Context(), r.URL.Query().Get("q"), qint(r, "limit"), qint(r, "offset"))
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCreateRedirect(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[RedirectInput](w, r)
	if !ok {
		return
	}
	x, err := s.CreateRedirect(r.Context(), in)
	respond(w, r, http.StatusCreated, x, err)
}

func (s *Service) httpUpdateRedirect(w http.ResponseWriter, r *http.Request) {
	withID(w, r, func(ctx context.Context, id uuid.UUID) {
		in, ok := decode[RedirectInput](w, r)
		if !ok {
			return
		}
		x, err := s.UpdateRedirect(ctx, id, in)
		respond(w, r, http.StatusOK, x, err)
	})
}

func (s *Service) httpDeleteRedirects(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[bulkInput](w, r)
	if !ok {
		return
	}
	n, err := s.DeleteRedirects(r.Context(), in.IDs)
	respond(w, r, http.StatusOK, map[string]any{"deleted": n}, err)
}

func (s *Service) httpExportRedirects(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="redirects.csv"`)
	if err := s.ExportRedirects(r.Context(), w); err != nil {
		httpx.WriteError(w, r, err)
	}
}

func (s *Service) httpImportRedirects(w http.ResponseWriter, r *http.Request) {
	res, err := s.ImportRedirects(r.Context(), io.LimitReader(http.MaxBytesReader(w, r.Body, 10<<20), 10<<20))
	respond(w, r, http.StatusOK, res, err)
}

// ---------- policies, preferences, submissions ----------

func (s *Service) httpPolicies(w http.ResponseWriter, r *http.Request) {
	out, err := s.Policies(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[PolicyInput](w, r)
	if !ok {
		return
	}
	p, err := s.UpdatePolicy(r.Context(), chi.URLParam(r, "kind"), in)
	respond(w, r, http.StatusOK, p, err)
}

func (s *Service) httpPrefs(w http.ResponseWriter, r *http.Request) {
	p, err := s.Preferences(r.Context())
	respond(w, r, http.StatusOK, p, err)
}

func (s *Service) httpUpdatePrefs(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[PreferencesInput](w, r)
	if !ok {
		return
	}
	p, err := s.UpdatePreferences(r.Context(), in)
	respond(w, r, http.StatusOK, p, err)
}

func (s *Service) httpSubmissions(w http.ResponseWriter, r *http.Request) {
	out, err := s.Submissions(r.Context(), r.URL.Query().Get("spam") == "true", qint(r, "limit"), qint(r, "offset"))
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpMarkSubmissions(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[bulkInput](w, r)
	if !ok {
		return
	}
	respond(w, r, http.StatusOK, map[string]any{"ok": true}, s.MarkSubmissions(r.Context(), in.IDs, in.Action))
}

func (s *Service) httpExportSubmissions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="form-submissions.csv"`)
	if err := s.ExportSubmissions(r.Context(), w); err != nil {
		httpx.WriteError(w, r, err)
	}
}
