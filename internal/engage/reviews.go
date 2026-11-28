package engage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Product reviews (store feature "reviews"). A review is published right
// away or waits for the merchant, by the store's rule; verified-buyer
// badges come from an order that included the product (signed in, or the
// link in a review request email).

type Review struct {
	ID             uuid.UUID     `json:"id"`
	Kind           string        `json:"kind"` // product | store
	ProductID      *uuid.UUID    `json:"product_id"`
	ProductTitle   string        `json:"product_title,omitempty"`
	ProductHandle  string        `json:"product_handle,omitempty"`
	CustomerID     *uuid.UUID    `json:"customer_id"`
	OrderID        *uuid.UUID    `json:"order_id"`
	AuthorName     string        `json:"author_name"`
	AuthorEmail    string        `json:"author_email,omitempty"`
	Rating         int           `json:"rating"`
	Title          string        `json:"title"`
	Body           string        `json:"body"`
	Locale         string        `json:"locale"`
	VerifiedBuyer  bool          `json:"verified_buyer"`
	Status         string        `json:"status"`
	Reply          string        `json:"reply"`
	RepliedAt      *time.Time    `json:"replied_at"`
	HelpfulCount   int           `json:"helpful_count"`
	UnhelpfulCount int           `json:"unhelpful_count"`
	Source         string        `json:"source"`
	ModeratedBy    string        `json:"moderated_by,omitempty"`
	ModeratedAt    *time.Time    `json:"moderated_at"`
	Featured       bool          `json:"featured"`
	SpamReasons    []string      `json:"spam_reasons"`
	RewardCode     string        `json:"reward_code,omitempty"`
	Media          []ReviewMedia `json:"media"`
	CreatedAt      time.Time     `json:"created_at"`
}

const reviewCols = `r.id, r.kind, r.product_id, coalesce(p.title, ''), coalesce(p.handle, ''), r.customer_id, r.order_id, r.author_name, coalesce(r.author_email::text, ''), r.rating, r.title, r.body,
	r.locale, r.verified_buyer, r.status, r.reply, r.replied_at, r.helpful_count, r.unhelpful_count, r.source, r.moderated_by, r.moderated_at,
	r.featured, r.spam_reasons, coalesce(r.reward_code, ''), r.created_at`

// Store reviews have no product: a LEFT JOIN, and product reviews of a
// deleted product drop out (the product row cascades them anyway).
const reviewFrom = ` FROM product_reviews r LEFT JOIN products p ON p.store_id = r.store_id AND p.id = r.product_id`

func scanReview(row pgx.Row) (Review, error) {
	var r Review
	err := row.Scan(&r.ID, &r.Kind, &r.ProductID, &r.ProductTitle, &r.ProductHandle, &r.CustomerID, &r.OrderID, &r.AuthorName, &r.AuthorEmail, &r.Rating,
		&r.Title, &r.Body, &r.Locale, &r.VerifiedBuyer, &r.Status, &r.Reply, &r.RepliedAt, &r.HelpfulCount, &r.UnhelpfulCount, &r.Source,
		&r.ModeratedBy, &r.ModeratedAt, &r.Featured, &r.SpamReasons, &r.RewardCode, &r.CreatedAt)
	r.Media = []ReviewMedia{}
	return r, err
}

// refreshRating recomputes a product's published average (cards, search,
// structured data) and purges cached pages.
func (s *Service) refreshRating(ctx context.Context, tx db.TenantTx, product *uuid.UUID) error {
	if product == nil {
		return nil // a store review: its summary is worked out when shown
	}
	productID := *product
	if _, err := tx.Exec(ctx, `UPDATE products SET rating = sub.avg, rating_count = sub.n FROM (
		  SELECT round(avg(rating)::numeric, 2) AS avg, count(*) AS n FROM product_reviews WHERE product_id = $1 AND status = 'published') sub
		WHERE id = $1`, productID); err != nil {
		return err
	}
	return s.events.Emit(ctx, tx, "product.updated", outbox.Resource{Type: "product", ID: productID.String()}, map[string]any{"reason": "reviews"})
}

// ---------- writing a review (storefront) ----------

type reviewInput struct {
	Kind      string    `json:"kind"` // product (default) | store
	ProductID uuid.UUID `json:"product_id"`
	Rating    int       `json:"rating"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	Token     string    `json:"token"`   // review request link
	Website   string    `json:"website"` // honeypot: people leave it empty
}

func (s *Service) httpReviewCreate(w http.ResponseWriter, r *http.Request) {
	set, on := s.on(r.Context(), features.Reviews)
	if !on {
		reply(w, r, 0, nil, ErrOff)
		return
	}
	if err := s.limit(r, "reviews", 12, 8); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	// JSON, or a form with photos and videos (multipart).
	var in reviewInput
	var files []reviewFile
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		var err error
		if in, files, err = readReviewForm(w, r); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
	} else {
		var err error
		if in, err = decode[reviewInput](w, r); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
	}
	if in.Website != "" {
		reply(w, r, http.StatusAccepted, map[string]string{"status": "pending"}, nil) // a bot: say thanks, keep nothing
		return
	}
	var sess *uuid.UUID
	if ss, ok := s.session(r); ok {
		sess = &ss.CustomerID
	}
	if len(files) > 0 && !set.Bool(features.Reviews, "photos") {
		reply(w, r, 0, nil, fieldErr("photos", "unavailable", "This store doesn't take photos with reviews."))
		return
	}
	photos, err := s.storeReviewFiles(r.Context(), files)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	rv, err := s.createReview(r.Context(), set, in, sess, lang(r), httpx.ClientIP(r, s.cfg.ClientIPSource).String(), photos)
	if err != nil {
		s.dropReviewFiles(r.Context(), photos) // nothing points at them
		reply(w, r, 0, nil, err)
		return
	}
	status := rv.Status
	if status == "spam" {
		status = "pending" // the writer isn't told
	}
	reply(w, r, http.StatusCreated, map[string]any{"id": rv.ID, "status": status, "verified_buyer": rv.VerifiedBuyer}, nil)
}

func (s *Service) createReview(ctx context.Context, set features.Set, in reviewInput, customerID *uuid.UUID, locale, ip string, photos []reviewAsset) (Review, error) {
	in.Name, in.Title, in.Body = strings.TrimSpace(in.Name), strings.TrimSpace(in.Title), strings.TrimSpace(in.Body)
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	store := in.Kind == "store"
	switch {
	case in.Kind != "" && in.Kind != "product" && in.Kind != "store":
		return Review{}, fieldErr("kind", "invalid", "Review a product or the store.")
	case store && !set.Bool(features.Reviews, "store_reviews"):
		return Review{}, fieldErr("kind", "unavailable", "This store doesn't take store reviews.")
	case in.Rating < 1 || in.Rating > 5:
		return Review{}, fieldErr("rating", "invalid", "Choose 1 to 5 stars.")
	case utf8.RuneCountInString(in.Title) > 150:
		return Review{}, fieldErr("title", "too_long", "Keep the title under 150 characters.")
	case utf8.RuneCountInString(in.Body) > 5000:
		return Review{}, fieldErr("body", "too_long", "Keep the review under 5000 characters.")
	}
	var out Review
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var product *uuid.UUID
		if !store {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE id = $1 AND deleted_at IS NULL AND status IN ('active', 'unlisted'))`,
				in.ProductID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return ErrNotFound
			}
			product = &in.ProductID
		}
		// Who is writing: the signed-in customer, or a review request link.
		var orderID, lineID *uuid.UUID
		source := "storefront"
		if in.Token != "" {
			var oid uuid.UUID
			var email string
			err := tx.QueryRow(ctx, `SELECT order_id, coalesce(email::text, '') FROM review_requests WHERE token_hash = $1`, crypto.HashToken(in.Token)).Scan(&oid, &email)
			if errors.Is(err, pgx.ErrNoRows) {
				return fieldErr("token", "invalid", "This review link isn't valid anymore.")
			}
			if err != nil {
				return err
			}
			if email != "" {
				in.Email = email
			}
			source = "request"
			if store {
				orderID = &oid
			} else if l := boughtLine(ctx, tx, oid, in.ProductID); l != nil {
				orderID, lineID = &oid, l
			}
		}
		if customerID != nil {
			var email, first, last string
			if err := tx.QueryRow(ctx, `SELECT coalesce(email::text, ''), first_name, last_name FROM customers WHERE id = $1`, *customerID).Scan(&email, &first, &last); err == nil {
				if email != "" {
					in.Email = strings.ToLower(email)
				}
				if in.Name == "" {
					in.Name = strings.TrimSpace(first + " " + strings.TrimSpace(firstRune(last)))
				}
			}
			if orderID == nil && !store {
				var oid, lid uuid.UUID
				if err := tx.QueryRow(ctx, `SELECT o.id, l.id FROM orders o JOIN order_lines l ON l.store_id = o.store_id AND l.order_id = o.id
					WHERE o.customer_id = $1 AND l.product_id = $2 AND o.cancelled_at IS NULL AND l.fulfilled_quantity > 0 ORDER BY o.processed_at DESC LIMIT 1`,
					*customerID, in.ProductID).Scan(&oid, &lid); err == nil {
					orderID, lineID = &oid, &lid
				}
			}
		}
		if in.Name == "" {
			return fieldErr("name", "required", "Enter your name as it should appear.")
		}
		if utf8.RuneCountInString(in.Name) > 80 {
			return fieldErr("name", "too_long", "Keep the name under 80 characters.")
		}
		if in.Email != "" {
			if _, err := mail.ParseAddress(in.Email); err != nil {
				return fieldErr("email", "invalid", "Enter a valid email.")
			}
		} else if customerID == nil && in.Token == "" {
			return fieldErr("email", "required", "Enter your email. It isn't shown with your review.")
		}
		// Verified: a real order line for the product that was fulfilled
		// (specs-v2/48 §4), or for a store review, a real order.
		verified := (!store && lineID != nil) || (store && orderID != nil)
		if set.Bool(features.Reviews, "verified_only") && !verified {
			return errs.Forbidden("verified_only", "Only customers who bought this product can review it.")
		}
		status := "pending"
		switch set.String(features.Reviews, "auto_publish") {
		case "all":
			status = "published"
		case "four_plus":
			if in.Rating >= 4 {
				status = "published"
			}
		case "four_plus_verified":
			if in.Rating >= 4 && verified {
				status = "published"
			}
		}
		reasons := spamSignals(in.Title, in.Body, in.Name)
		if ip != "" && burst(ctx, tx, ip) {
			reasons = append(reasons, "many_reviews_same_ip")
		}
		switch {
		case len(reasons) > 0 && slices.ContainsFunc(reasons, func(r string) bool { return r != "link" }):
			status = "spam" // kept for the merchant to look at, never shown
		case len(reasons) > 0:
			status = "pending" // links are how spam looks: a person checks it
		}
		var email *string
		if in.Email != "" {
			email = &in.Email
		}
		kind := "product"
		if store {
			kind = "store"
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO product_reviews (store_id, id, kind, product_id, customer_id, order_id, order_line_id, author_name, author_email,
			  rating, title, body, locale, verified_buyer, status, source, ip, spam_reasons, published_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17::inet, $18, CASE WHEN $15 = 'published' THEN now() END)`,
			tx.StoreID(), id, kind, product, customerID, orderID, lineID, in.Name, email, in.Rating, in.Title, in.Body, locale, verified, status, source,
			nullIP(ip), reasons); err != nil {
			var pg *pgconn.PgError
			if errors.As(err, &pg) && pg.Code == "23505" {
				return errs.Conflict("already_reviewed", "You've already reviewed this. Thank you!")
			}
			return err
		}
		for i, a := range photos {
			if err := addReviewMedia(ctx, tx, id, a, i); err != nil {
				return err
			}
		}
		if in.Token != "" {
			if _, err := tx.Exec(ctx, `UPDATE review_requests SET used_at = coalesce(used_at, now()) WHERE token_hash = $1`, crypto.HashToken(in.Token)); err != nil {
				return err
			}
		}
		var err error
		if out, err = s.loadReview(ctx, tx, id, false); err != nil {
			return err
		}
		if err := s.emitReview(ctx, tx, "review.created", out); err != nil {
			return err
		}
		if status == "spam" {
			return nil
		}
		if status == "published" {
			if err := s.refreshRating(ctx, tx, product); err != nil {
				return err
			}
		}
		if status == "published" && len(photos) == 0 {
			return nil
		}
		what := out.ProductTitle
		if store {
			what = current(ctx).Name
		}
		return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "review_submitted", Permission: authz.ReviewsModerate,
			Title: "New review waiting: " + strconv.Itoa(in.Rating) + "★ on " + what, Link: "",
			Vars: map[string]string{"rating": strconv.Itoa(in.Rating), "product": what}})
	})
	return out, err
}

func firstRune(s string) string {
	for _, r := range s {
		return string(r) + "."
	}
	return ""
}

func nullIP(ip string) *string {
	if ip == "" || ip == "invalid IP" {
		return nil
	}
	return &ip
}

// boughtLine is the order's fulfilled line for the product (nil: none),
// what makes a review verified.
func boughtLine(ctx context.Context, tx db.TenantTx, orderID, productID uuid.UUID) *uuid.UUID {
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM order_lines WHERE order_id = $1 AND product_id = $2 AND fulfilled_quantity > 0 ORDER BY position LIMIT 1`,
		orderID, productID).Scan(&id); err != nil {
		return nil
	}
	return &id
}

// httpReviewVote records "was this helpful?" once per visitor.
func (s *Service) httpReviewVote(w http.ResponseWriter, r *http.Request) {
	if _, on := s.on(r.Context(), features.Reviews); !on {
		reply(w, r, 0, nil, ErrOff)
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		reply(w, r, 0, nil, ErrNotFound)
		return
	}
	in, err := decode[struct {
		Helpful bool `json:"helpful"`
	}](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	voter := ""
	if sess, ok := s.session(r); ok {
		voter = "c:" + sess.CustomerID.String()
	} else {
		h := sha256.Sum256([]byte(current(r.Context()).ID.String() + "|" + httpx.ClientIP(r, s.cfg.ClientIPSource).String() + "|" + r.UserAgent()))
		voter = "v:" + hex.EncodeToString(h[:12])
	}
	var counts [2]int
	ctx := r.Context()
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO review_votes (store_id, review_id, voter, helpful)
			SELECT $1, id, $3, $4 FROM product_reviews WHERE id = $2 AND status = 'published'
			ON CONFLICT (store_id, review_id, voter) DO UPDATE SET helpful = $4`, tx.StoreID(), id, voter, in.Helpful)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return tx.QueryRow(ctx, `UPDATE product_reviews SET
			  helpful_count = (SELECT count(*) FROM review_votes WHERE review_id = $1 AND helpful),
			  unhelpful_count = (SELECT count(*) FROM review_votes WHERE review_id = $1 AND NOT helpful)
			WHERE id = $1 RETURNING helpful_count, unhelpful_count`, id).Scan(&counts[0], &counts[1])
	})
	reply(w, r, http.StatusOK, map[string]int{"helpful_count": counts[0], "unhelpful_count": counts[1]}, err)
}

// ---------- moderation (admin) ----------

type ReviewFilter struct {
	Status    string // pending | published | rejected | spam | ""
	Kind      string // product | store | ""
	Photos    string // pending (photos waiting for approval) | any | ""
	Rating    int
	ProductID *uuid.UUID
	Query     string
	Page      int
}

type ReviewCounts struct {
	Pending   int64   `json:"pending"`
	Published int64   `json:"published"`
	Rejected  int64   `json:"rejected"`
	Spam      int64   `json:"spam"`
	Photos    int64   `json:"photos_pending"`
	Average   float64 `json:"average"`
}

func (s *Service) Reviews(ctx context.Context, f ReviewFilter) ([]Review, ReviewCounts, bool, error) {
	if err := authz.Require(ctx, authz.ReviewsView); err != nil {
		return nil, ReviewCounts{}, false, err
	}
	const per = 50
	f.Page = max(f.Page, 1)
	var out []Review
	var counts ReviewCounts
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		q := `SELECT ` + reviewCols + reviewFrom + ` WHERE ($1 = '' OR r.status = $1) AND ($2 = 0 OR r.rating = $2)
			AND ($3::uuid IS NULL OR r.product_id = $3)
			AND ($4 = '' OR r.author_name ILIKE '%' || $4 || '%' OR r.body ILIKE '%' || $4 || '%' OR r.title ILIKE '%' || $4 || '%' OR p.title ILIKE '%' || $4 || '%')
			AND ($7 = '' OR r.kind = $7)
			AND ($8 = '' OR ($8 = 'pending' AND EXISTS (SELECT 1 FROM review_media m WHERE m.review_id = r.id AND m.status = 'pending'))
			  OR ($8 = 'any' AND EXISTS (SELECT 1 FROM review_media m WHERE m.review_id = r.id)))
			ORDER BY r.created_at DESC LIMIT $5 OFFSET $6`
		rows, err := tx.Query(ctx, q, f.Status, f.Rating, f.ProductID, strings.TrimSpace(f.Query), per+1, (f.Page-1)*per, f.Kind, f.Photos)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Review, error) { return scanReview(r) })
		if err != nil {
			return err
		}
		if err := s.withMedia(ctx, tx, out, false); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'pending'), count(*) FILTER (WHERE status = 'published'),
			count(*) FILTER (WHERE status = 'rejected'), count(*) FILTER (WHERE status = 'spam'),
			(SELECT count(DISTINCT review_id) FROM review_media WHERE status = 'pending'),
			coalesce(avg(rating) FILTER (WHERE status = 'published'), 0)::float8 FROM product_reviews`).
			Scan(&counts.Pending, &counts.Published, &counts.Rejected, &counts.Spam, &counts.Photos, &counts.Average)
	})
	more := len(out) > per
	if more {
		out = out[:per]
	}
	if out == nil {
		out = []Review{}
	}
	if !authz.CanSeePII(ctx) {
		for i := range out {
			out[i].AuthorEmail = authz.MaskEmail(out[i].AuthorEmail)
		}
	}
	return out, counts, more, err
}

type ModerateInput struct {
	Status   *string `json:"status"` // published | rejected | pending | spam
	Reply    *string `json:"reply"`
	Featured *bool   `json:"featured"`
}

func (s *Service) Moderate(ctx context.Context, id uuid.UUID, in ModerateInput) (Review, error) {
	if err := authz.Require(ctx, authz.ReviewsModerate); err != nil {
		return Review{}, err
	}
	if in.Status != nil && !slices.Contains([]string{"published", "rejected", "pending", "spam"}, *in.Status) {
		return Review{}, fieldErr("status", "invalid", "Choose published, rejected, pending or spam.")
	}
	if in.Reply != nil && utf8.RuneCountInString(*in.Reply) > 2000 {
		return Review{}, fieldErr("reply", "too_long", "Keep the reply under 2000 characters.")
	}
	by := audit.ActorFrom(ctx).Name
	var out Review
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		before, err := s.loadReview(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if in.Status != nil && *in.Status != before.Status {
			if _, err := tx.Exec(ctx, `UPDATE product_reviews SET status = $2, moderated_by = $3, moderated_at = now(), version = version + 1,
				published_at = CASE WHEN $2 = 'published' THEN coalesce(published_at, now()) ELSE published_at END WHERE id = $1`, id, *in.Status, by); err != nil {
				return err
			}
			// Publishing approves its photos waiting for a look; marking
			// spam or rejecting hides them.
			switch *in.Status {
			case "published":
				_, err = tx.Exec(ctx, `UPDATE review_media SET status = 'approved' WHERE review_id = $1 AND status = 'pending'`, id)
			case "rejected", "spam":
				_, err = tx.Exec(ctx, `UPDATE review_media SET status = 'rejected' WHERE review_id = $1 AND status = 'pending'`, id)
			}
			if err != nil {
				return err
			}
		}
		if in.Reply != nil {
			if _, err := tx.Exec(ctx, `UPDATE product_reviews SET reply = $2, replied_at = CASE WHEN $2 = '' THEN NULL ELSE now() END, version = version + 1 WHERE id = $1`,
				id, strings.TrimSpace(*in.Reply)); err != nil {
				return err
			}
		}
		if in.Featured != nil {
			if _, err := tx.Exec(ctx, `UPDATE product_reviews SET featured = $2, version = version + 1 WHERE id = $1`, id, *in.Featured); err != nil {
				return err
			}
		}
		if out, err = s.loadReview(ctx, tx, id, false); err != nil {
			return err
		}
		if err := s.reward(ctx, tx, &out); err != nil {
			return err
		}
		if err := s.refreshRating(ctx, tx, out.ProductID); err != nil {
			return err
		}
		if err := s.emitReview(ctx, tx, "review.updated", out); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "review.moderated", ResourceType: "review", ResourceID: id.String(),
			Metadata: map[string]any{"product_id": out.ProductID, "status": out.Status, "replied": in.Reply != nil, "featured": out.Featured}})
	})
	return out, err
}

func (s *Service) DeleteReview(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.ReviewsModerate); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var productID *uuid.UUID
		err := tx.QueryRow(ctx, `DELETE FROM product_reviews WHERE id = $1 RETURNING product_id`, id).Scan(&productID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := s.refreshRating(ctx, tx, productID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "review.deleted", ResourceType: "review", ResourceID: id.String(),
			Metadata: map[string]any{"product_id": productID}})
	})
}

// BulkModerate publishes, rejects or deletes several reviews.
func (s *Service) BulkModerate(ctx context.Context, idsIn []uuid.UUID, action string) (int, error) {
	if len(idsIn) == 0 || len(idsIn) > 250 {
		return 0, fieldErr("ids", "invalid", "Choose 1 to 250 reviews.")
	}
	n := 0
	for _, id := range idsIn {
		var err error
		switch action {
		case "publish", "reject", "spam":
			st := map[string]string{"publish": "published", "reject": "rejected", "spam": "spam"}[action]
			_, err = s.Moderate(ctx, id, ModerateInput{Status: &st})
		case "delete":
			err = s.DeleteReview(ctx, id)
		default:
			return 0, fieldErr("action", "invalid", "Choose publish, reject, spam or delete.")
		}
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ---------- review requests ----------

// scheduleReviewRequest queues "how was your order?" for a fulfilled order
// (once per order), when the store asks for reviews. It goes by email, or
// on WhatsApp to buyers who left only a phone.
func (s *Service) scheduleReviewRequest(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	set := s.set(ctx, tx)
	if !set.On(features.Reviews) || !set.Bool(features.Reviews, "request_email") {
		return nil
	}
	var email, ph, status string
	err := tx.QueryRow(ctx, `SELECT coalesce(email, ''), coalesce(phone, shipping_address->>'phone', ''), fulfillment_status::text FROM orders
		WHERE id = $1 AND cancelled_at IS NULL`, orderID).Scan(&email, &ph, &status)
	if errors.Is(err, pgx.ErrNoRows) || (email == "" && ph == "") || status != "fulfilled" {
		return nil
	}
	if err != nil {
		return err
	}
	channel := "email"
	var emailArg, phoneArg *string
	if email != "" {
		emailArg = &email
	} else {
		channel, phoneArg = "whatsapp", &ph
	}
	days := set.Int(features.Reviews, "request_delay_days")
	token := crypto.NewToken()
	_, err = tx.Exec(ctx, `INSERT INTO review_requests (store_id, id, order_id, email, phone, channel, token_hash, send_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now() + make_interval(days => $8))
		ON CONFLICT (store_id, order_id) DO NOTHING`, tx.StoreID(), ids.New(), orderID, emailArg, phoneArg, channel, crypto.HashToken(token), int(days))
	return err
}

// delivered times the request from delivery (specs-v2/48 §1): the carrier
// said it arrived, so it goes out request_delay_days from now.
func (s *Service) delivered(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	set := s.set(ctx, tx)
	if !set.On(features.Reviews) || !set.Bool(features.Reviews, "request_email") {
		return nil
	}
	if err := s.scheduleReviewRequest(ctx, tx, orderID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE review_requests SET send_at = now() + make_interval(days => $2) WHERE order_id = $1 AND sent_at IS NULL`,
		orderID, int(set.Int(features.Reviews, "request_delay_days")))
	return err
}

// sendReviewRequest sends one due request (a fresh token: only its hash is
// stored, so the link is made at send time), with one-tap stars.
func (s *Service) sendReviewRequest(ctx context.Context, storeID, id uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var orderID uuid.UUID
		var email, ph, name, locale, first string
		err := tx.QueryRow(ctx, `SELECT r.order_id, coalesce(r.email::text, ''), coalesce(r.phone, ''), o.name, o.locale, coalesce(o.shipping_address->>'first_name', '')
			FROM review_requests r JOIN orders o ON o.store_id = r.store_id AND o.id = r.order_id
			WHERE r.id = $1 AND r.sent_at IS NULL AND o.cancelled_at IS NULL FOR UPDATE OF r`, id).Scan(&orderID, &email, &ph, &name, &locale, &first)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		set := s.set(ctx, tx)
		token := crypto.NewToken()
		if _, err := tx.Exec(ctx, `UPDATE review_requests SET sent_at = now(), token_hash = $2 WHERE id = $1`, id, crypto.HashToken(token)); err != nil {
			return err
		}
		if !set.On(features.Reviews) || !set.Bool(features.Reviews, "request_email") {
			return nil // turned off since: mark handled, send nothing
		}
		link := s.links(ctx).Review(token)
		var stars []notify.Choice
		for i := 1; i <= 5; i++ {
			stars = append(stars, notify.Choice{Label: strconv.Itoa(i) + "★", URL: link + "&rating=" + strconv.Itoa(i)})
		}
		return s.notify.Send(ctx, tx, notify.Email{Type: "review_request", To: email, Phone: ph, Name: first, Locale: locale,
			EventID: "review_request:" + orderID.String(), RelatedType: "order", RelatedID: orderID.String(),
			Link: link, ButtonPath: "account/review?token=" + token, Choices: stars, Vars: map[string]string{"order": name}})
	})
}
