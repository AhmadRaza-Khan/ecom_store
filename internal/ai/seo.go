package ai

import (
	"context"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// The SEO audit is deterministic (brief section 2C): plain queries over the
// store's own data, ranked by how much each problem costs in search.

type Finding struct {
	Code     string   `json:"code"`
	Severity string   `json:"severity"` // high | medium | low
	Title    string   `json:"title"`
	Count    int      `json:"count"`
	Examples []string `json:"examples"` // "product:<id> Title"
	Fix      string   `json:"fix"`
	weight   int
}

type seoCheck struct {
	code, severity, title, fix string
	weight                     int
	needAR                     bool
	q                          string
}

var seoChecks = []seoCheck{
	{"home_meta_missing", "high", "The home page has no meta title or description", "update_home_seo", 100, false,
		`SELECT 'shop', 'Home page' FROM online_store_prefs WHERE home_title = '' OR home_description = ''
		 UNION ALL SELECT 'shop', 'Home page' WHERE NOT EXISTS (SELECT 1 FROM online_store_prefs)`},
	{"product_meta_missing", "high", "Active products without a meta title or description", "update_product_content seo_title / seo_description", 90, false,
		`SELECT 'product:' || id, title FROM products WHERE deleted_at IS NULL AND status = 'active' AND (seo_title = '' OR seo_description = '') ORDER BY updated_at DESC`},
	{"product_description_thin", "high", "Active products with no or very short descriptions (under 40 words)", "update_product_content body_html", 80, false,
		`SELECT 'product:' || id, title FROM products WHERE deleted_at IS NULL AND status = 'active'
		 AND coalesce(array_length(regexp_split_to_array(btrim(regexp_replace(body_html, '<[^>]*>', ' ', 'g')), '\s+'), 1), 0) < 40
		 ORDER BY updated_at DESC`},
	{"duplicate_meta_title", "medium", "Products sharing the same meta title", "update_product_content seo_title", 70, false,
		`SELECT 'product:' || p.id, p.title FROM products p JOIN (SELECT lower(seo_title) t FROM products WHERE deleted_at IS NULL AND seo_title <> ''
		 GROUP BY 1 HAVING count(*) > 1) d ON lower(p.seo_title) = d.t WHERE p.deleted_at IS NULL ORDER BY p.seo_title`},
	{"meta_length", "medium", "Meta titles over 60 or descriptions over 160 characters", "update_product_content", 50, false,
		`SELECT 'product:' || id, title FROM products WHERE deleted_at IS NULL AND (char_length(seo_title) > 60 OR char_length(seo_description) > 160)`},
	{"image_alt_missing", "medium", "Product images without alt text", "analyze_image + update_image_alt", 60, false,
		`SELECT 'media:' || m.product_id || '/' || m.id, p.title FROM product_media m JOIN products p ON p.store_id = m.store_id AND p.id = m.product_id
		 WHERE p.deleted_at IS NULL AND m.kind = 'image' AND m.alt = '' ORDER BY p.updated_at DESC`},
	{"image_oversized", "low", "Product images over 2 MB (they're resized for shoppers, but slow down uploads and sharing)", "replace the image", 20, false,
		`SELECT 'media:' || m.product_id || '/' || m.id, p.title FROM product_media m JOIN products p ON p.store_id = m.store_id AND p.id = m.product_id
		 JOIN assets a ON a.store_id = m.store_id AND a.id = m.asset_id WHERE p.deleted_at IS NULL AND a.size_bytes > 2097152`},
	{"collection_meta_missing", "medium", "Collections without a meta title or description", "update_collection_content", 55, false,
		`SELECT 'collection:' || id, title FROM collections WHERE seo_title = '' OR seo_description = ''`},
	{"page_meta_missing", "low", "Pages without a meta title or description", "update_page_content", 30, false,
		`SELECT 'page:' || id, title FROM pages WHERE deleted_at IS NULL AND (seo_title = '' OR seo_description = '')`},
	{"arabic_missing", "high", "Active products without an Arabic title or description", "update_product_content arabic", 85, true,
		`SELECT 'product:' || p.id, p.title FROM products p WHERE p.deleted_at IS NULL AND p.status = 'active' AND
		 (NOT EXISTS (SELECT 1 FROM translations t WHERE t.resource_type = 'product' AND t.resource_id = p.id::text AND t.locale = 'ar' AND t.key = 'title')
		  OR NOT EXISTS (SELECT 1 FROM translations t WHERE t.resource_type = 'product' AND t.resource_id = p.id::text AND t.locale = 'ar' AND t.key = 'body_html'))`},
}

func (s *Service) seoAudit(ctx context.Context, p StoreProfile) ([]Finding, error) {
	var out []Finding
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		for _, a := range seoChecks {
			if a.needAR && !contains(p.Languages, "ar") {
				continue
			}
			rows, err := tx.Query(ctx, a.q)
			if err != nil {
				return err
			}
			type row struct{ ref, title string }
			list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
				var x row
				return x, r.Scan(&x.ref, &x.title)
			})
			if err != nil {
				return err
			}
			if len(list) == 0 {
				continue
			}
			f := Finding{Code: a.code, Severity: a.severity, Title: a.title, Count: len(list), Fix: a.fix, weight: a.weight, Examples: []string{}}
			for i, x := range list {
				if i == 10 {
					break
				}
				f.Examples = append(f.Examples, x.ref+" "+truncate(x.title, 60))
			}
			out = append(out, f)
		}
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].weight*min(out[i].Count, 50) > out[j].weight*min(out[j].Count, 50) })
	if out == nil {
		out = []Finding{}
	}
	return out, err
}
