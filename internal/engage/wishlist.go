package engage

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Wishlist (store feature "wishlist"): saved to the signed-in customer's
// account; guests keep a list in the browser that the theme merges here
// when they sign in.

type WishItem struct {
	ProductID uuid.UUID  `json:"product_id"`
	VariantID *uuid.UUID `json:"variant_id"`
	Handle    string     `json:"handle"`
	AddedAt   time.Time  `json:"added_at"`
}

var errSignIn = errs.Unauthenticated("signed_out", "Sign in to save your wishlist.")

func (s *Service) wishlistOn(r *http.Request) (features.Set, error) {
	set, ok := s.on(r.Context(), features.Wishlist)
	if !ok {
		return set, ErrOff
	}
	return set, nil
}

func (s *Service) wishlist(ctx context.Context, tx db.TenantTx, customerID uuid.UUID) ([]WishItem, error) {
	rows, err := tx.Query(ctx, `SELECT w.product_id, w.variant_id, p.handle, w.created_at FROM wishlist_items w
		JOIN products p ON p.store_id = w.store_id AND p.id = w.product_id
		WHERE w.customer_id = $1 AND p.deleted_at IS NULL ORDER BY w.created_at DESC`, customerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (WishItem, error) {
		var it WishItem
		return it, r.Scan(&it.ProductID, &it.VariantID, &it.Handle, &it.AddedAt)
	})
}

func (s *Service) listReply(w http.ResponseWriter, r *http.Request, customerID uuid.UUID, set features.Set) {
	ctx := r.Context()
	var items []WishItem
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		items, err = s.wishlist(ctx, tx, customerID)
		return err
	})
	if items == nil {
		items = []WishItem{}
	}
	reply(w, r, http.StatusOK, map[string]any{"items": items, "max": set.Int(features.Wishlist, "max_items"), "signed_in": true}, err)
}

func (s *Service) httpWishlist(w http.ResponseWriter, r *http.Request) {
	set, err := s.wishlistOn(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	sess, ok := s.session(r)
	if !ok {
		reply(w, r, http.StatusOK, map[string]any{"items": []WishItem{}, "max": set.Int(features.Wishlist, "max_items"), "signed_in": false,
			"guest": set.Bool(features.Wishlist, "guest_wishlist")}, nil)
		return
	}
	s.listReply(w, r, sess.CustomerID, set)
}

type wishInput struct {
	ProductID uuid.UUID  `json:"product_id"`
	VariantID *uuid.UUID `json:"variant_id"`
}

// addWish saves one product; the store's limit keeps lists bounded.
func addWish(ctx context.Context, tx db.TenantTx, customerID uuid.UUID, in wishInput, max int64) error {
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE id = $1 AND deleted_at IS NULL AND status IN ('active', 'unlisted'))`, in.ProductID).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	if in.VariantID != nil {
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM variants WHERE id = $1 AND product_id = $2)`, *in.VariantID, in.ProductID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			in.VariantID = nil
		}
	}
	var n int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM wishlist_items WHERE customer_id = $1`, customerID).Scan(&n); err != nil {
		return err
	}
	if n >= max {
		return errs.Conflict("wishlist_full", "Your wishlist is full. Remove something to add more.")
	}
	_, err := tx.Exec(ctx, `INSERT INTO wishlist_items (store_id, id, customer_id, product_id, variant_id) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (store_id, customer_id, product_id) DO UPDATE SET variant_id = coalesce(excluded.variant_id, wishlist_items.variant_id)`,
		tx.StoreID(), ids.New(), customerID, in.ProductID, in.VariantID)
	return err
}

func (s *Service) httpWishlistAdd(w http.ResponseWriter, r *http.Request) {
	set, err := s.wishlistOn(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	sess, ok := s.session(r)
	if !ok {
		reply(w, r, 0, nil, errSignIn)
		return
	}
	in, err := decode[wishInput](w, r)
	ctx := r.Context()
	if err == nil {
		err = s.inStore(ctx, func(tx db.TenantTx) error {
			return addWish(ctx, tx, sess.CustomerID, in, set.Int(features.Wishlist, "max_items"))
		})
	}
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	s.listReply(w, r, sess.CustomerID, set)
}

func (s *Service) httpWishlistRemove(w http.ResponseWriter, r *http.Request) {
	set, err := s.wishlistOn(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	sess, ok := s.session(r)
	if !ok {
		reply(w, r, 0, nil, errSignIn)
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "product_id"))
	if err != nil {
		reply(w, r, 0, nil, ErrNotFound)
		return
	}
	ctx := r.Context()
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `DELETE FROM wishlist_items WHERE customer_id = $1 AND product_id = $2`, sess.CustomerID, id)
		return err
	}); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	s.listReply(w, r, sess.CustomerID, set)
}

// httpWishlistMerge moves a guest's browser list into the account after
// sign-in (unknown or deleted products are skipped).
func (s *Service) httpWishlistMerge(w http.ResponseWriter, r *http.Request) {
	set, err := s.wishlistOn(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	sess, ok := s.session(r)
	if !ok {
		reply(w, r, 0, nil, errSignIn)
		return
	}
	in, err := decode[struct {
		Items []wishInput `json:"items"`
	}](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	if len(in.Items) > 500 {
		in.Items = in.Items[:500]
	}
	ctx := r.Context()
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		for _, it := range in.Items {
			if err := addWish(ctx, tx, sess.CustomerID, it, set.Int(features.Wishlist, "max_items")); err != nil {
				var e *errs.Error
				if errors.As(err, &e) {
					continue // gone, or the list is full: keep what fits
				}
				return err
			}
		}
		return nil
	})
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	s.listReply(w, r, sess.CustomerID, set)
}

// ---------- admin: what customers save ----------

type WishedProduct struct {
	ProductID uuid.UUID `json:"product_id"`
	Title     string    `json:"title"`
	Handle    string    `json:"handle"`
	Saves     int64     `json:"saves"`
	Available int64     `json:"available"`
	LastSaved time.Time `json:"last_saved"`
}

// MostWished lists products by how many customers saved them.
func (s *Service) MostWished(ctx context.Context) ([]WishedProduct, int64, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return nil, 0, err
	}
	var out []WishedProduct
	var customers int64
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT p.id, p.title, p.handle, count(*), max(w.created_at),
			  coalesce((SELECT sum(l.available) FROM variants v JOIN inventory_levels l ON l.store_id = v.store_id AND l.inventory_item_id = v.inventory_item_id
			            WHERE v.product_id = p.id), 0)
			FROM wishlist_items w JOIN products p ON p.store_id = w.store_id AND p.id = w.product_id
			WHERE p.deleted_at IS NULL GROUP BY p.store_id, p.id ORDER BY count(*) DESC, max(w.created_at) DESC LIMIT 100`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (WishedProduct, error) {
			var p WishedProduct
			return p, r.Scan(&p.ProductID, &p.Title, &p.Handle, &p.Saves, &p.LastSaved, &p.Available)
		})
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(DISTINCT customer_id) FROM wishlist_items`).Scan(&customers)
	})
	if out == nil {
		out = []WishedProduct{}
	}
	return out, customers, err
}
