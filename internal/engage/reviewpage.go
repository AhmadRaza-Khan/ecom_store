package engage

import (
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
)

type reviewItem struct {
	ProductID uuid.UUID
	Title     string
	Image     string
	Handle    string
	Done      bool
}

// httpReviewPage is where review request emails lead: the order's products,
// a star form each, posted with the link's token (verified buyer).
func (s *Service) httpReviewPage(w http.ResponseWriter, r *http.Request) {
	l := s.account.Lang(r)
	ctx := r.Context()
	token := r.URL.Query().Get("token")
	if _, on := s.on(ctx, features.Reviews); !on || token == "" {
		s.account.Shell(w, r, http.StatusNotFound, t(l, "review_page.gone"), renderHTML("review_gone.html", view{Lang: l}))
		return
	}
	var items []reviewItem
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var orderID uuid.UUID
		var email string
		err := tx.QueryRow(ctx, `SELECT order_id, email::text FROM review_requests WHERE token_hash = $1`, crypto.HashToken(token)).Scan(&orderID, &email)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT DISTINCT ON (p.id) p.id, p.title, l.image, p.handle,
			  EXISTS (SELECT 1 FROM product_reviews r WHERE r.product_id = p.id AND r.author_email = $2)
			FROM order_lines l JOIN products p ON p.store_id = l.store_id AND p.id = l.product_id
			WHERE l.order_id = $1 AND p.deleted_at IS NULL AND NOT l.gift_card ORDER BY p.id`, orderID, email)
		if err != nil {
			return err
		}
		items, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (reviewItem, error) {
			var it reviewItem
			return it, r.Scan(&it.ProductID, &it.Title, &it.Image, &it.Handle, &it.Done)
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && len(items) == 0) {
		s.account.Shell(w, r, http.StatusNotFound, t(l, "review_page.gone"), renderHTML("review_gone.html", view{Lang: l}))
		return
	}
	if err != nil {
		s.log.ErrorContext(ctx, "review page", "error", err)
		http.Error(w, "This page can't be shown right now.", http.StatusInternalServerError)
		return
	}
	s.account.Shell(w, r, 0, t(l, "review_page.title"), renderHTML("review_page.html", view{Lang: l, Data: map[string]any{"Items": items, "Token": token}}))
}
