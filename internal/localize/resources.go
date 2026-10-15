package localize

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Translatable resources (specs 28 §2) and where their source text — the
// primary language — comes from. Keys are stable field names; dynamic
// ones carry what they translate: "option1.value:Red", "item:<id>",
// "templates/index.json/sections/hero/settings/heading".

type Field struct {
	Key    string `json:"key"`
	Source string `json:"source"`
	Kind   string `json:"kind"` // text | html | handle
}

type resource struct {
	label  string
	list   string // id, title — for the resource picker (q matched against title)
	source func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error)
}

func row(ctx context.Context, tx db.TenantTx, sql, id string, fields ...[2]string) ([]Field, error) {
	vals := make([]any, len(fields))
	ptrs := make([]*string, len(fields))
	for i := range fields {
		ptrs[i] = new(string)
		vals[i] = ptrs[i]
	}
	if err := tx.QueryRow(ctx, sql, id).Scan(vals...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrResource
		}
		return nil, err
	}
	out := make([]Field, 0, len(fields))
	for i, f := range fields {
		out = append(out, Field{Key: f[0], Source: *ptrs[i], Kind: f[1]})
	}
	return out, nil
}

var (
	title    = [2]string{"title", "text"}
	body     = [2]string{"body_html", "html"}
	seoTitle = [2]string{"seo_title", "text"}
	seoDesc  = [2]string{"seo_description", "text"}
	handle   = [2]string{"handle", "handle"}
)

func validID(id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return ErrResource
	}
	return nil
}

var resources = map[string]resource{
	"product": {label: "Products", list: `SELECT id::text, title FROM products WHERE deleted_at IS NULL AND lower(title) LIKE $1 ORDER BY title LIMIT $2 OFFSET $3`,
		source: func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
			if err := validID(id); err != nil {
				return nil, err
			}
			out, err := row(ctx, tx, `SELECT title, body_html, seo_title, seo_description, handle FROM products WHERE id = $1 AND deleted_at IS NULL`,
				id, title, body, seoTitle, seoDesc, handle)
			if err != nil {
				return nil, err
			}
			rows, err := tx.Query(ctx, `SELECT o.position, o.name, coalesce(array_agg(v.value ORDER BY v.position) FILTER (WHERE v.value IS NOT NULL), '{}')
				FROM product_options o LEFT JOIN product_option_values v ON v.store_id = o.store_id AND v.option_id = o.id
				WHERE o.product_id = $1 GROUP BY o.position, o.name ORDER BY o.position`, id)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			for rows.Next() {
				var pos int
				var name string
				var values []string
				if err := rows.Scan(&pos, &name, &values); err != nil {
					return nil, err
				}
				if name == "Title" && len(values) == 1 && values[0] == "Default Title" {
					continue
				}
				out = append(out, Field{Key: fmt.Sprintf("option%d.name", pos), Source: name, Kind: "text"})
				for _, v := range values {
					out = append(out, Field{Key: fmt.Sprintf("option%d.value:%s", pos, v), Source: v, Kind: "text"})
				}
			}
			return out, rows.Err()
		}},
	"collection": {label: "Collections", list: `SELECT id::text, title FROM collections WHERE lower(title) LIKE $1 ORDER BY title LIMIT $2 OFFSET $3`,
		source: func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
			if err := validID(id); err != nil {
				return nil, err
			}
			return row(ctx, tx, `SELECT title, body_html, seo_title, seo_description, handle FROM collections WHERE id = $1`, id, title, body, seoTitle, seoDesc, handle)
		}},
	"page": {label: "Pages", list: `SELECT id::text, title FROM pages WHERE deleted_at IS NULL AND lower(title) LIKE $1 ORDER BY title LIMIT $2 OFFSET $3`,
		source: func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
			if err := validID(id); err != nil {
				return nil, err
			}
			return row(ctx, tx, `SELECT title, body_html, seo_title, seo_description, handle FROM pages WHERE id = $1 AND deleted_at IS NULL`, id, title, body, seoTitle, seoDesc, handle)
		}},
	"blog": {label: "Blogs", list: `SELECT id::text, title FROM blogs WHERE lower(title) LIKE $1 ORDER BY title LIMIT $2 OFFSET $3`,
		source: func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
			if err := validID(id); err != nil {
				return nil, err
			}
			return row(ctx, tx, `SELECT title, seo_title, seo_description, handle FROM blogs WHERE id = $1`, id, title, seoTitle, seoDesc, handle)
		}},
	"article": {label: "Blog posts", list: `SELECT id::text, title FROM articles WHERE lower(title) LIKE $1 ORDER BY title LIMIT $2 OFFSET $3`,
		source: func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
			if err := validID(id); err != nil {
				return nil, err
			}
			return row(ctx, tx, `SELECT title, body_html, summary_html, image_alt, seo_title, seo_description, handle FROM articles WHERE id = $1`, id,
				title, body, [2]string{"summary_html", "html"}, [2]string{"image_alt", "text"}, seoTitle, seoDesc, handle)
		}},
	"menu": {label: "Menus", list: `SELECT id::text, title FROM menus WHERE lower(title) LIKE $1 ORDER BY title LIMIT $2 OFFSET $3`,
		source: func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
			if err := validID(id); err != nil {
				return nil, err
			}
			var t string
			var raw []byte
			if err := tx.QueryRow(ctx, `SELECT title, items FROM menus WHERE id = $1`, id).Scan(&t, &raw); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil, ErrResource
				}
				return nil, err
			}
			type item struct {
				ID    string `json:"id"`
				Title string `json:"title"`
				Items []item `json:"items"`
			}
			var items []item
			_ = json.Unmarshal(raw, &items)
			out := []Field{{Key: "title", Source: t, Kind: "text"}}
			var walk func([]item)
			walk = func(list []item) {
				for _, it := range list {
					if it.ID != "" && it.Title != "" {
						out = append(out, Field{Key: "item:" + it.ID, Source: it.Title, Kind: "text"})
					}
					walk(it.Items)
				}
			}
			walk(items)
			return out, nil
		}},
	"policy": {label: "Policies", list: `SELECT kind, title FROM policies WHERE lower(title) LIKE $1 ORDER BY kind LIMIT $2 OFFSET $3`,
		source: func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
			return row(ctx, tx, `SELECT title, body_html FROM policies WHERE kind = $1`, id, title, body)
		}},
	"shop": {label: "Store details", list: `SELECT 'shop', 'Store details' WHERE 'store details' LIKE $1 LIMIT $2 OFFSET $3`,
		source: func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
			if id != "shop" {
				return nil, ErrResource
			}
			var homeTitle, homeDesc, pw string
			err := tx.QueryRow(ctx, `SELECT home_title, home_description, password_message FROM online_store_prefs`).Scan(&homeTitle, &homeDesc, &pw)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
			return []Field{{Key: "home_title", Source: homeTitle, Kind: "text"}, {Key: "home_description", Source: homeDesc, Kind: "text"},
				{Key: "password_message", Source: pw, Kind: "text"}}, nil
		}},
	"shipping_rate": {label: "Shipping rates", list: `SELECT id::text, name FROM shipping_rates WHERE lower(name) LIKE $1 ORDER BY name LIMIT $2 OFFSET $3`,
		source: func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
			if err := validID(id); err != nil {
				return nil, err
			}
			return row(ctx, tx, `SELECT name, coalesce(description, '') FROM shipping_rates WHERE id = $1`, id, [2]string{"name", "text"}, [2]string{"description", "text"})
		}},
	"payment_method": {label: "Payment methods", list: `SELECT provider, 'Cash on delivery' FROM payment_providers WHERE provider = 'cod' AND 'cash on delivery' LIKE $1 LIMIT $2 OFFSET $3`,
		source: func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
			if id != "cod" {
				return nil, ErrResource
			}
			return row(ctx, tx, `SELECT coalesce(settings->>'instructions', '') FROM payment_providers WHERE provider = $1`, id, [2]string{"instructions", "text"})
		}},
	"search_filter": {label: "Search filters", list: `SELECT id::text, label FROM search_filters WHERE lower(label) LIKE $1 ORDER BY position LIMIT $2 OFFSET $3`,
		source: func(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
			if err := validID(id); err != nil {
				return nil, err
			}
			return row(ctx, tx, `SELECT label FROM search_filters WHERE id = $1`, id, [2]string{"label", "text"})
		}},
	"theme": {label: "Theme content", list: `SELECT id::text, name FROM themes WHERE lower(name) LIKE $1 ORDER BY role = 'main' DESC, name LIMIT $2 OFFSET $3`,
		source: themeContent},
	"theme_strings": {label: "Theme texts", list: `SELECT id::text, name FROM themes WHERE lower(name) LIKE $1 ORDER BY role = 'main' DESC, name LIMIT $2 OFFSET $3`,
		source: themeStrings},
}

// ResourceTypes is the editor's list, in menu order.
var ResourceTypes = []string{"product", "collection", "page", "blog", "article", "menu", "policy", "shop", "theme", "theme_strings",
	"shipping_rate", "payment_method", "search_filter"}

func themeFiles(ctx context.Context, tx db.TenantTx, themeID string, match func(string) bool) (themepkg.Files, error) {
	rows, err := tx.Query(ctx, `SELECT f.path, coalesce(b.data, l.data) FROM theme_files f
		LEFT JOIN theme_blobs b ON NOT f.library AND b.store_id = f.store_id AND b.sha = f.sha
		LEFT JOIN library_blobs l ON f.library AND l.sha = f.sha
		WHERE f.theme_id = $1 AND (f.path LIKE 'templates/%.json' OR f.path LIKE 'sections/%' OR f.path LIKE 'blocks/%' OR f.path LIKE 'locales/%')`, themeID)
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
		if match(p) {
			out[p] = b
		}
	}
	return out, rows.Err()
}

// TranslatableSetting: setting types whose text shoppers read.
func TranslatableSetting(typ string) bool {
	switch typ {
	case "text", "textarea", "richtext", "inline_richtext":
		return true
	}
	return false
}

// themeContent: text settings in the theme's JSON templates and section groups.
func themeContent(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	files, err := themeFiles(ctx, tx, id, func(string) bool { return true })
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, ErrResource
	}
	schema := func(p string) *themepkg.Schema { s, _ := themepkg.ParseSchema(p, files[p]); return s }
	out := []Field{}
	add := func(prefix string, defs []themepkg.Setting, vals map[string]any) {
		for _, d := range defs {
			if !TranslatableSetting(d.Type) {
				continue
			}
			v, _ := vals[d.ID].(string)
			if v == "" {
				v, _ = d.Default.(string)
			}
			if strings.TrimSpace(v) == "" {
				continue
			}
			kind := "text"
			if d.Type == "richtext" || d.Type == "inline_richtext" {
				kind = "html"
			}
			out = append(out, Field{Key: prefix + "/settings/" + d.ID, Source: v, Kind: kind})
		}
	}
	var blocks func(prefix string, parent *themepkg.Schema, bs map[string]themepkg.BlockData, order []string)
	blocks = func(prefix string, parent *themepkg.Schema, bs map[string]themepkg.BlockData, order []string) {
		ids := order
		if len(ids) == 0 {
			for k := range bs {
				ids = append(ids, k)
			}
			slices.Sort(ids)
		}
		for _, bid := range ids {
			b, ok := bs[bid]
			if !ok {
				continue
			}
			var defs []themepkg.Setting
			var child *themepkg.Schema
			if parent != nil {
				for _, d := range parent.Blocks {
					if d.Type == b.Type {
						defs = d.Settings
					}
				}
			}
			if len(defs) == 0 && files["blocks/"+b.Type+".liquid"] != nil {
				child = schema("blocks/" + b.Type + ".liquid")
				if child != nil {
					defs = child.Settings
				}
			}
			p := prefix + "/blocks/" + bid
			add(p, defs, b.Settings)
			blocks(p, child, b.Blocks, b.BlockOrder)
		}
	}
	for _, p := range files.Paths() {
		if !strings.HasSuffix(p, ".json") || (!strings.HasPrefix(p, "templates/") && !strings.HasPrefix(p, "sections/")) {
			continue
		}
		t, _ := themepkg.ParseTemplate(p, files[p])
		if t == nil {
			continue
		}
		for _, key := range t.Order {
			sd, ok := t.Sections[key]
			if !ok {
				continue
			}
			sch := schema("sections/" + sd.Type + ".liquid")
			if sch == nil {
				continue
			}
			prefix := p + "/sections/" + key
			add(prefix, sch.Settings, sd.Settings)
			blocks(prefix, sch, sd.Blocks, sd.BlockOrder)
		}
	}
	return out, nil
}

// themeStrings: the theme's storefront texts (locales/<default>.json),
// overridable per language.
func themeStrings(ctx context.Context, tx db.TenantTx, id string) ([]Field, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	files, err := themeFiles(ctx, tx, id, func(p string) bool { return strings.HasPrefix(p, "locales/") && strings.HasSuffix(p, ".default.json") })
	if err != nil {
		return nil, err
	}
	var src []byte
	for _, p := range files.Paths() {
		src = files[p]
		break
	}
	if src == nil {
		return nil, ErrResource
	}
	var m map[string]any
	if json.Unmarshal(src, &m) != nil {
		return nil, ErrResource
	}
	out := []Field{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				p := k
				if prefix != "" {
					p = prefix + "." + k
				}
				walk(p, x[k])
			}
		case string:
			kind := "text"
			if strings.HasSuffix(prefix, "_html") {
				kind = "html"
			}
			out = append(out, Field{Key: prefix, Source: x, Kind: kind})
		}
	}
	walk("", m)
	return out, nil
}
