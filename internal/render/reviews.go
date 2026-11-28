package render

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/storelinks"
)

// reviewsObj is product.reviews (store feature "reviews"): the summary and
// one page of published reviews. ?reviews_page= and ?reviews_sort=
// (newest | highest | lowest | helpful) page and sort them, ?reviews_rating=
// (1–5) and ?reviews_photos=1 filter them (specs-v2/48); the section
// rendering API re-renders just the reviews section with them.
func (st *state) reviewsObj(productID uuid.UUID, count int) any {
	if !st.featureOn(features.Reviews) {
		return nil
	}
	return st.reviewList(&productID, count)
}

// storeReviewsObj is shop.reviews: reviews of the store itself (when the
// store takes them), and the featured reviews of any kind for carousels.
func (st *state) storeReviewsObj() any {
	if !st.featureOn(features.Reviews) {
		return nil
	}
	o := st.reviewList(nil, -1).(*Obj)
	o.Set("enabled", st.features().Bool(features.Reviews, "store_reviews"))
	inner := o.lazy
	o.lazy = func(k string) (any, bool) {
		if k == "featured" {
			return st.featuredReviews(), true
		}
		return inner(k)
	}
	return o
}

const reviewPer = 10

func (st *state) reviewList(productID *uuid.UUID, count int) any {
	o := newObj("reviews", "", map[string]any{"form_url": "/apps/reviews", "per_page": reviewPer,
		"photos_enabled": st.features().Bool(features.Reviews, "photos")})
	if count >= 0 {
		o.Set("count", count)
	}
	where := `product_id = $1`
	arg := any(productID)
	if productID == nil {
		where, arg = `kind = 'store' AND $1::uuid IS NULL`, nil
	}
	o.lazy = func(k string) (any, bool) {
		switch k {
		case "count":
			n := 0
			_ = st.tx.QueryRow(st.ctx, `SELECT count(*) FROM product_reviews WHERE `+where+` AND status = 'published'`, arg).Scan(&n)
			o.Set("count", n)
			return n, true
		case "summary":
			return st.reviewSummaryWhere(where, arg), true
		case "items", "sort", "page", "pages", "rating", "photos":
			page := max(1, atoi(st.query("reviews_page")))
			sort := st.query("reviews_sort")
			order := map[string]string{"highest": "rating DESC, created_at DESC", "lowest": "rating, created_at DESC",
				"helpful": "helpful_count DESC, created_at DESC"}[sort]
			if order == "" {
				sort, order = "newest", "featured DESC, created_at DESC"
			}
			rating := atoi(st.query("reviews_rating"))
			if rating < 1 || rating > 5 {
				rating = 0
			}
			photos := st.query("reviews_photos") == "1"
			filter := ` AND ($4 = 0 OR rating = $4) AND ($5 = false OR EXISTS (SELECT 1 FROM review_media m WHERE m.review_id = product_reviews.id AND m.status = 'approved'))`
			items := st.reviewItems(`SELECT id, author_name, rating, title, body, verified_buyer, created_at, reply, replied_at, helpful_count, featured, product_id
				FROM product_reviews WHERE `+where+` AND status = 'published'`+filter+` ORDER BY `+order+` LIMIT $2 OFFSET $3`,
				arg, reviewPer, (page-1)*reviewPer, rating, photos)
			total := 0
			_ = st.tx.QueryRow(st.ctx, `SELECT count(*) FROM product_reviews WHERE `+where+` AND status = 'published'`+
				` AND ($2 = 0 OR rating = $2) AND ($3 = false OR EXISTS (SELECT 1 FROM review_media m WHERE m.review_id = product_reviews.id AND m.status = 'approved'))`,
				arg, rating, photos).Scan(&total)
			o.Set("items", items)
			o.Set("sort", sort)
			o.Set("page", page)
			o.Set("rating", rating)
			o.Set("photos", photos)
			o.Set("pages", max((total+reviewPer-1)/reviewPer, 1))
			return o.fields[k], true
		}
		return nil, false
	}
	return o
}

// featuredReviews: up to 12 the merchant featured (carousels).
func (st *state) featuredReviews() []any {
	return st.reviewItems(`SELECT id, author_name, rating, title, body, verified_buyer, created_at, reply, replied_at, helpful_count, featured, product_id
		FROM product_reviews WHERE featured AND status = 'published' ORDER BY published_at DESC NULLS LAST LIMIT 12`)
}

// reviewItems turns rows into review objects, with approved photos, the
// product (for featured reviews) and names as the store shows them.
func (st *state) reviewItems(q string, args ...any) []any {
	items := []any{}
	rows, err := st.tx.Query(st.ctx, q, args...)
	if err != nil {
		st.logErr("reviews", err)
		return items
	}
	type rec struct {
		id                       uuid.UUID
		name, title, body, reply string
		rating, helpful          int
		verified, featured       bool
		created                  time.Time
		replied                  *time.Time
		product                  *uuid.UUID
	}
	var list []rec
	for rows.Next() {
		var r rec
		if err := rows.Scan(&r.id, &r.name, &r.rating, &r.title, &r.body, &r.verified, &r.created, &r.reply, &r.replied, &r.helpful, &r.featured, &r.product); err != nil {
			st.logErr("reviews", err)
			break
		}
		list = append(list, r)
	}
	rows.Close()
	if len(list) == 0 {
		return items
	}
	var ids []uuid.UUID
	for _, r := range list {
		ids = append(ids, r.id)
	}
	photos := st.reviewPhotos(ids)
	// The product of each review (featured carousels link to it).
	type prod struct{ title, handle string }
	prods := map[uuid.UUID]prod{}
	var pids []uuid.UUID
	for _, r := range list {
		if r.product != nil {
			pids = append(pids, *r.product)
		}
	}
	if len(pids) > 0 {
		if rows, err := st.tx.Query(st.ctx, `SELECT id, title, handle FROM products WHERE id = ANY($1) AND deleted_at IS NULL`, pids); err == nil {
			for rows.Next() {
				var id uuid.UUID
				var p prod
				if rows.Scan(&id, &p.title, &p.handle) == nil {
					prods[id] = p
				}
			}
			rows.Close()
		}
	}
	short := st.features().String(features.Reviews, "author_display") != "full"
	for _, r := range list {
		name := r.name
		if short {
			name = shortName(name)
		}
		fields := map[string]any{"id": r.id.String(), "author": name, "rating": r.rating, "title": r.title,
			"body": r.body, "verified_buyer": r.verified, "created_at": r.created, "reply": r.reply, "replied_at": r.replied,
			"helpful_count": r.helpful, "featured": r.featured, "vote_url": "/apps/reviews/" + r.id.String() + "/vote",
			"photos": photos[r.id], "kind": "store"}
		if r.product != nil {
			fields["kind"], fields["product_id"] = "product", r.product.String()
			if p, ok := prods[*r.product]; ok {
				fields["product_title"], fields["product_url"] = p.title, st.l.localURL(storelinks.ProductPath(p.handle))
			}
		}
		items = append(items, newObj("review", r.title, fields))
	}
	return items
}

// reviewPhotos: each review's approved photos and videos.
func (st *state) reviewPhotos(reviewIDs []uuid.UUID) map[uuid.UUID][]any {
	out := map[uuid.UUID][]any{}
	rows, err := st.tx.Query(st.ctx, `SELECT review_id, asset_id, kind FROM review_media WHERE review_id = ANY($1) AND status = 'approved' ORDER BY position`, reviewIDs)
	if err != nil {
		st.logErr("review photos", err)
		return out
	}
	type m struct {
		review, asset uuid.UUID
		kind          string
	}
	var list []m
	var assets []uuid.UUID
	for rows.Next() {
		var x m
		if rows.Scan(&x.review, &x.asset, &x.kind) == nil {
			list = append(list, x)
			assets = append(assets, x.asset)
		}
	}
	rows.Close()
	if len(assets) == 0 || st.r.media == nil {
		return out
	}
	views, err := st.r.media.Views(st.ctx, st.tx, assets)
	if err != nil {
		st.logErr("review photos", err)
		return out
	}
	for _, x := range list {
		a, ok := views[x.asset]
		if !ok || a.URL == "" {
			continue
		}
		thumb := a.URL
		for _, v := range a.Variants {
			if v.Format == "webp" && v.Width >= 200 && v.Width <= 800 {
				thumb = v.URL
				break
			}
		}
		out[x.review] = append(out[x.review], map[string]any{"kind": x.kind, "url": a.URL, "thumb": thumb, "alt": a.Alt})
	}
	return out
}

// shortName: "Noor Hassan" → "Noor H." (the store's display policy).
func shortName(n string) string {
	parts := strings.Fields(n)
	if len(parts) < 2 {
		return n
	}
	last := []rune(parts[len(parts)-1])
	if len(last) == 0 || strings.HasSuffix(parts[len(parts)-1], ".") {
		return n
	}
	return parts[0] + " " + string(last[0]) + "."
}

func (st *state) reviewSummary(productID uuid.UUID) map[string]any {
	return st.reviewSummaryWhere(`product_id = $1`, productID)
}

func (st *state) reviewSummaryWhere(where string, arg any) map[string]any {
	counts := map[int]int{}
	total, sum := 0, 0
	rows, err := st.tx.Query(st.ctx, `SELECT rating, count(*) FROM product_reviews WHERE `+where+` AND status = 'published' GROUP BY rating`, arg)
	if err != nil {
		st.logErr("review summary", err)
		return map[string]any{"average": 0, "count": 0, "histogram": []any{}}
	}
	for rows.Next() {
		var r, n int
		if rows.Scan(&r, &n) == nil {
			counts[r] = n
			total += n
			sum += r * n
		}
	}
	rows.Close()
	hist := make([]any, 0, 5)
	for r := 5; r >= 1; r-- {
		pct := 0
		if total > 0 {
			pct = counts[r] * 100 / total
		}
		hist = append(hist, map[string]any{"stars": r, "count": counts[r], "percent": pct})
	}
	avg := 0.0
	if total > 0 {
		avg = math.Round(float64(sum)/float64(total)*10) / 10
	}
	return map[string]any{"average": avg, "average_text": strconv.FormatFloat(avg, 'f', 1, 64), "count": total, "histogram": hist}
}
