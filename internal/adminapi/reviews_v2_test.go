package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/testutil/s3test"
)

func tinyPNG(t *testing.T) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for x := range 4 {
		for y := range 4 {
			img.Set(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, img))
	return b.Bytes()
}

// Spam signals, photos (approved before they show, then a thank-you code),
// featured reviews, rating filters, store reviews, CSV import, webhooks.
func TestReviewsV2(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	var productID, handle string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT p.id::text, p.handle FROM variants v JOIN products p ON p.id = v.product_id WHERE v.id = $1`,
		variant).Scan(&productID, &handle))
	e.svc.Media.SetStorage(storage.New(s3test.New(t)))
	e.setFeature("reviews", ptrBool(true), map[string]any{"photo_reward_percent": 10, "store_reviews": true})
	owner := plain(e.ownerID)

	// Spam: rude words are kept apart (the writer just sees "pending");
	// a link only waits for a person.
	s := e.storefront()
	status, out := s.app(http.MethodPost, "/apps/reviews", map[string]any{"product_id": productID, "rating": 5, "body": "what a shit shirt",
		"name": "Troll", "email": "troll@example.com"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, "pending", out["status"])
	var st string
	var reasons []string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status, spam_reasons FROM product_reviews WHERE id = $1`, out["id"]).Scan(&st, &reasons))
	assert.Equal(t, "spam", st)
	assert.Contains(t, reasons, "profanity")
	status, out = s.app(http.MethodPost, "/apps/reviews", map[string]any{"product_id": productID, "rating": 5, "body": "See www.example.com",
		"name": "Linker", "email": "link@example.com"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status FROM product_reviews WHERE id = $1`, out["id"]).Scan(&st))
	assert.Equal(t, "pending", st)

	// A review with a photo (multipart): text published, the photo waits.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range map[string]string{"product_id": productID, "rating": "5", "title": "Great", "body": "Love it", "name": "Noor Hassan",
		"email": "noor.photo@example.com"} {
		require.NoError(t, mw.WriteField(k, v))
	}
	fw, err := mw.CreateFormFile("photos", "me.png")
	require.NoError(t, err)
	_, _ = fw.Write(tinyPNG(t))
	require.NoError(t, mw.Close())
	res, raw := s.do(http.MethodPost, "/apps/reviews", mw.FormDataContentType(), &body, sfHeader, "1", "Origin", "https://shop.sooquna.test")
	require.Equal(t, http.StatusCreated, res.StatusCode, "%s", raw)
	var created map[string]any
	require.NoError(t, json.Unmarshal(raw, &created))
	reviewID := created["id"].(string)
	assert.Equal(t, "published", created["status"])

	status, list := e.do(owner, http.MethodGet, e.store("/reviews?photos=pending"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	require.Len(t, list["data"], 1)
	assert.Equal(t, float64(1), list["counts"].(map[string]any)["photos_pending"])
	assert.Equal(t, float64(1), list["counts"].(map[string]any)["spam"])
	rv := list["data"].([]any)[0].(map[string]any)
	media := rv["media"].([]any)
	require.Len(t, media, 1)
	m := media[0].(map[string]any)
	assert.Equal(t, "pending", m["status"])
	_, page := s.page("/products/" + handle)
	assert.Contains(t, page, "Love it")
	assert.NotContains(t, page, `class="review__photos"`, "not before it's approved")
	assert.Contains(t, page, "Noor H.", "names as first name and initial (the default)")

	// The upload is processed in the background (sanitized, resized): done here as the worker would.
	_, err = e.owner.Exec(context.Background(), `UPDATE assets SET status = 'ready', storage_key = 'stores/test/review.png' WHERE id = $1`, m["asset_id"])
	require.NoError(t, err)
	status, out = e.do(owner, http.MethodPatch, e.store("/reviews/"+reviewID+"/media/"+m["id"].(string)), map[string]any{"status": "approved"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotEmpty(t, out["reward_code"], "the photo-review thank-you code")
	assert.Len(t, e.queuedEmails("review_reward"), 1)
	e.drainEvents() // the product's cached pages are purged
	_, page = s.page("/products/" + handle)
	assert.Contains(t, page, `class="review__photos"`)

	// Featured, and the rating filter.
	status, out = e.do(owner, http.MethodPatch, e.store("/reviews/"+reviewID), map[string]any{"featured": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, out["featured"])
	e.drainEvents()
	_, page = s.page("/products/" + handle + "?reviews_rating=1")
	assert.NotContains(t, page, "Love it", "only 1-star reviews")

	// A store review.
	status, out = s.app(http.MethodPost, "/apps/reviews", map[string]any{"kind": "store", "rating": 4, "body": "Fast delivery to Doha",
		"name": "Sara", "email": "sara@example.com"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	status, list = e.do(owner, http.MethodGet, e.store("/reviews?kind=store&status="), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	require.Len(t, list["data"], 1)
	assert.Equal(t, "store", list["data"].([]any)[0].(map[string]any)["kind"])

	// Import from Judge.me: matched by handle, the unknown one reported.
	csv := "title,body,rating,review_date,source,curated,reviewer_name,reviewer_email,product_id,product_handle,reply\n" +
		"Nice,Good quality,4,2026-01-05,web,ok,Ali,ali@example.com,1," + handle + ",Thanks Ali\n" +
		"Hmm,Who?,3,2026-01-06,web,ok,Bo,bo@example.com,2,no-such-product,\n"
	code, rawImport := e.raw(http.MethodPost, e.store("/reviews/import"), "text/csv", []byte(csv))
	require.Equal(t, http.StatusOK, code, "%s", rawImport)
	var imp map[string]any
	require.NoError(t, json.Unmarshal(rawImport, &imp))
	assert.Equal(t, "judgeme", imp["format"])
	assert.Equal(t, float64(1), imp["imported"])
	assert.Equal(t, float64(1), imp["skipped"])
	assert.Contains(t, strings.Join(toStrings(imp["errors"]), " "), "no-such-product")
	code, _ = e.raw(http.MethodPost, e.store("/reviews/import"), "text/csv", []byte("a,b\n1,2\n"))
	assert.Equal(t, http.StatusUnprocessableEntity, code, "not a known export")

	// Webhook events.
	var events int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM river_job WHERE args::text LIKE '%"review.created"%' OR args::text LIKE '%"review.updated"%'`).Scan(&events))
	assert.Positive(t, events)

	// Google's product ratings feed, beside a Google product feed.
	status, feed := e.do(owner, http.MethodPost, e.store("/feeds"), map[string]any{"channel": "google", "name": "Google", "locale": "en", "country": "QA"})
	require.Equal(t, http.StatusCreated, status, "%v", feed)
	ratings, err := url.Parse(feed["reviews_url"].(string))
	require.NoError(t, err)
	_, xmlBody := s.page(ratings.Path)
	assert.Contains(t, xmlBody, "<version>2.3</version>")
	assert.Contains(t, xmlBody, "Love it", "published reviews")
	assert.NotContains(t, xmlBody, "shit shirt", "never spam")

	// Reports.
	for _, r := range []string{"review_volume", "reviewed_products"} {
		status, rep := e.do(owner, http.MethodGet, e.store("/analytics/reports/"+r), nil)
		assert.Equal(t, http.StatusOK, status, "%s: %v", r, rep)
	}
}

func toStrings(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
