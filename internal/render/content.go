package render

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// SetContent wires module 21 (storefront comments and contact forms).
func (r *Renderer) SetContent(c *content.Service) { r.content = c }

func (r *Renderer) contentRoutes(rt chi.Router) {
	rt.Get("/pages/{handle}", r.page("page", r.prepPage))
	rt.Get("/blogs/{blog}/tagged/{tag}", r.page("blog", r.prepBlog))
	rt.Get("/blogs/{blog}/{article}", r.page("article", r.prepArticle))
	rt.Post("/blogs/{blog}/{article}/comments", r.httpComment)
	rt.Get("/policies/{handle}", r.page("policy", r.prepPolicy))
}

// ---------- drops ----------

func (l *loader) pageObj(id uuid.UUID, title, handle, body, suffix, author, seoTitle, seoDesc string, published *time.Time) *Obj {
	if t := l.one("page", id.String()); t != nil {
		title, body, seoTitle, seoDesc = or(t, "title", title), or(t, "body_html", body), or(t, "seo_title", seoTitle), or(t, "seo_description", seoDesc)
		handle = l.handleFor(t, handle)
	}
	o := newObj("page", title, map[string]any{"id": id.String(), "title": title, "handle": handle, "url": l.localURL(storelinks.PagePath(handle)),
		"content": html(body), "author": author, "published_at": published, "template_suffix": suffix, "seo_title": seoTitle,
		"seo_description": seoDesc})
	o.lazy = func(k string) (any, bool) {
		if k == "metafields" {
			return l.metafields("page", id), true
		}
		return nil, false
	}
	return o
}

const pageSQL = `SELECT id, title, handle, body_html, template_suffix, author, seo_title, seo_description, published_at, custom_page_name
	FROM pages WHERE deleted_at IS NULL AND published_at IS NOT NULL AND published_at <= now()`

func (l *loader) pageByHandle(handle string) (*Obj, string, error) {
	var id uuid.UUID
	var title, h, body, suffix, author, st, sd, custom string
	var pub *time.Time
	where, arg := ` AND handle = $1`, any(handle)
	if rid, ok := l.resourceByHandle("page", handle); ok {
		where, arg = ` AND id = $1::uuid`, rid
	}
	err := l.tx.QueryRow(l.ctx, pageSQL+where, arg).Scan(&id, &title, &h, &body, &suffix, &author, &st, &sd, &pub, &custom)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return l.pageObj(id, title, h, body, suffix, author, st, sd, pub), custom, nil
}

type blogRow struct {
	id                       uuid.UUID
	title, handle, comments  string
	suffix, seoTitle, seoDsc string
}

func (l *loader) blogByHandle(handle string) (*blogRow, error) {
	var b blogRow
	where, arg := `handle = $1`, any(handle)
	if id, ok := l.resourceByHandle("blog", handle); ok {
		where, arg = `id = $1::uuid`, id
	}
	err := l.tx.QueryRow(l.ctx, `SELECT id, title, handle, comments, template_suffix, seo_title, seo_description FROM blogs WHERE `+where, arg).
		Scan(&b.id, &b.title, &b.handle, &b.comments, &b.suffix, &b.seoTitle, &b.seoDsc)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err == nil {
		if t := l.one("blog", b.id.String()); t != nil {
			b.title, b.seoTitle, b.seoDsc = or(t, "title", b.title), or(t, "seo_title", b.seoTitle), or(t, "seo_description", b.seoDsc)
			b.handle = l.handleFor(t, b.handle)
		}
	}
	return &b, err
}

const articleSQL = `SELECT a.id, a.title, a.handle, a.author, a.body_html, a.summary_html, a.image_asset_id, a.image_alt, a.tags, a.published_at,
	a.created_at, a.updated_at, a.template_suffix, a.seo_title, a.seo_description,
	(SELECT count(*) FROM comments c WHERE c.store_id = a.store_id AND c.article_id = a.id AND c.status = 'published')
	FROM articles a WHERE a.published_at IS NOT NULL AND a.published_at <= now()`

type articleRow struct {
	id                                                        uuid.UUID
	title, handle, author, body, summary, alt, suffix, st, sd string
	img                                                       *uuid.UUID
	tags                                                      []string
	pub                                                       *time.Time
	created, updated                                          time.Time
	comments                                                  int
}

func (l *loader) scanArticles(b *blogRow, rows pgx.Rows) ([]any, error) {
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (articleRow, error) {
		var a articleRow
		return a, r.Scan(&a.id, &a.title, &a.handle, &a.author, &a.body, &a.summary, &a.img, &a.alt, &a.tags, &a.pub, &a.created, &a.updated,
			&a.suffix, &a.st, &a.sd, &a.comments)
	})
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(list))
	for i, a := range list {
		ids[i] = a.id.String()
	}
	trs := l.tr("article", ids...)
	var out []any
	for _, a := range list {
		id, title, handle, author, body, summary, alt, suffix, st, sd := a.id, a.title, a.handle, a.author, a.body, a.summary, a.alt, a.suffix, a.st, a.sd
		img, tags, pub, created, updated, comments := a.img, a.tags, a.pub, a.created, a.updated, a.comments
		if t := trs[id.String()]; t != nil {
			title, body, summary, alt = or(t, "title", title), or(t, "body_html", body), or(t, "summary_html", summary), or(t, "image_alt", alt)
			st, sd = or(t, "seo_title", st), or(t, "seo_description", sd)
			handle = l.handleFor(t, handle)
		}
		url := l.localURL(storelinks.ArticlePath(b.handle, handle))
		o := newObj("article", title, map[string]any{"id": id.String(), "title": title, "handle": handle, "url": url, "author": author,
			"content": html(body), "excerpt": html(summary), "tags": tags, "published_at": pub, "created_at": created, "updated_at": updated,
			"template_suffix": suffix, "comments_count": comments, "comments_enabled?": b.comments != "disabled",
			"moderated?": b.comments == "moderated", "comment_post_url": url + "/comments", "seo_title": st, "seo_description": sd,
			"user": map[string]any{"name": author, "first_name": author}, "blog_handle": b.handle})
		if summary != "" {
			o.Set("excerpt_or_content", html(summary))
		} else {
			o.Set("excerpt_or_content", html(body))
		}
		if img != nil {
			if im := l.imageObj(*img, alt, 1); im != nil {
				o.Set("image", im)
			}
		}
		aid := id
		o.lazy = func(k string) (any, bool) {
			switch k {
			case "comments":
				items, _ := l.commentsPage(aid, 0, 50)
				return items, true
			case "metafields":
				return l.metafields("article", aid), true
			}
			return nil, false
		}
		o.page = func(k string, offset, limit int) ([]any, int) {
			if k != "comments" {
				return nil, 0
			}
			return l.commentsPage(aid, offset, limit)
		}
		out = append(out, o)
	}
	return nonNil(out), rows.Err()
}

func (l *loader) commentsPage(articleID uuid.UUID, offset, limit int) ([]any, int) {
	var total int
	_ = l.tx.QueryRow(l.ctx, `SELECT count(*) FROM comments WHERE article_id = $1 AND status = 'published'`, articleID).Scan(&total)
	rows, err := l.tx.Query(l.ctx, `SELECT id, author, body, created_at FROM comments WHERE article_id = $1 AND status = 'published'
		ORDER BY created_at OFFSET $2 LIMIT $3`, articleID, offset, limit)
	if err != nil {
		l.st.logErr("comments", err)
		return []any{}, 0
	}
	defer rows.Close()
	var out []any
	for rows.Next() {
		var id uuid.UUID
		var author, body string
		var at time.Time
		if rows.Scan(&id, &author, &body, &at) != nil {
			break
		}
		out = append(out, newObj("comment", body, map[string]any{"id": id.String(), "author": author, "content": body, "created_at": at,
			"status": "published"}))
	}
	return nonNil(out), total
}

func (l *loader) blogObj(b *blogRow, tag string) *Obj {
	o := newObj("blog", b.title, map[string]any{"id": b.id.String(), "title": b.title, "handle": b.handle, "url": l.localURL(storelinks.BlogPath(b.handle)),
		"comments_enabled?": b.comments != "disabled", "moderated?": b.comments == "moderated", "template_suffix": b.suffix,
		"current_tag": nilIfEmpty(tag), "seo_title": b.seoTitle, "seo_description": b.seoDsc})
	where := ` AND a.blog_id = $1`
	args := []any{b.id}
	if tag != "" {
		// The URL has the tag's handle (/tagged/summer-sale for "Summer Sale").
		matches := []string{tag}
		if rows, err := l.tx.Query(l.ctx, `SELECT DISTINCT t FROM articles a, unnest(a.tags) t WHERE a.blog_id = $1`, b.id); err == nil {
			all, _ := pgx.CollectRows(rows, pgx.RowTo[string])
			for _, t := range all {
				if handleize(t) == handleize(tag) {
					matches = append(matches, t)
				}
			}
		}
		where += ` AND a.tags && $2::text[]`
		args = append(args, matches)
	}
	o.page = func(k string, offset, limit int) ([]any, int) {
		if k != "articles" {
			return nil, 0
		}
		var total int
		_ = l.tx.QueryRow(l.ctx, `SELECT count(*) FROM (`+articleSQL+where+`) x`, args...).Scan(&total)
		q := articleSQL + where + fmt.Sprintf(` ORDER BY a.published_at DESC, a.id OFFSET %d LIMIT %d`, offset, limit)
		rows, err := l.tx.Query(l.ctx, q, args...)
		if err != nil {
			l.st.logErr("blog.articles", err)
			return []any{}, 0
		}
		items, err := l.scanArticles(b, rows)
		if err != nil {
			l.st.logErr("blog.articles", err)
		}
		return items, total
	}
	o.lazy = func(k string) (any, bool) {
		switch k {
		case "articles":
			items, _ := o.page("articles", 0, 50)
			return items, true
		case "articles_count":
			_, n := o.page("articles", 0, 1)
			return n, true
		case "all_tags":
			rows, err := l.tx.Query(l.ctx, `SELECT DISTINCT t FROM articles a, unnest(a.tags) t WHERE a.blog_id = $1 AND a.published_at <= now() ORDER BY t`, b.id)
			if err != nil {
				return []any{}, true
			}
			tags, _ := pgx.CollectRows(rows, pgx.RowTo[string])
			return list(tags), true
		}
		return nil, false
	}
	return o
}

func (l *loader) articleByHandle(b *blogRow, handle string) (*Obj, error) {
	where, arg := ` AND a.blog_id = $1 AND a.handle = $2`, any(handle)
	if id, ok := l.resourceByHandle("article", handle); ok {
		where, arg = ` AND a.blog_id = $1 AND a.id = $2::uuid`, id
	}
	rows, err := l.tx.Query(l.ctx, articleSQL+where, b.id, arg)
	if err != nil {
		return nil, err
	}
	items, err := l.scanArticles(b, rows)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return items[0].(*Obj), nil
}

// linklists from Online Store > Navigation; stores without menus get the
// generated ones.
func (l *loader) contentLinklists() map[string]any {
	menus, err := content.StorefrontMenus(l.ctx, l.tx)
	if err != nil {
		l.st.logErr("menus", err)
	}
	out := l.linklists()
	path := l.st.path()
	var t map[string]string // the menu being converted's translations
	var conv func(items []content.MenuItem) ([]any, bool)
	conv = func(items []content.MenuItem) ([]any, bool) {
		links := make([]any, 0, len(items))
		anyActive := false
		for _, it := range items {
			children, childActive := conv(it.Items)
			href := it.Href
			if href != "" && strings.HasPrefix(href, "/") && l.st.rootURL() != "" {
				href = l.st.rootURL() + href
			}
			active := it.Href == path || (it.Href != "/" && it.Href != "#" && strings.HasPrefix(path, it.Href+"/"))
			levels := 0
			if len(children) > 0 {
				levels = 1
				for _, c := range children {
					if n, _ := c.(*Obj).Get("levels").(int); n+1 > levels {
						levels = n + 1
					}
				}
			}
			title := or(t, "item:"+it.ID, it.Title)
			links = append(links, newObj("link", title, map[string]any{"title": title, "url": href, "links": nonNil(children),
				"active": active, "current": it.Href == path, "child_active": childActive, "child_current": childActive, "levels": levels,
				"type": it.Type + "_link", "handle": handleize(it.Title)}))
			anyActive = anyActive || active || childActive
		}
		return nonNil(links), anyActive
	}
	ids := make([]string, len(menus))
	for i, m := range menus {
		ids[i] = m.ID.String()
	}
	trs := l.tr("menu", ids...)
	for _, m := range menus {
		t = trs[m.ID.String()]
		links, _ := conv(m.Items)
		title := or(t, "title", m.Title)
		out[m.Handle] = newObj("linklist", title, map[string]any{"handle": m.Handle, "title": title, "links": links, "levels": 3})
	}
	return out
}

// ---------- pages ----------

func (r *Renderer) prepPage(st *state, w http.ResponseWriter) (int, error) {
	p, custom, err := st.l.pageByHandle(chi.URLParam(st.req, "handle"))
	if err != nil {
		return 0, err
	}
	if p == nil {
		return r.prep404(st, w)
	}
	st.globals["page"] = p
	st.templateSuffix = p.Str("template_suffix")
	if custom != "" && st.c.has("custom_pages/"+custom+".liquid") {
		st.templateName = "custom_pages/" + custom + ".liquid" // 18 §6: a page shown through a custom page
		st.globals["custom_page"] = newObj("custom_page", p.Str("title"), map[string]any{"name": custom, "title": p.Str("title"),
			"url": p.Str("url"), "settings": st.l.settingsObj(st.c.schema("custom_pages/"+custom+".liquid").Settings, nil)})
	}
	st.globals["page_title"] = firstNonEmpty(p.Str("seo_title"), p.Str("title"))
	st.globals["page_description"] = firstNonEmpty(p.Str("seo_description"), metaDescription(stripTags(str(p.Get("content")))))
	st.globals["canonical_url"] = st.origin() + p.Str("url")
	return 0, nil
}

// ---------- blogs ----------

func (r *Renderer) prepBlog(st *state, w http.ResponseWriter) (int, error) {
	b, err := st.l.blogByHandle(chi.URLParam(st.req, "blog"))
	if err != nil {
		return 0, err
	}
	if b == nil {
		return r.prep404(st, w)
	}
	tag := chi.URLParam(st.req, "tag")
	if tag != "" {
		tag, _ = url.PathUnescape(tag)
	}
	o := st.l.blogObj(b, tag)
	st.globals["blog"] = o
	st.globals["current_tags"] = nonNil(map[bool][]any{true: {tag}, false: nil}[tag != ""])
	st.templateSuffix = b.suffix
	st.globals["page_title"] = firstNonEmpty(b.seoTitle, b.title)
	st.globals["page_description"] = b.seoDsc
	st.globals["canonical_url"] = st.origin() + storelinks.BlogPath(b.handle)
	return 0, nil
}

func (r *Renderer) prepArticle(st *state, w http.ResponseWriter) (int, error) {
	if strings.HasSuffix(chi.URLParam(st.req, "blog"), ".atom") {
		return r.prep404(st, w)
	}
	b, err := st.l.blogByHandle(chi.URLParam(st.req, "blog"))
	if err != nil {
		return 0, err
	}
	if b == nil {
		return r.prep404(st, w)
	}
	a, err := st.l.articleByHandle(b, chi.URLParam(st.req, "article"))
	if err != nil {
		return 0, err
	}
	if a == nil {
		return r.prep404(st, w)
	}
	st.globals["blog"] = st.l.blogObj(b, "")
	st.globals["article"] = a
	st.templateSuffix = a.Str("template_suffix")
	st.globals["page_title"] = firstNonEmpty(a.Str("seo_title"), a.Str("title"))
	st.globals["page_description"] = firstNonEmpty(a.Str("seo_description"), metaDescription(stripTags(str(a.Get("excerpt_or_content")))))
	st.globals["canonical_url"] = st.origin() + a.Str("url")
	if img := a.Get("image"); img != nil {
		st.globals["page_image"] = img
	}
	return 0, nil
}

// httpComment posts a comment from the theme's new_comment form.
func (r *Renderer) httpComment(w http.ResponseWriter, req *http.Request) {
	sc, ok := tenancy.FromContext(req.Context())
	if !ok || r.content == nil {
		http.NotFound(w, req)
		return
	}
	back := storelinks.ArticlePath(chi.URLParam(req, "blog"), chi.URLParam(req, "article"))
	if r.limiter != nil {
		key := "sf_comment:" + sc.ID.String() + ":" + httpx.ClientIP(req, r.cfg.IPSource).String()
		if res, err := r.limiter.Allow(req.Context(), key, ratelimit.PerMinute(3, 3)); err == nil && !res.Allowed {
			http.Redirect(w, req, back+"?form_type=new_comment&comment_error=rate#comments", http.StatusSeeOther)
			return
		}
	}
	req.Body = http.MaxBytesReader(w, req.Body, 32<<10)
	if err := req.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	ctx := req.Context()
	var status string
	err := r.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		var aid uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT a.id FROM articles a JOIN blogs b ON b.store_id = a.store_id AND b.id = a.blog_id
			WHERE b.handle = $1 AND a.handle = $2`, chi.URLParam(req, "blog"), chi.URLParam(req, "article")).Scan(&aid); err != nil {
			return err
		}
		var err error
		status, err = r.content.PostComment(ctx, tx, aid, content.CommentInput{Author: req.PostForm.Get("comment[author]"),
			Email: req.PostForm.Get("comment[email]"), Body: req.PostForm.Get("comment[body]"), Honey: req.PostForm.Get("comment[website]"),
			IP: httpx.ClientIP(req, r.cfg.IPSource), UA: req.UserAgent()})
		return err
	})
	q := "?form_type=new_comment&contact_posted=true&comment_status=" + url.QueryEscape(status) + "#comments"
	if err != nil {
		q = "?form_type=new_comment&comment_error=1#comments"
	}
	http.Redirect(w, req, back+q, http.StatusSeeOther) //nolint:gosec // same-store path built from route params
}

// ---------- atom feed ----------

type atomFeed struct {
	XMLName xml.Name    `xml:"feed"`
	NS      string      `xml:"xmlns,attr"`
	ID      string      `xml:"id"`
	Title   string      `xml:"title"`
	Updated string      `xml:"updated"`
	Link    []atomLink  `xml:"link"`
	Entries []atomEntry `xml:"entry"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr,omitempty"`
	Href string `xml:"href,attr"`
	Type string `xml:"type,attr,omitempty"`
}

type atomEntry struct {
	ID      string   `xml:"id"`
	Title   string   `xml:"title"`
	Updated string   `xml:"updated"`
	Link    atomLink `xml:"link"`
	Author  struct {
		Name string `xml:"name"`
	} `xml:"author"`
	Summary struct {
		Type string `xml:"type,attr"`
		Body string `xml:",chardata"`
	} `xml:"summary"`
}

// httpAtom serves /blogs/{blog}.atom.
func (r *Renderer) httpAtom(w http.ResponseWriter, req *http.Request, handle string) {
	r.seoState(w, req, func(st *state) ([]byte, error) {
		if !st.public() {
			return nil, nil
		}
		b, err := st.l.blogByHandle(handle)
		if err != nil || b == nil {
			return nil, err
		}
		items, _ := st.l.blogObj(b, "").page("articles", 0, 50)
		f := atomFeed{NS: "http://www.w3.org/2005/Atom", ID: st.origin() + storelinks.BlogPath(b.handle), Title: st.sc.Name + " — " + b.title,
			Updated: time.Now().UTC().Format(time.RFC3339),
			Link:    []atomLink{{Rel: "alternate", Type: "text/html", Href: st.origin() + storelinks.BlogPath(b.handle)}, {Rel: "self", Href: st.origin() + storelinks.BlogPath(b.handle) + ".atom"}}}
		for _, it := range items {
			a := it.(*Obj)
			e := atomEntry{ID: st.origin() + a.Str("url"), Title: a.Str("title"), Link: atomLink{Rel: "alternate", Type: "text/html", Href: st.origin() + a.Str("url")}}
			if t, ok := a.Get("updated_at").(time.Time); ok {
				e.Updated = t.UTC().Format(time.RFC3339)
			}
			e.Author.Name = a.Str("author")
			e.Summary.Type = "html"
			e.Summary.Body = str(a.Get("excerpt_or_content"))
			f.Entries = append(f.Entries, e)
		}
		return marshalXML(f)
	})
}

// ---------- policies ----------

func (r *Renderer) prepPolicy(st *state, w http.ResponseWriter) (int, error) {
	kind, ok := content.PolicyKindByHandle(chi.URLParam(st.req, "handle"))
	if !ok {
		return r.prep404(st, w)
	}
	var title, body string
	err := st.tx.QueryRow(st.ctx, `SELECT title, body_html FROM policies WHERE kind = $1`, kind).Scan(&title, &body)
	if errors.Is(err, pgx.ErrNoRows) || strings.TrimSpace(body) == "" {
		return r.prep404(st, w)
	}
	if err != nil {
		return 0, err
	}
	// Policies use the theme's layout with built-in markup, as on Sooquna.
	st.policyHTML = `<div class="sooquna-policy__container page-width page-width--narrow section"><div class="sooquna-policy__title"><h1 class="h1">` +
		esc(title) + `</h1></div><div class="sooquna-policy__body"><div class="rte">` + body + `</div></div></div>`
	st.globals["page_title"] = title
	st.globals["canonical_url"] = st.origin() + "/policies/" + content.PolicyHandle(kind)
	return 0, nil
}

func (l *loader) policies() []any {
	rows, err := l.tx.Query(l.ctx, `SELECT kind, title, body_html FROM policies WHERE body_html <> '' ORDER BY kind`)
	if err != nil {
		return []any{}
	}
	type pol struct{ k, t, b string }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pol, error) {
		var x pol
		return x, r.Scan(&x.k, &x.t, &x.b)
	})
	if err != nil {
		return []any{}
	}
	kinds := make([]string, len(list))
	for i, x := range list {
		kinds[i] = x.k
	}
	trs := l.tr("policy", kinds...)
	var out []any
	for _, x := range list {
		k, t, b := x.k, x.t, x.b
		if tr := trs[k]; tr != nil {
			t, b = or(tr, "title", t), or(tr, "body_html", b)
		}
		out = append(out, newObj("policy", t, map[string]any{"title": t, "body": html(b), "url": l.localURL("/policies/" + content.PolicyHandle(k)),
			"handle": content.PolicyHandle(k), "kind": k}))
	}
	return nonNil(out)
}

// ---------- redirects & metaobject pages (on 404) ----------

// notFound runs before the 404 page: URL redirects (21 §4), then
// renderable metaobject pages (/{type}/{handle}, 21 §8).
func (r *Renderer) notFound(st *state, w http.ResponseWriter) (bool, error) {
	if target, kind, ok := content.LookupRedirect(st.ctx, st.tx, st.req.URL.Path, st.req.URL.RawQuery, false); ok {
		if strings.HasPrefix(target, "/") && st.rootURL() != "" {
			target = st.rootURL() + target
		}
		http.Redirect(w, st.req, target, kind) //nolint:gosec // the merchant's own redirect
		return true, nil
	}
	parts := strings.Split(strings.Trim(st.req.URL.Path, "/"), "/")
	if len(parts) != 2 || !snippetName.MatchString(parts[1]) {
		return false, nil
	}
	typ := strings.ReplaceAll(parts[0], "-", "_")
	tpl := st.templatePath("metaobject/"+typ, "")
	if tpl == "" {
		return false, nil
	}
	var id uuid.UUID
	var raw []byte
	var name string
	err := st.tx.QueryRow(st.ctx, `SELECT m.id, m.fields, coalesce(m.fields ->> d.display_name_field, m.handle) FROM metaobjects m
		JOIN metaobject_definitions d ON d.store_id = m.store_id AND d.id = m.definition_id
		WHERE m.type = $1 AND m.handle = $2 AND m.status = 'active' AND coalesce((d.capabilities ->> 'renderable')::boolean, false)`, typ, parts[1]).
		Scan(&id, &raw, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	mo := newObj("metaobject", name, map[string]any{"id": id.String(), "handle": parts[1], "type": typ, "url": st.req.URL.Path})
	for k, v := range fields {
		mo.Set(k, newObj("metaobject_field", fmt.Sprint(v), map[string]any{"value": v}))
	}
	st.globals["metaobject"] = mo
	st.pageType, st.templateName = "metaobject", "metaobject/"+typ
	st.globals["page_title"] = name
	return false, nil
}

// builtinTemplates render plainly when a theme has no template for them
// (themes installed before the content pages existed, or uploads without
// them), so merchants' pages never break.
var builtinTemplates = map[string]bool{"page": true, "blog": true, "article": true}

func (st *state) builtinTemplate() string {
	obj := func(k string) *Obj { o, _ := st.globals[k].(*Obj); return o }
	var b strings.Builder
	b.WriteString(`<div class="page-width page-width--narrow section">`)
	switch st.templateName {
	case "page":
		if p := obj("page"); p != nil {
			b.WriteString(`<h1 class="h1">` + esc(p.Str("title")) + `</h1><div class="rte">` + str(p.Get("content")) + `</div>`)
		}
	case "article":
		if a := obj("article"); a != nil {
			b.WriteString(`<article><h1 class="h1">` + esc(a.Str("title")) + `</h1><div class="rte">` + str(a.Get("content")) + `</div></article>`)
		}
	case "blog":
		if bl := obj("blog"); bl != nil {
			b.WriteString(`<h1 class="h1">` + esc(bl.Str("title")) + `</h1><ul class="builtin-articles">`)
			items, _ := bl.page("articles", 0, 50)
			for _, it := range items {
				if a, ok := it.(*Obj); ok {
					b.WriteString(`<li><a href="` + esc(a.Str("url")) + `">` + esc(a.Str("title")) + `</a></li>`)
				}
			}
			b.WriteString(`</ul>`)
		}
	}
	b.WriteString(`</div>`)
	return b.String()
}
