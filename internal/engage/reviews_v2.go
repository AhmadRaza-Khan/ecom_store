package engage

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Product reviews, V2 (specs-v2/48): photos and videos (approved before they
// show), spam signals, featured reviews, store reviews, a thank-you code for
// photo reviews, CSV imports from other review apps, and webhooks.

// SetMedia stores review photos (24); SetDiscounts issues photo-review codes (16).
func (s *Service) SetMedia(m *media.Service)         { s.media = m }
func (s *Service) SetDiscounts(d *discounts.Service) { s.discounts = d }

type ReviewMedia struct {
	ID      uuid.UUID `json:"id"`
	AssetID uuid.UUID `json:"asset_id"`
	Kind    string    `json:"kind"`   // image | video
	Status  string    `json:"status"` // pending | approved | rejected
	URL     string    `json:"url"`
	Preview string    `json:"preview"`
}

// ---------- photos ----------

const (
	maxReviewFiles = 5
	maxReviewForm  = 60 << 20
)

type reviewFile struct {
	name string
	data []byte
}

// reviewAsset is a stored upload and its kind.
type reviewAsset struct {
	ID   uuid.UUID
	Kind string
}

// readReviewForm reads a multipart review: the fields and up to 5 files.
func readReviewForm(w http.ResponseWriter, r *http.Request) (reviewInput, []reviewFile, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxReviewForm)
	if err := r.ParseMultipartForm(8 << 20); err != nil { //nolint:gosec // G120: the body is capped by MaxBytesReader above
		return reviewInput{}, nil, fieldErr("photos", "too_large", "Photos and videos can be at most 10 MB and 50 MB.")
	}
	f := r.MultipartForm
	val := func(k string) string {
		if v := f.Value[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	in := reviewInput{Kind: val("kind"), Title: val("title"), Body: val("body"), Name: val("name"), Email: val("email"), Token: val("token"),
		Website: val("website")}
	in.Rating, _ = strconv.Atoi(val("rating"))
	if v, err := uuid.Parse(val("product_id")); err == nil {
		in.ProductID = v
	}
	heads := f.File["photos"]
	if len(heads) > maxReviewFiles {
		return in, nil, fieldErr("photos", "too_many", "Add up to 5 photos or videos.")
	}
	var files []reviewFile
	for _, h := range heads {
		fh, err := h.Open()
		if err != nil {
			return in, nil, err
		}
		data, err := io.ReadAll(io.LimitReader(fh, 50<<20+1))
		_ = fh.Close()
		if err != nil {
			return in, nil, err
		}
		files = append(files, reviewFile{name: h.Filename, data: data})
	}
	return in, files, nil
}

// storeReviewFiles saves the uploads under the "review" purpose (type and
// size checked by content), as the platform: shoppers have no permission.
func (s *Service) storeReviewFiles(ctx context.Context, files []reviewFile) ([]reviewAsset, error) {
	if len(files) == 0 {
		return nil, nil
	}
	if s.media == nil {
		return nil, fieldErr("photos", "unavailable", "Photos can't be added right now.")
	}
	sys := authz.WithEffective(ctx, authz.Effective{StoreID: current(ctx).ID, Kind: "system", ActorName: "Review photo",
		Permissions: []authz.Permission{authz.ReviewsModerate}})
	var out []reviewAsset
	for _, f := range files {
		a, err := s.media.ImportBytes(sys, "review", f.name, f.data)
		if err != nil {
			var p *errs.Error
			if errors.As(err, &p) {
				return nil, fieldErr("photos", strings.TrimPrefix(p.Code, "invalid_"), p.Message)
			}
			return nil, err
		}
		out = append(out, reviewAsset{ID: a.ID, Kind: a.Kind})
	}
	return out, nil
}

// dropReviewFiles deletes uploads whose review wasn't saved.
func (s *Service) dropReviewFiles(ctx context.Context, files []reviewAsset) {
	if s.media == nil || len(files) == 0 {
		return
	}
	sys := authz.WithEffective(ctx, authz.Effective{StoreID: current(ctx).ID, Kind: "system", ActorName: "Review photo",
		Permissions: []authz.Permission{authz.ReviewsModerate, authz.SettingsFiles}})
	for _, f := range files {
		if err := s.media.Delete(sys, f.ID, true); err != nil {
			s.log.WarnContext(ctx, "review photo cleanup", "asset_id", f.ID, "error", err)
		}
	}
}

func addReviewMedia(ctx context.Context, tx db.TenantTx, reviewID uuid.UUID, a reviewAsset, pos int) error {
	kind := "image"
	if a.Kind == "video" {
		kind = "video"
	}
	_, err := tx.Exec(ctx, `INSERT INTO review_media (store_id, id, review_id, asset_id, kind, position) VALUES ($1, $2, $3, $4, $5, $6)`,
		tx.StoreID(), ids.New(), reviewID, a.ID, kind, pos)
	return err
}

// withMedia fills the reviews' photos (approved only, for shoppers).
func (s *Service) withMedia(ctx context.Context, tx db.TenantTx, list []Review, approvedOnly bool) error {
	if len(list) == 0 {
		return nil
	}
	idx := map[uuid.UUID]int{}
	var reviewIDs []uuid.UUID
	for i, r := range list {
		idx[r.ID] = i
		reviewIDs = append(reviewIDs, r.ID)
	}
	rows, err := tx.Query(ctx, `SELECT id, review_id, asset_id, kind, status FROM review_media
		WHERE review_id = ANY($1) AND ($2 = false OR status = 'approved') ORDER BY position`, reviewIDs, approvedOnly)
	if err != nil {
		return err
	}
	type m struct {
		ReviewMedia
		review uuid.UUID
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (m, error) {
		var x m
		return x, r.Scan(&x.ID, &x.review, &x.AssetID, &x.Kind, &x.Status)
	})
	if err != nil {
		return err
	}
	var assets []uuid.UUID
	for _, x := range got {
		assets = append(assets, x.AssetID)
	}
	views := map[uuid.UUID]media.Asset{}
	if s.media != nil && len(assets) > 0 {
		if views, err = s.media.Views(ctx, tx, assets); err != nil {
			return err
		}
	}
	for _, x := range got {
		if a, ok := views[x.AssetID]; ok {
			x.URL, x.Preview = a.URL, mediaPreview(a)
		}
		i := idx[x.review]
		list[i].Media = append(list[i].Media, x.ReviewMedia)
	}
	return nil
}

// mediaPreview is a small webp rendition, else the original.
func mediaPreview(a media.Asset) string {
	best, bestW := "", 0
	for _, v := range a.Variants {
		if v.Format == "webp" && v.Width >= 200 && (bestW == 0 || v.Width < bestW) {
			best, bestW = v.URL, v.Width
		}
	}
	if best == "" {
		return a.URL
	}
	return best
}

func (s *Service) loadReview(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Review, error) {
	q := `SELECT ` + reviewCols + reviewFrom + ` WHERE r.id = $1`
	if lock {
		q += ` FOR UPDATE OF r`
	}
	rv, err := scanReview(tx.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return rv, ErrNotFound
	}
	if err != nil {
		return rv, err
	}
	list := []Review{rv}
	err = s.withMedia(ctx, tx, list, false)
	return list[0], err
}

// emitReview: the reviews/create and reviews/update webhooks.
func (s *Service) emitReview(ctx context.Context, tx db.TenantTx, typ string, rv Review) error {
	data := map[string]any{"id": rv.ID.String(), "kind": rv.Kind, "rating": rv.Rating, "status": rv.Status, "verified_buyer": rv.VerifiedBuyer}
	if rv.ProductID != nil {
		data["product_id"] = rv.ProductID.String()
	}
	return s.events.Emit(ctx, tx, typ, outbox.Resource{Type: "review", ID: rv.ID.String()}, data)
}

// ---------- spam ----------

// Words reviews mustn't carry (English and Arabic, both common spellings).
// Kept short and certain: a match marks the review spam for the merchant
// to look at, it never deletes anything.
var (
	badWords = []string{
		"fuck", "shit", "bitch", "cunt", "asshole", "bastard", "dick", "pussy", "whore", "slut", "nigger", "faggot",
		"كس", "زب", "شرموط", "شرموطة", "قحبة", "منيوك", "منيك", "خول", "عرص", "متناك", "لعن ابو", "كلب ابن كلب", "ابن الكلب", "يلعن",
	}
	linkRe    = regexp.MustCompile(`(?i)(https?://|www\.|\b[a-z0-9-]+\.(com|net|org|shop|store|xyz|top|ru|cn|info|biz)\b)`)
	contactRe = regexp.MustCompile(`(?i)([a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}|\+?\d[\d\s-]{8,}\d|wa\.me|t\.me)`)
)

// spamSignals names what looks like spam; "link" alone only holds a review
// for a person to check.
func spamSignals(title, body, name string) []string {
	text := strings.ToLower(title + " " + body + " " + name)
	out := []string{}
	if linkRe.MatchString(text) {
		out = append(out, "link")
	}
	if contactRe.MatchString(title + " " + body) {
		out = append(out, "contact_details")
	}
	words := strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && r != ' ' })
	joined := " " + strings.Join(words, " ") + " "
	for _, w := range badWords {
		if strings.Contains(joined, " "+w+" ") {
			out = append(out, "profanity")
			break
		}
	}
	if repeated(text, 8) {
		out = append(out, "repeated_characters")
	}
	if letters := []rune(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) && r < 128 {
			return r
		}
		return -1
	}, title+body)); len(letters) >= 30 {
		upper := 0
		for _, r := range letters {
			if unicode.IsUpper(r) {
				upper++
			}
		}
		if upper*10 >= len(letters)*8 {
			out = append(out, "shouting")
		}
	}
	return out
}

// repeated: some character n times in a row ("soooooooo").
func repeated(s string, n int) bool {
	run, last := 0, rune(-1)
	for _, r := range s {
		if r == last && !unicode.IsSpace(r) {
			run++
			if run >= n {
				return true
			}
		} else {
			run, last = 1, r
		}
	}
	return false
}

// burst: several reviews from the same address in a day (fake review signal).
func burst(ctx context.Context, tx db.TenantTx, ip string) bool {
	var n int
	_ = tx.QueryRow(ctx, `SELECT count(*) FROM product_reviews WHERE ip = $1::inet AND created_at > now() - interval '24 hours'`, ip).Scan(&n)
	return n >= 3
}

// ---------- moderation of photos ----------

// ModerateMedia approves or rejects one photo or video.
func (s *Service) ModerateMedia(ctx context.Context, reviewID, mediaID uuid.UUID, status string) (Review, error) {
	if err := authz.Require(ctx, authz.ReviewsModerate); err != nil {
		return Review{}, err
	}
	if status != "approved" && status != "rejected" && status != "pending" {
		return Review{}, fieldErr("status", "invalid", "Choose approved or rejected.")
	}
	var out Review
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE review_media SET status = $3 WHERE id = $2 AND review_id = $1`, reviewID, mediaID, status)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if out, err = s.loadReview(ctx, tx, reviewID, true); err != nil {
			return err
		}
		if err := s.reward(ctx, tx, &out); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "review.media_moderated", ResourceType: "review", ResourceID: reviewID.String(),
			Metadata: map[string]any{"media_id": mediaID, "status": status}}); err != nil {
			return err
		}
		if err := s.emitReview(ctx, tx, "review.updated", out); err != nil {
			return err
		}
		return s.purgeProduct(ctx, tx, out.ProductID)
	})
	return out, err
}

func (s *Service) purgeProduct(ctx context.Context, tx db.TenantTx, product *uuid.UUID) error {
	if product == nil {
		return nil
	}
	return s.events.Emit(ctx, tx, "product.updated", outbox.Resource{Type: "product", ID: product.String()}, map[string]any{"reason": "reviews"})
}

// reward sends the photo-review thank-you code once: a published review
// with an approved photo, from someone with an email (specs-v2/48 §1:
// for the photo, whatever the rating).
func (s *Service) reward(ctx context.Context, tx db.TenantTx, rv *Review) error {
	set := s.set(ctx, tx)
	pct := set.Int(features.Reviews, "photo_reward_percent")
	if pct <= 0 || s.discounts == nil || rv.Status != "published" || rv.RewardCode != "" || rv.AuthorEmail == "" {
		return nil
	}
	approved := false
	for _, m := range rv.Media {
		approved = approved || m.Status == "approved"
	}
	if !approved {
		return nil
	}
	code, err := s.discounts.IssueCode(ctx, tx, "review_photo_reward", "Thank you for your photo review", int(pct), 60*24*time.Hour, "THANKS")
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE product_reviews SET reward_code = $2 WHERE id = $1`, rv.ID, code); err != nil {
		return err
	}
	rv.RewardCode = code
	return s.notify.Send(ctx, tx, notify.Email{Type: "review_reward", To: rv.AuthorEmail, Name: rv.AuthorName, Locale: rv.Locale,
		EventID: "review_reward:" + rv.ID.String(), RelatedType: "review", RelatedID: rv.ID.String(), Link: s.links(ctx).Home(),
		Vars: map[string]string{"code": code, "percent": strconv.FormatInt(pct, 10)}})
}

// ---------- import ----------

type ImportResult struct {
	Imported int      `json:"imported"`
	Skipped  int      `json:"skipped"`
	Format   string   `json:"format"` // judgeme | loox | shopify | sooquna
	Errors   []string `json:"errors"` // "row 12: product not found"
}

// column names per format (lowercase), for the fields we keep.
var importFormats = []struct {
	name                                                    string
	detect                                                  []string
	handle, rating, title, body, author, email, date, state string
	reply, verified                                         string
}{
	{name: "judgeme", detect: []string{"reviewer_name", "product_handle", "rating"}, handle: "product_handle", rating: "rating", title: "title",
		body: "body", author: "reviewer_name", email: "reviewer_email", date: "review_date", state: "curated", reply: "reply"},
	{name: "loox", detect: []string{"nickname", "handle", "rating", "review"}, handle: "handle", rating: "rating", body: "review",
		author: "nickname", email: "email", date: "date", state: "status", verified: "verified_purchase"},
	{name: "shopify", detect: []string{"product_handle", "author", "rating", "body"}, handle: "product_handle", rating: "rating", title: "title",
		body: "body", author: "author", email: "email", date: "created_at", state: "state", reply: "reply"},
}

// ImportReviews reads a review app's CSV export (Judge.me, Loox, Shopify
// Product Reviews), matches products by handle and keeps their published
// or hidden state. Photos stay with the old app (links in a CSV can't be
// checked as uploads are).
func (s *Service) ImportReviews(ctx context.Context, data []byte) (ImportResult, error) {
	if err := authz.Require(ctx, authz.ReviewsModerate); err != nil {
		return ImportResult{}, err
	}
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	cr := csv.NewReader(bytes.NewReader(data))
	cr.FieldsPerRecord = -1
	head, err := cr.Read()
	if err != nil {
		return ImportResult{}, fieldErr("file", "invalid", "This isn't a CSV file.")
	}
	col := map[string]int{}
	for i, h := range head {
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	out := ImportResult{Errors: []string{}}
	fi := -1
	for i, f := range importFormats {
		ok := true
		for _, c := range f.detect {
			_, has := col[c]
			ok = ok && has
		}
		if ok {
			fi = i
			break
		}
	}
	if fi < 0 {
		return out, fieldErr("file", "unknown_format", "Use a review export from Judge.me, Loox or Shopify Product Reviews.")
	}
	f := importFormats[fi]
	out.Format = f.name
	get := func(rec []string, name string) string {
		if i, ok := col[name]; ok && name != "" && i < len(rec) {
			return strings.TrimSpace(rec[i])
		}
		return ""
	}
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		touched := map[uuid.UUID]bool{}
		for n := 2; ; n++ {
			rec, err := cr.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				out.Errors = append(out.Errors, fmt.Sprintf("row %d: unreadable", n))
				continue
			}
			if out.Imported+out.Skipped >= 20000 {
				out.Errors = append(out.Errors, "stopped after 20,000 rows")
				break
			}
			handle := get(rec, f.handle)
			var product uuid.UUID
			if err := tx.QueryRow(ctx, `SELECT id FROM products WHERE handle = $1 AND deleted_at IS NULL`, handle).Scan(&product); err != nil {
				out.Skipped++
				out.Errors = append(out.Errors, fmt.Sprintf("row %d: no product with handle %q", n, handle))
				continue
			}
			rating, _ := strconv.Atoi(get(rec, f.rating))
			author := get(rec, f.author)
			if author == "" {
				author = "Customer"
			}
			if rating < 1 || rating > 5 {
				out.Skipped++
				out.Errors = append(out.Errors, fmt.Sprintf("row %d: the rating must be 1 to 5", n))
				continue
			}
			status := "published"
			switch strings.ToLower(get(rec, f.state)) {
			case "unpublished", "hidden", "rejected", "not-curated", "spam", "pending":
				status = "pending"
			}
			created := time.Now()
			for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05 MST", "2006-01-02 15:04:05", "2006-01-02", "01/02/2006"} {
				if t, err := time.Parse(layout, get(rec, f.date)); err == nil {
					created = t
					break
				}
			}
			var email *string
			if e := strings.ToLower(get(rec, f.email)); e != "" && strings.Contains(e, "@") {
				email = &e
			}
			verified := strings.EqualFold(get(rec, f.verified), "true") || get(rec, f.verified) == "1"
			reply := get(rec, f.reply)
			tag, err := tx.Exec(ctx, `INSERT INTO product_reviews (store_id, id, kind, product_id, author_name, author_email, rating, title, body, verified_buyer,
				  status, source, reply, replied_at, created_at, published_at)
				VALUES ($1, $2, 'product', $3, $4, $5, $6, $7, $8, $9, $10, 'import', $11, CASE WHEN $11 <> '' THEN $12::timestamptz END, $12,
				  CASE WHEN $10 = 'published' THEN $12::timestamptz END)
				ON CONFLICT DO NOTHING`, tx.StoreID(), ids.New(), product, clip(author, 80), email, rating, clip(get(rec, f.title), 150),
				clip(get(rec, f.body), 5000), verified, status, clip(reply, 2000), created)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				out.Skipped++ // the same reviewer reviewed it already
				continue
			}
			out.Imported++
			touched[product] = true
		}
		for p := range touched {
			if err := s.refreshRating(ctx, tx, &p); err != nil {
				return err
			}
		}
		if len(out.Errors) > 100 {
			out.Errors = append(out.Errors[:100], fmt.Sprintf("…and %d more", len(out.Errors)-100))
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "reviews.imported", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"format": out.Format, "imported": out.Imported, "skipped": out.Skipped}})
	})
	return out, err
}
