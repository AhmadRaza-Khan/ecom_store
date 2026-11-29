package render

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Sitemaps (specs 17 §6): an index plus one file per resource type,
// paginated at 50,000 URLs, with hreflang alternates for every storefront
// language. Generated on request and cached until the store changes.
const sitemapPage = 50_000

type urlEntry struct {
	Loc        string    `xml:"loc"`
	LastMod    string    `xml:"lastmod,omitempty"`
	Alternates []altLink `xml:"xhtml:link,omitempty"`
	Image      *imgEntry `xml:"image:image,omitempty"`
}

type altLink struct {
	Rel      string `xml:"rel,attr"`
	Hreflang string `xml:"hreflang,attr"`
	Href     string `xml:"href,attr"`
}

type imgEntry struct {
	Loc   string `xml:"image:loc"`
	Title string `xml:"image:title,omitempty"`
}

type urlSet struct {
	XMLName xml.Name   `xml:"urlset"`
	NS      string     `xml:"xmlns,attr"`
	Xhtml   string     `xml:"xmlns:xhtml,attr"`
	Image   string     `xml:"xmlns:image,attr"`
	URLs    []urlEntry `xml:"url"`
}

type sitemapRef struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod,omitempty"`
}

type sitemapIndex struct {
	XMLName  xml.Name     `xml:"sitemapindex"`
	NS       string       `xml:"xmlns,attr"`
	Sitemaps []sitemapRef `xml:"sitemap"`
}

func (r *Renderer) seoRoutes(rt chi.Router) {
	rt.Get("/sitemap.xml", r.httpSitemapIndex)
	rt.Get("/sitemap_{kind}_{n}.xml", r.httpSitemap)
	rt.Get("/robots.txt", r.httpRobots)
}

// sitemapState opens a render state for SEO endpoints; ok=false when the
// storefront isn't public (password, paused): then there's nothing to list.
func (r *Renderer) seoState(w http.ResponseWriter, req *http.Request, fn func(st *state) ([]byte, error)) {
	sc, ok := tenancy.FromContext(req.Context())
	if !ok {
		http.NotFound(w, req)
		return
	}
	ctx := req.Context()
	key := ""
	if r.rc != nil {
		if k, err := cache.ForStore(sc.ID).Versioned(ctx, r.rc, "seo", req.Host, req.URL.Path); err == nil {
			key = k
			if b, err := r.rc.Get(ctx, key).Bytes(); err == nil {
				writeXMLish(w, req, b)
				return
			}
		}
	}
	var out []byte
	err := r.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		st, err := r.newState(ctx, tx, req, sc, w)
		if err != nil {
			return err
		}
		defer st.close(ctx)
		st.globals = map[string]any{}
		out, err = fn(st)
		return err
	})
	if err != nil {
		r.log.WarnContext(ctx, "seo file failed", "store", sc.Handle, "path", req.URL.Path, "error", err)
		http.Error(w, "unavailable", http.StatusInternalServerError)
		return
	}
	if out == nil {
		http.NotFound(w, req)
		return
	}
	if key != "" {
		_ = r.rc.Set(context.WithoutCancel(ctx), key, out, time.Hour).Err()
	}
	writeXMLish(w, req, out)
}

func writeXMLish(w http.ResponseWriter, req *http.Request, b []byte) {
	ctype := "application/xml; charset=utf-8"
	switch {
	case strings.HasSuffix(req.URL.Path, ".txt"):
		ctype = "text/plain; charset=utf-8"
	case strings.HasSuffix(req.URL.Path, ".atom"):
		ctype = "application/atom+xml; charset=utf-8"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=0, s-maxage=3600")
	_, _ = w.Write(b)
}

// public: listed in search engines (open, launched, live theme).
func (st *state) public() bool {
	return st.sc.StorefrontMode() == tenancy.StorefrontOpen && !st.shopSettings().passwordProtected
}

type sitemapCounts struct{ products, collections int }

func (st *state) sitemapCounts() (sitemapCounts, error) {
	var c sitemapCounts
	if err := st.tx.QueryRow(st.ctx, `SELECT count(*) FROM products p WHERE `+publishedProduct).Scan(&c.products); err != nil {
		return c, err
	}
	err := st.tx.QueryRow(st.ctx, `SELECT count(*) FROM collections c WHERE `+publishedCollection).Scan(&c.collections)
	return c, err
}

func (r *Renderer) httpSitemapIndex(w http.ResponseWriter, req *http.Request) {
	r.seoState(w, req, func(st *state) ([]byte, error) {
		if !st.public() {
			return nil, nil
		}
		counts, err := st.sitemapCounts()
		if err != nil {
			return nil, err
		}
		idx := sitemapIndex{NS: "http://www.sitemaps.org/schemas/sitemap/0.9"}
		add := func(kind string, n int) {
			for i := 1; i == 1 || (i-1)*sitemapPage < n; i++ {
				idx.Sitemaps = append(idx.Sitemaps, sitemapRef{Loc: fmt.Sprintf("%s/sitemap_%s_%d.xml", st.origin(), kind, i)})
			}
		}
		add("products", counts.products)
		add("collections", counts.collections)
		add("pages", 1)
		return marshalXML(idx)
	})
}

func (r *Renderer) httpSitemap(w http.ResponseWriter, req *http.Request) {
	kind := chi.URLParam(req, "kind")
	n, err := strconv.Atoi(chi.URLParam(req, "n"))
	if err != nil || n < 1 || (kind != "products" && kind != "collections" && kind != "pages") {
		http.NotFound(w, req)
		return
	}
	r.seoState(w, req, func(st *state) ([]byte, error) {
		if !st.public() {
			return nil, nil
		}
		set := urlSet{NS: "http://www.sitemaps.org/schemas/sitemap/0.9", Xhtml: "http://www.w3.org/1999/xhtml",
			Image: "http://www.google.com/schemas/sitemap-image/1.1"}
		langs := st.languages()
		entry := func(path string, mod *time.Time) urlEntry {
			e := urlEntry{Loc: st.origin() + path}
			if mod != nil {
				e.LastMod = mod.UTC().Format(time.RFC3339)
			}
			if len(langs) > 1 {
				for _, l := range langs {
					prefix := ""
					if l != st.primaryLang() {
						prefix = "/" + l.(string)
					}
					e.Alternates = append(e.Alternates, altLink{Rel: "alternate", Hreflang: l.(string), Href: st.origin() + prefix + path})
				}
			}
			return e
		}
		offset := (n - 1) * sitemapPage
		switch kind {
		case "products":
			rows, err := st.tx.Query(st.ctx, `SELECT p.id, p.handle, p.title, p.updated_at,
				(SELECT pm.asset_id FROM product_media pm WHERE pm.store_id = p.store_id AND pm.product_id = p.id AND pm.asset_id IS NOT NULL ORDER BY pm.position LIMIT 1)
				FROM products p WHERE `+publishedProduct+` ORDER BY p.created_at, p.id OFFSET $1 LIMIT $2`, offset, sitemapPage)
			if err != nil {
				return nil, err
			}
			type prow struct {
				id            uuid.UUID
				handle, title string
				mod           time.Time
				asset         *uuid.UUID
			}
			list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (prow, error) {
				var p prow
				return p, r.Scan(&p.id, &p.handle, &p.title, &p.mod, &p.asset)
			})
			if err != nil {
				return nil, err
			}
			var assets []uuid.UUID
			for _, p := range list {
				if p.asset != nil {
					assets = append(assets, *p.asset)
				}
			}
			if err := st.l.loadAssets(assets); err != nil {
				return nil, err
			}
			for _, p := range list {
				e := entry(storelinks.ProductPath(p.handle), &p.mod)
				if p.asset != nil {
					if a, ok := st.l.assets[*p.asset]; ok && a.URL != "" {
						e.Image = &imgEntry{Loc: a.URL, Title: p.title}
					}
				}
				set.URLs = append(set.URLs, e)
			}
		case "collections":
			rows, err := st.tx.Query(st.ctx, `SELECT c.handle, c.updated_at FROM collections c WHERE `+publishedCollection+`
				ORDER BY c.created_at, c.id OFFSET $1 LIMIT $2`, offset, sitemapPage)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			for rows.Next() {
				var h string
				var mod time.Time
				if err := rows.Scan(&h, &mod); err != nil {
					return nil, err
				}
				set.URLs = append(set.URLs, entry(storelinks.CollectionPath(h), &mod))
			}
		case "pages":
			if n > 1 {
				return nil, nil
			}
			set.URLs = append(set.URLs, entry("/", nil), entry("/collections", nil), entry("/collections/all", nil))
			rows, err := st.tx.Query(st.ctx, `SELECT '/pages/' || handle, updated_at FROM pages WHERE deleted_at IS NULL AND published_at <= now()
				UNION ALL SELECT '/blogs/' || handle, updated_at FROM blogs
				UNION ALL SELECT '/blogs/' || b.handle || '/' || a.handle, a.updated_at FROM articles a JOIN blogs b ON b.store_id = a.store_id AND b.id = a.blog_id
				  WHERE a.published_at <= now()
				UNION ALL SELECT '/policies/' || kind, updated_at FROM policies WHERE body_html <> '' LIMIT 45000`)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var p string
				var mod time.Time
				if err := rows.Scan(&p, &mod); err != nil {
					rows.Close()
					return nil, err
				}
				if k, ok := strings.CutPrefix(p, "/policies/"); ok {
					p = "/policies/" + content.PolicyHandle(k)
				}
				set.URLs = append(set.URLs, entry(p, &mod))
			}
			rows.Close()
			for p := range st.c.files {
				if name, ok := strings.CutPrefix(p, "custom_pages/"); ok {
					set.URLs = append(set.URLs, entry("/custom/"+strings.TrimSuffix(name, ".liquid"), nil))
				}
			}
		}
		if len(set.URLs) == 0 && n > 1 {
			return nil, nil
		}
		return marshalXML(set)
	})
}

func marshalXML(v any) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(xml.Header)
	enc := xml.NewEncoder(&b)
	enc.Indent("", " ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// defaultRobots disallows what Sooquna does; a store behind its password is
// not crawled at all.
func defaultRobots(st *state) string {
	if !st.public() {
		return "User-agent: *\nDisallow: /\n"
	}
	return "User-agent: *\nDisallow: /cart\nDisallow: /checkout\nDisallow: /checkouts/\nDisallow: /account\nDisallow: /search\n" +
		"Disallow: /password\nDisallow: /recommendations/\nDisallow: /*?*sort_by*\nDisallow: /*preview_theme*\n\n" +
		"Sitemap: " + st.origin() + "/sitemap.xml\n"
}

// httpRobots serves templates/robots.txt.liquid when the theme has one
// ({{ robots.default }} holds the default rules), else the defaults.
func (r *Renderer) httpRobots(w http.ResponseWriter, req *http.Request) {
	r.seoState(w, req, func(st *state) ([]byte, error) {
		def := defaultRobots(st)
		if !st.c.has("templates/robots.txt.liquid") || !st.public() {
			return []byte(def), nil
		}
		st.globals["robots"] = map[string]any{"default": def, "sitemap": st.origin() + "/sitemap.xml"}
		out, err := st.renderFile("templates/robots.txt.liquid", nil)
		if err != nil {
			st.problem("templates/robots.txt.liquid", err)
			return []byte(def), nil
		}
		return []byte(htmlUnescape(out)), nil
	})
}
