package render

import (
	"math"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/features"
)

// reviewsObj is product.reviews (store feature "reviews"): the summary and
// one page of published reviews. ?reviews_page= and ?reviews_sort=
// (newest | highest | lowest | helpful) page and sort them; the section
// rendering API re-renders just the reviews section with them.
func (st *state) reviewsObj(productID uuid.UUID, count int) any {
	if !st.featureOn(features.Reviews) {
		return nil
	}
	const per = 10
	o := newObj("reviews", "", map[string]any{"count": count, "form_url": "/apps/reviews", "per_page": per})
	o.lazy = func(k string) (any, bool) {
		switch k {
		case "summary":
			return st.reviewSummary(productID), true
		case "items", "sort", "page", "pages":
			page := max(1, atoi(st.query("reviews_page")))
			sort := st.query("reviews_sort")
			order := map[string]string{"highest": "rating DESC, created_at DESC", "lowest": "rating, created_at DESC",
				"helpful": "helpful_count DESC, created_at DESC"}[sort]
			if order == "" {
				sort, order = "newest", "created_at DESC"
			}
			items := []any{}
			rows, err := st.tx.Query(st.ctx, `SELECT id, author_name, rating, title, body, verified_buyer, created_at, reply, replied_at, helpful_count
				FROM product_reviews WHERE product_id = $1 AND status = 'published' ORDER BY `+order+` LIMIT $2 OFFSET $3`, productID, per, (page-1)*per)
			if err != nil {
				st.logErr("reviews", err)
			} else {
				for rows.Next() {
					var id uuid.UUID
					var name, title, body, reply string
					var rating, helpful int
					var verified bool
					var created time.Time
					var replied *time.Time
					if err := rows.Scan(&id, &name, &rating, &title, &body, &verified, &created, &reply, &replied, &helpful); err != nil {
						st.logErr("reviews", err)
						break
					}
					items = append(items, newObj("review", title, map[string]any{"id": id.String(), "author": name, "rating": rating, "title": title,
						"body": body, "verified_buyer": verified, "created_at": created, "reply": reply, "replied_at": replied,
						"helpful_count": helpful, "vote_url": "/apps/reviews/" + id.String() + "/vote"}))
				}
				rows.Close()
			}
			pages := (count + per - 1) / per
			o.Set("items", items)
			o.Set("sort", sort)
			o.Set("page", page)
			o.Set("pages", max(pages, 1))
			return o.fields[k], true
		}
		return nil, false
	}
	return o
}

func (st *state) reviewSummary(productID uuid.UUID) map[string]any {
	counts := map[int]int{}
	total, sum := 0, 0
	rows, err := st.tx.Query(st.ctx, `SELECT rating, count(*) FROM product_reviews WHERE product_id = $1 AND status = 'published' GROUP BY rating`, productID)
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
