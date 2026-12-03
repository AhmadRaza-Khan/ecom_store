package apps

// Ratings and reviews of App Store apps (specs-v2/43 §6): one per store and
// app, by stores that installed it; the developer replies, Sooquna hides
// reviews that break the rules.

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

type Review struct {
	ID        uuid.UUID  `json:"id"`
	AppID     uuid.UUID  `json:"app_id"`
	Author    string     `json:"author"` // the store's name
	Rating    int        `json:"rating"`
	Body      string     `json:"body"`
	Reply     string     `json:"reply"`
	RepliedAt *time.Time `json:"replied_at,omitempty"`
	Hidden    bool       `json:"hidden,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	storeID   uuid.UUID
}

func scanReview(r pgx.CollectableRow) (Review, error) {
	var x Review
	err := r.Scan(&x.ID, &x.AppID, &x.storeID, &x.Author, &x.Rating, &x.Body, &x.Reply, &x.RepliedAt, &x.Hidden, &x.CreatedAt, &x.UpdatedAt)
	return x, err
}

const reviewCols = `id, app_id, store_id, author, rating, body, reply, replied_at, hidden, created_at, updated_at FROM app_reviews`

func (s *Service) reviews(ctx context.Context, appID uuid.UUID, withHidden bool) ([]Review, error) {
	q := `SELECT ` + reviewCols + ` WHERE app_id = $1`
	if !withHidden {
		q += ` AND NOT hidden`
	}
	rows, err := s.platform.Query(ctx, q+` ORDER BY created_at DESC LIMIT 500`, appID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, scanReview)
	if out == nil {
		out = []Review{}
	}
	return out, err
}

var errReviewInstall = errs.Forbidden("review_needs_install", "Only stores that installed this app can review it.")

// ReviewInput is a merchant's rating and review.
type ReviewInput struct {
	Rating int    `json:"rating"`
	Body   string `json:"body"`
}

// SaveReview writes the store's review of a listed app (one per store; a
// second one replaces it).
func (s *Service) SaveReview(ctx context.Context, handle string, in ReviewInput) (Review, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return Review{}, err
	}
	sc := current(ctx)
	if in.Rating < 1 || in.Rating > 5 {
		return Review{}, fieldErr("rating", "invalid", "Give 1 to 5 stars.")
	}
	in.Body = strings.TrimSpace(in.Body)
	if utf8.RuneCountInString(in.Body) > 2000 {
		return Review{}, fieldErr("body", "too_long", "Keep the review to 2,000 characters.")
	}
	var appID uuid.UUID
	// nosemgrep: sql-string-concat -- listed is a fixed condition; the handle is $1
	err := s.platform.QueryRow(ctx, `SELECT p.id FROM partner_apps p JOIN app_listings l ON l.app_id = p.id `+listed+` AND p.handle = $1`, handle).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Review{}, errListingNotFound
	}
	if err != nil {
		return Review{}, err
	}
	var installed bool
	if err := s.platform.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE store_id = $1 AND partner_app_id = $2)`, sc.ID, appID).Scan(&installed); err != nil {
		return Review{}, err
	}
	if !installed {
		return Review{}, errReviewInstall
	}
	author := sc.Name
	if author == "" {
		author = sc.Handle
	}
	if utf8.RuneCountInString(author) > 100 {
		author = string([]rune(author)[:100])
	}
	// nosemgrep: sql-string-concat -- reviewCols is a fixed column list; values are $n parameters
	rows, err := s.platform.Query(ctx, `INSERT INTO app_reviews (id, app_id, store_id, author, rating, body) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (app_id, store_id) DO UPDATE SET author = excluded.author, rating = excluded.rating, body = excluded.body
		RETURNING `+strings.TrimSuffix(reviewCols, " FROM app_reviews"), ids.New(), appID, sc.ID, author, in.Rating, in.Body)
	if err != nil {
		return Review{}, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, scanReview)
	if err != nil {
		return r, err
	}
	return r, s.inStore(ctx, func(tx db.TenantTx) error {
		return audit.Write(ctx, tx, audit.Entry{Action: "app_store.review_saved", ResourceType: "app_review", ResourceID: r.ID.String(),
			Metadata: map[string]any{"app": handle, "rating": in.Rating}})
	})
}

// DeleteReview removes the store's review.
func (s *Service) DeleteReview(ctx context.Context, handle string) error {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return err
	}
	if _, err := s.platform.Exec(ctx, `DELETE FROM app_reviews r USING partner_apps p WHERE p.id = r.app_id AND p.handle = $1 AND r.store_id = $2`,
		handle, current(ctx).ID); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		return audit.Write(ctx, tx, audit.Entry{Action: "app_store.review_deleted", ResourceType: "app", ResourceID: handle})
	})
}

// PartnerReviews lists an app's reviews for its developer (hidden ones too).
func (s *Service) PartnerReviews(ctx context.Context, userID, orgID, appID uuid.UUID) ([]Review, error) {
	if err := s.requireOrg(ctx, userID, orgID); err != nil {
		return nil, err
	}
	if _, err := s.partnerApp(ctx, orgID, appID); err != nil {
		return nil, err
	}
	return s.reviews(ctx, appID, true)
}

// ReplyReview writes (or clears) the developer's public reply.
func (s *Service) ReplyReview(ctx context.Context, userID, orgID, appID, reviewID uuid.UUID, reply string) (Review, error) {
	if err := s.requireOrg(ctx, userID, orgID, partnerBuildRoles...); err != nil {
		return Review{}, err
	}
	if _, err := s.partnerApp(ctx, orgID, appID); err != nil {
		return Review{}, err
	}
	reply = strings.TrimSpace(reply)
	if utf8.RuneCountInString(reply) > 2000 {
		return Review{}, fieldErr("reply", "too_long", "Keep the reply to 2,000 characters.")
	}
	// nosemgrep: sql-string-concat -- reviewCols is a fixed column list; values are $n parameters
	rows, err := s.platform.Query(ctx, `UPDATE app_reviews SET reply = $3, replied_at = CASE WHEN $3 = '' THEN NULL ELSE now() END
		WHERE id = $1 AND app_id = $2 RETURNING `+strings.TrimSuffix(reviewCols, " FROM app_reviews"), reviewID, appID, reply)
	if err != nil {
		return Review{}, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, scanReview)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, errs.NotFound("review_not_found", "Review not found.")
	}
	if err != nil {
		return r, err
	}
	return r, s.platformAudit(ctx, "partner_app.review_replied", userID, orgID, appID, map[string]any{"review_id": reviewID})
}
