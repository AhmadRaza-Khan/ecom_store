package marketing

// SEO tools (27 §4): a bulk editor for product search titles and
// descriptions, an image alt text audit, a broken link checker over menus,
// pages, blog posts and theme settings, and how many products are ready for
// rich results (structured data). Verification meta tags live in Online
// Store › Preferences (content), sitemap and robots in 21.

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
)

const (
	seoTitleMax = 70
	seoDescMax  = 320
)

type SEOProduct struct {
	ID             uuid.UUID `json:"id"`
	Title          string    `json:"title"`
	Handle         string    `json:"handle"`
	Status         string    `json:"status"`
	SEOTitle       string    `json:"seo_title"`
	SEODescription string    `json:"seo_description"`
	Description    string    `json:"description"` // body excerpt (fallback search description)
	Image          string    `json:"image,omitempty"`
}

// SEOProducts lists products for the bulk editor (filter: missing_title,
// missing_description, missing_any, or all).
func (s *Service) SEOProducts(ctx context.Context, q, filter string, limit int, after string) ([]SEOProduct, string, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return nil, "", err
	}
	limit = min(max(limit, 1), 100)
	where := []string{"p.deleted_at IS NULL"}
	args := []any{limit + 1}
	switch filter {
	case "missing_title":
		where = append(where, "p.seo_title = ''")
	case "missing_description":
		where = append(where, "p.seo_description = ''")
	case "missing_any":
		where = append(where, "(p.seo_title = '' OR p.seo_description = '')")
	}
	if q = strings.TrimSpace(q); q != "" {
		args = append(args, "%"+strings.ToLower(q)+"%")
		where = append(where, "lower(p.title) LIKE $"+itoa(len(args)))
	}
	if after != "" {
		if id, err := uuid.Parse(after); err == nil {
			args = append(args, id)
			where = append(where, "p.id > $"+itoa(len(args)))
		}
	}
	var out []SEOProduct
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT p.id, p.title, p.handle, p.status::text, p.seo_title, p.seo_description, p.body_html,
			(SELECT m.asset_id FROM product_media m WHERE m.store_id = p.store_id AND m.product_id = p.id AND m.kind = 'image' ORDER BY m.position LIMIT 1)
			FROM products p WHERE `+strings.Join(where, " AND ")+` ORDER BY p.id LIMIT $1`, args...)
		if err != nil {
			return err
		}
		assets := map[uuid.UUID]uuid.UUID{}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (SEOProduct, error) {
			var p SEOProduct
			var body string
			var asset *uuid.UUID
			err := r.Scan(&p.ID, &p.Title, &p.Handle, &p.Status, &p.SEOTitle, &p.SEODescription, &body, &asset)
			p.Description = plainText(body, seoDescMax)
			if asset != nil {
				assets[p.ID] = *asset
			}
			return p, err
		})
		if err != nil {
			return err
		}
		return s.thumbs(ctx, tx, assets, func(id uuid.UUID, url string) {
			for i := range out {
				if out[i].ID == id {
					out[i].Image = url
				}
			}
		})
	})
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].ID.String()
	}
	if out == nil {
		out = []SEOProduct{}
	}
	return out, next, err
}

// thumbs resolves owner → asset to small image URLs.
func (s *Service) thumbs(ctx context.Context, tx db.TenantTx, assets map[uuid.UUID]uuid.UUID, set func(owner uuid.UUID, url string)) error {
	if len(assets) == 0 || s.media == nil {
		return nil
	}
	list := make([]uuid.UUID, 0, len(assets))
	for _, a := range assets {
		list = append(list, a)
	}
	got, err := s.media.Views(ctx, tx, list)
	if err != nil {
		return err
	}
	for owner, a := range assets {
		if v, ok := got[a]; ok {
			set(owner, imageURL(v, 120))
		}
	}
	return nil
}

type SEOUpdate struct {
	ID             uuid.UUID `json:"id"`
	SEOTitle       string    `json:"seo_title"`
	SEODescription string    `json:"seo_description"`
}

// UpdateSEO saves search titles and descriptions for many products.
func (s *Service) UpdateSEO(ctx context.Context, list []SEOUpdate) (int, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return 0, err
	}
	if len(list) == 0 || len(list) > 250 {
		return 0, fieldErr("products", "invalid", "Save 1 to 250 products at a time.")
	}
	for i := range list {
		list[i].SEOTitle = strings.TrimSpace(list[i].SEOTitle)
		list[i].SEODescription = strings.TrimSpace(list[i].SEODescription)
		if utf8.RuneCountInString(list[i].SEOTitle) > seoTitleMax {
			return 0, fieldErr("products."+itoa(i)+".seo_title", "too_long", "Keep page titles to 70 characters.")
		}
		if utf8.RuneCountInString(list[i].SEODescription) > seoDescMax {
			return 0, fieldErr("products."+itoa(i)+".seo_description", "too_long", "Keep meta descriptions to 320 characters.")
		}
	}
	n := 0
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		for _, u := range list {
			tag, err := tx.Exec(ctx, `UPDATE products SET seo_title = $2, seo_description = $3, version = version + 1
				WHERE id = $1 AND deleted_at IS NULL AND (seo_title <> $2 OR seo_description <> $3)`, u.ID, u.SEOTitle, u.SEODescription)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			n++
			if err := s.events.Emit(ctx, tx, "product.updated", outbox.Resource{Type: "product", ID: u.ID.String()},
				map[string]any{"fields": []string{"seo_title", "seo_description"}}); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "product.seo_bulk_updated", ResourceType: "product", Metadata: map[string]any{"count": n}})
	})
	return n, err
}

// ---------- image alt text ----------

type AltImage struct {
	MediaID      uuid.UUID `json:"media_id"`
	ProductID    uuid.UUID `json:"product_id"`
	ProductTitle string    `json:"product_title"`
	Image        string    `json:"image"`
	Alt          string    `json:"alt"`
}

type AltReport struct {
	Images  int        `json:"images"`
	Missing int        `json:"missing"`
	List    []AltImage `json:"list"`
	Next    string     `json:"next,omitempty"`
}

// AltText lists product images without alt text.
func (s *Service) AltText(ctx context.Context, limit int, after string) (AltReport, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return AltReport{}, err
	}
	limit = min(max(limit, 1), 100)
	rep := AltReport{List: []AltImage{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE m.alt = '' AND coalesce(a.alt, '') = '')
			FROM product_media m JOIN products p ON p.store_id = m.store_id AND p.id = m.product_id AND p.deleted_at IS NULL
			LEFT JOIN assets a ON a.store_id = m.store_id AND a.id = m.asset_id WHERE m.kind = 'image'`).Scan(&rep.Images, &rep.Missing); err != nil {
			return err
		}
		args := []any{limit + 1}
		cond := ""
		if id, err := uuid.Parse(after); err == nil {
			args = append(args, id)
			cond = " AND m.id > $2"
		}
		rows, err := tx.Query(ctx, `SELECT m.id, p.id, p.title, m.asset_id FROM product_media m
			JOIN products p ON p.store_id = m.store_id AND p.id = m.product_id AND p.deleted_at IS NULL
			LEFT JOIN assets a ON a.store_id = m.store_id AND a.id = m.asset_id
			WHERE m.kind = 'image' AND m.alt = '' AND coalesce(a.alt, '') = ''`+cond+` ORDER BY m.id LIMIT $1`, args...)
		if err != nil {
			return err
		}
		assets := map[uuid.UUID]uuid.UUID{}
		rep.List, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AltImage, error) {
			var a AltImage
			var asset *uuid.UUID
			err := r.Scan(&a.MediaID, &a.ProductID, &a.ProductTitle, &asset)
			if asset != nil {
				assets[a.MediaID] = *asset
			}
			return a, err
		})
		if err != nil {
			return err
		}
		return s.thumbs(ctx, tx, assets, func(id uuid.UUID, url string) {
			for i := range rep.List {
				if rep.List[i].MediaID == id {
					rep.List[i].Image = url
				}
			}
		})
	})
	if len(rep.List) > limit {
		rep.List = rep.List[:limit]
		rep.Next = rep.List[limit-1].MediaID.String()
	}
	return rep, err
}

type AltUpdate struct {
	MediaID uuid.UUID `json:"media_id"`
	Alt     string    `json:"alt"`
}

// UpdateAltText saves alt text on product images.
func (s *Service) UpdateAltText(ctx context.Context, list []AltUpdate) (int, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return 0, err
	}
	if len(list) == 0 || len(list) > 250 {
		return 0, fieldErr("images", "invalid", "Save 1 to 250 images at a time.")
	}
	n := 0
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		products := map[uuid.UUID]bool{}
		for i, u := range list {
			alt := strings.TrimSpace(u.Alt)
			if utf8.RuneCountInString(alt) > 512 {
				return fieldErr("images."+itoa(i)+".alt", "too_long", "Keep alt text under 512 characters.")
			}
			var pid uuid.UUID
			err := tx.QueryRow(ctx, `UPDATE product_media SET alt = $2 WHERE id = $1 AND kind = 'image' RETURNING product_id`, u.MediaID, alt).Scan(&pid)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			n++
			products[pid] = true
		}
		for pid := range products {
			if _, err := tx.Exec(ctx, `UPDATE products SET version = version + 1 WHERE id = $1`, pid); err != nil {
				return err
			}
			if err := s.events.Emit(ctx, tx, "product.updated", outbox.Resource{Type: "product", ID: pid.String()},
				map[string]any{"fields": []string{"media"}}); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "product.alt_text_bulk_updated", ResourceType: "product", Metadata: map[string]any{"count": n}})
	})
	return n, err
}

// ---------- broken links ----------

type BrokenLink struct {
	Source      string `json:"source"` // menu | page | article | theme
	SourceID    string `json:"source_id"`
	SourceTitle string `json:"source_title"`
	URL         string `json:"url"`
	Reason      string `json:"reason"` // not_found
}

type LinkReport struct {
	Checked int          `json:"checked"`
	Broken  []BrokenLink `json:"broken"`
}

var hrefRe = regexp.MustCompile(`href\s*=\s*["']([^"'#]+)`)

// CheckLinks finds internal links that lead nowhere.
func (s *Service) CheckLinks(ctx context.Context) (LinkReport, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return LinkReport{}, err
	}
	rep := LinkReport{Broken: []BrokenLink{}}
	shop := s.links(ctx).Shop()
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		type found struct{ source, id, title, url string }
		var links []found
		// menus: custom URL items (resource items resolve by id)
		rows, err := tx.Query(ctx, `SELECT id::text, title, items FROM menus`)
		if err != nil {
			return err
		}
		type menuRow struct {
			id, title string
			items     []byte
		}
		menus, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (menuRow, error) {
			var m menuRow
			return m, r.Scan(&m.id, &m.title, &m.items)
		})
		if err != nil {
			return err
		}
		for _, m := range menus {
			var items []menuItem
			_ = json.Unmarshal(m.items, &items)
			walkMenu(items, func(it menuItem) {
				switch {
				case it.Type == "url" && it.URL != "":
					links = append(links, found{"menu", m.id, m.title + " › " + it.Title, it.URL})
				case it.Ref != "" && resourceTypes[it.Type] != "":
					links = append(links, found{"menu", m.id, m.title + " › " + it.Title, "ref:" + it.Type + ":" + it.Ref})
				case it.Type == "policy" && it.Ref != "":
					links = append(links, found{"menu", m.id, m.title + " › " + it.Title, "/policies/" + content.PolicyHandle(it.Ref)})
				}
			})
		}
		// pages and articles: links in the body
		rows, err = tx.Query(ctx, `SELECT 'page', id::text, title, body_html FROM pages
			UNION ALL SELECT 'article', id::text, title, body_html FROM articles`)
		if err != nil {
			return err
		}
		type bodyRow struct{ source, id, title, body string }
		bodies, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (bodyRow, error) {
			var b bodyRow
			return b, r.Scan(&b.source, &b.id, &b.title, &b.body)
		})
		if err != nil {
			return err
		}
		for _, b := range bodies {
			for _, m := range hrefRe.FindAllStringSubmatch(b.body, -1) {
				links = append(links, found{b.source, b.id, b.title, m[1]})
			}
		}
		// theme settings: link settings in the live theme's JSON files
		rows, err = tx.Query(ctx, `SELECT f.path, coalesce(b.data, lb.data) FROM theme_files f
			JOIN themes t ON t.store_id = f.store_id AND t.id = f.theme_id AND t.role = 'main'
			LEFT JOIN theme_blobs b ON NOT f.library AND b.store_id = f.store_id AND b.sha = f.sha
			LEFT JOIN library_blobs lb ON f.library AND lb.sha = f.sha
			WHERE f.path = 'config/settings_data.json' OR (f.path LIKE '%.json' AND (f.path LIKE 'templates/%' OR f.path LIKE 'sections/%'))`)
		if err != nil {
			return err
		}
		type fileRow struct {
			path string
			data []byte
		}
		files, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (fileRow, error) {
			var f fileRow
			return f, r.Scan(&f.path, &f.data)
		})
		if err != nil {
			return err
		}
		for _, f := range files {
			var v any
			if json.Unmarshal(f.data, &v) != nil {
				continue
			}
			walkJSON(v, func(sv string) {
				if isStoreLink(sv) {
					links = append(links, found{"theme", f.path, f.path, sv})
				}
			})
		}
		seen := map[string]bool{}
		for _, l := range links {
			u := l.url
			if strings.HasPrefix(u, shop) && shop != "" {
				u = strings.TrimPrefix(u, shop)
				if u == "" {
					u = "/"
				}
			}
			if !strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "ref:") {
				continue // external, mail, phone
			}
			rep.Checked++
			key := l.source + "|" + l.id + "|" + u
			if seen[key] {
				continue
			}
			seen[key] = true
			ok, err := linkExists(ctx, tx, u)
			if err != nil {
				return err
			}
			if !ok {
				shown := l.url
				if strings.HasPrefix(shown, "ref:") {
					shown = strings.SplitN(shown, ":", 3)[1]
				}
				rep.Broken = append(rep.Broken, BrokenLink{Source: l.source, SourceID: l.id, SourceTitle: l.title, URL: shown, Reason: "not_found"})
			}
		}
		return nil
	})
	sort.SliceStable(rep.Broken, func(i, j int) bool { return rep.Broken[i].Source < rep.Broken[j].Source })
	return rep, err
}

type menuItem struct {
	Title string     `json:"title"`
	Type  string     `json:"type"`
	Ref   string     `json:"ref"`
	URL   string     `json:"url"`
	Items []menuItem `json:"items"`
}

func walkMenu(items []menuItem, fn func(menuItem)) {
	for _, it := range items {
		fn(it)
		walkMenu(it.Items, fn)
	}
}

func walkJSON(v any, fn func(string)) {
	switch x := v.(type) {
	case string:
		fn(x)
	case []any:
		for _, e := range x {
			walkJSON(e, fn)
		}
	case map[string]any:
		for _, e := range x {
			walkJSON(e, fn)
		}
	}
}

var storeLinkRe = regexp.MustCompile(`^/(products|collections|pages|blogs|policies)/[^\s]*$`)

func isStoreLink(v string) bool { return storeLinkRe.MatchString(v) }

// resourceTypes are menu item types that point at a resource by id.
var resourceTypes = map[string]string{"product": "products", "collection": "collections", "page": "pages", "blog": "blogs", "article": "articles"}

// linkExists resolves a store path (or a menu's resource reference).
func linkExists(ctx context.Context, tx db.TenantTx, u string) (bool, error) {
	var q string
	var args []any
	if strings.HasPrefix(u, "ref:") {
		parts := strings.SplitN(u, ":", 3)
		id, err := uuid.Parse(parts[2])
		if err != nil {
			return false, nil //nolint:nilerr // a reference that isn't an id is broken
		}
		table := resourceTypes[parts[1]]
		q = `SELECT EXISTS (SELECT 1 FROM ` + table + ` WHERE id = $1` + map[bool]string{true: ` AND deleted_at IS NULL`, false: ``}[table == "products"] + `)`
		args = []any{id}
	} else {
		path := u
		if i := strings.IndexAny(path, "?#"); i >= 0 {
			path = path[:i]
		}
		path = strings.TrimSuffix(path, "/")
		var redirected bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM redirects WHERE lower(path) = lower($1))`, path).Scan(&redirected); err != nil {
			return false, err
		}
		if redirected {
			return true, nil
		}
		seg := strings.Split(strings.TrimPrefix(path, "/"), "/")
		switch {
		case len(seg) == 2 && seg[0] == "products":
			q, args = `SELECT EXISTS (SELECT 1 FROM products WHERE handle = $1 AND deleted_at IS NULL AND status = 'active')`, []any{seg[1]}
		case len(seg) == 2 && seg[0] == "collections":
			if seg[1] == "all" {
				return true, nil
			}
			q, args = `SELECT EXISTS (SELECT 1 FROM collections WHERE handle = $1)`, []any{seg[1]}
		case len(seg) == 4 && seg[0] == "collections" && seg[2] == "products":
			q, args = `SELECT EXISTS (SELECT 1 FROM products WHERE handle = $1 AND deleted_at IS NULL AND status = 'active')`, []any{seg[3]}
		case len(seg) == 2 && seg[0] == "pages":
			q, args = `SELECT EXISTS (SELECT 1 FROM pages WHERE handle = $1)`, []any{seg[1]}
		case len(seg) == 2 && seg[0] == "blogs":
			q, args = `SELECT EXISTS (SELECT 1 FROM blogs WHERE handle = $1)`, []any{seg[1]}
		case len(seg) == 3 && seg[0] == "blogs":
			q, args = `SELECT EXISTS (SELECT 1 FROM articles a JOIN blogs b ON b.store_id = a.store_id AND b.id = a.blog_id
				WHERE b.handle = $1 AND a.handle = $2)`, []any{seg[1], seg[2]}
		case len(seg) == 2 && seg[0] == "policies":
			kind, ok := content.PolicyKindByHandle(seg[1])
			if !ok {
				return false, nil
			}
			q, args = `SELECT EXISTS (SELECT 1 FROM policies WHERE kind = $1 AND body_html <> '')`, []any{kind}
		default:
			return true, nil // theme routes (/cart, /search, /account…) and others we don't check
		}
	}
	var ok bool
	err := tx.QueryRow(ctx, q, args...).Scan(&ok)
	return ok, err
}

// ---------- structured data ----------

// RichResults counts products ready for Google's product rich results.
type RichResults struct {
	Products           int `json:"products"`
	Eligible           int `json:"eligible"`
	MissingImage       int `json:"missing_image"`
	MissingDescription int `json:"missing_description"`
	MissingBrand       int `json:"missing_brand"`
	MissingGTIN        int `json:"missing_gtin"`
	WithReviews        int `json:"with_reviews"`
	MissingSEOTitle    int `json:"missing_seo_title"`
	MissingSEODesc     int `json:"missing_seo_description"`
	ImagesMissingAlt   int `json:"images_missing_alt"`
}

func (s *Service) StructuredData(ctx context.Context) (RichResults, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return RichResults{}, err
	}
	var r RichResults
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `WITH p AS (
			SELECT p.id, p.vendor, p.body_html, p.seo_title, p.seo_description, p.rating_count,
			  EXISTS (SELECT 1 FROM product_media m WHERE m.store_id = p.store_id AND m.product_id = p.id AND m.kind = 'image') AS has_image,
			  EXISTS (SELECT 1 FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id AND v.barcode ~ '^(\d{8}|\d{12}|\d{13}|\d{14})$') AS has_gtin
			FROM products p WHERE p.deleted_at IS NULL AND p.status = 'active')
			SELECT count(*), count(*) FILTER (WHERE has_image AND body_html <> ''), count(*) FILTER (WHERE NOT has_image),
			  count(*) FILTER (WHERE body_html = ''), count(*) FILTER (WHERE vendor = ''), count(*) FILTER (WHERE NOT has_gtin),
			  count(*) FILTER (WHERE rating_count > 0), count(*) FILTER (WHERE seo_title = ''), count(*) FILTER (WHERE seo_description = ''),
			  (SELECT count(*) FROM product_media m LEFT JOIN assets a ON a.store_id = m.store_id AND a.id = m.asset_id
			   WHERE m.kind = 'image' AND m.alt = '' AND coalesce(a.alt, '') = '')
			FROM p`).Scan(&r.Products, &r.Eligible, &r.MissingImage, &r.MissingDescription, &r.MissingBrand, &r.MissingGTIN, &r.WithReviews,
			&r.MissingSEOTitle, &r.MissingSEODesc, &r.ImagesMissingAlt)
	})
	return r, err
}
