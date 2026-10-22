package catalog

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Product images one at a time (/products/{id}/images), next to the media
// list on product create and update: both edit the same product media.

// ImageView is a product image.
type ImageView struct {
	ID         uuid.UUID   `json:"id"`
	ProductID  uuid.UUID   `json:"product_id"`
	Position   int32       `json:"position"`
	Src        string      `json:"src"` // empty until the file is fetched
	Preview    string      `json:"preview,omitempty"`
	Alt        string      `json:"alt"`
	AssetID    *uuid.UUID  `json:"asset_id,omitempty"`
	Status     string      `json:"status"` // uploading | processing | ready | failed
	VariantIDs []uuid.UUID `json:"variant_ids"`
}

// ImageInput adds an image: src (a URL, fetched in the background) or
// asset_id (a file already in the store).
type ImageInput struct {
	Src        string      `json:"src"`
	AssetID    *uuid.UUID  `json:"asset_id"`
	Alt        string      `json:"alt"`
	Position   *int        `json:"position"` // 1 = first; default last
	VariantIDs []uuid.UUID `json:"variant_ids"`
}

// ImagePatch changes an image: fields left out stay.
type ImagePatch struct {
	Alt        *string      `json:"alt"`
	Position   *int         `json:"position"`
	VariantIDs *[]uuid.UUID `json:"variant_ids"` // replaces the variants showing it
}

var ErrImageNotFound = errs.NotFound("image_not_found", "Image not found.")

// Images lists a product's images, in order.
func (s *Service) Images(ctx context.Context, productID uuid.UUID) ([]ImageView, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return nil, err
	}
	var out []ImageView
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		var err error
		out, err = s.imageViews(ctx, tx, q, productID)
		return err
	})
	return out, err
}

// Image returns one image.
func (s *Service) Image(ctx context.Context, productID, imageID uuid.UUID) (ImageView, error) {
	list, err := s.Images(ctx, productID)
	if err != nil {
		return ImageView{}, err
	}
	for _, im := range list {
		if im.ID == imageID {
			return im, nil
		}
	}
	return ImageView{}, ErrImageNotFound
}

// AddImage adds an image to a product.
func (s *Service) AddImage(ctx context.Context, productID uuid.UUID, in ImageInput) (ImageView, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return ImageView{}, err
	}
	var id uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		if err := s.lockProduct(ctx, q, productID); err != nil {
			return err
		}
		cur, err := q.ProductMedia(ctx, productID)
		if err != nil {
			return err
		}
		if len(cur) >= MaxMediaPerProduct {
			return errs.Invalid("too_many_media", "A product can have at most 250 media.")
		}
		src := strings.TrimSpace(in.Src)
		if (src == "") == (in.AssetID == nil) {
			return fieldErr("src", "required", "Give src (an image URL) or asset_id.")
		}
		mi := MediaInput{AssetID: in.AssetID, Alt: in.Alt}
		if src != "" {
			a, err := s.media.ImportURLTx(ctx, tx, src, "product_media")
			if err != nil {
				return fieldErr("src", "invalid", errs.As(err).Message)
			}
			mi.AssetID = &a.ID
		}
		p, err := s.newMediaRow(ctx, tx, productID, mi)
		if err != nil {
			return err
		}
		if p.Kind != catalogdb.ProductMediaKindImage {
			return fieldErr("asset_id", "invalid", "That file isn't an image.")
		}
		m, err := q.InsertProductMedia(ctx, p)
		if err != nil {
			return err
		}
		id = m.ID
		if in.Position != nil {
			if err := s.moveMedia(ctx, q, productID, id, *in.Position); err != nil {
				return err
			}
		}
		if in.VariantIDs != nil {
			if err := setImageVariants(ctx, tx, productID, id, in.VariantIDs); err != nil {
				return err
			}
		}
		return s.afterMediaChange(ctx, tx, q, productID, "product.media_added", id)
	})
	if err != nil {
		return ImageView{}, err
	}
	return s.Image(ctx, productID, id)
}

// UpdateImage changes an image's alt text, position or variants.
func (s *Service) UpdateImage(ctx context.Context, productID, imageID uuid.UUID, in ImagePatch) (ImageView, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return ImageView{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		if err := s.lockProduct(ctx, q, productID); err != nil {
			return err
		}
		if in.Alt != nil {
			if _, err := q.UpdateProductMedia(ctx, catalogdb.UpdateProductMediaParams{ID: imageID, ProductID: productID, Alt: clean(*in.Alt, 512)}); err != nil {
				return notFound(err, ErrImageNotFound)
			}
		} else if !s.hasMedia(ctx, q, productID, imageID) {
			return ErrImageNotFound
		}
		if in.Position != nil {
			if err := s.moveMedia(ctx, q, productID, imageID, *in.Position); err != nil {
				return err
			}
		}
		if in.VariantIDs != nil {
			if err := setImageVariants(ctx, tx, productID, imageID, *in.VariantIDs); err != nil {
				return err
			}
		}
		return s.afterMediaChange(ctx, tx, q, productID, "product.media_updated", imageID)
	})
	if err != nil {
		return ImageView{}, err
	}
	return s.Image(ctx, productID, imageID)
}

func (s *Service) lockProduct(ctx context.Context, q *catalogdb.Queries, productID uuid.UUID) error {
	_, err := q.GetProductForUpdate(ctx, productID)
	return notFound(err, ErrNotFound)
}

func (s *Service) hasMedia(ctx context.Context, q *catalogdb.Queries, productID, mediaID uuid.UUID) bool {
	ms, err := q.ProductMedia(ctx, productID)
	return err == nil && slices.ContainsFunc(ms, func(m catalogdb.ProductMedium) bool { return m.ID == mediaID })
}

// moveMedia puts one media item at position (1-based, clamped).
func (s *Service) moveMedia(ctx context.Context, q *catalogdb.Queries, productID, mediaID uuid.UUID, position int) error {
	ms, err := q.ProductMedia(ctx, productID)
	if err != nil {
		return err
	}
	order := make([]uuid.UUID, 0, len(ms))
	for _, m := range ms {
		if m.ID != mediaID {
			order = append(order, m.ID)
		}
	}
	if len(order) == len(ms) {
		return ErrImageNotFound
	}
	i := min(max(position, 1), len(order)+1) - 1
	order = slices.Insert(order, i, mediaID)
	for i, id := range order {
		if err := q.SetMediaPosition(ctx, catalogdb.SetMediaPositionParams{ID: id, ProductID: productID, Position: int32(i + 1)}); err != nil { //nolint:gosec // <= 250
			return err
		}
	}
	return nil
}

// setImageVariants makes exactly these variants of the product show the image.
func setImageVariants(ctx context.Context, tx db.TenantTx, productID, imageID uuid.UUID, variantIDs []uuid.UUID) error {
	if variantIDs == nil {
		variantIDs = []uuid.UUID{}
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM variants WHERE product_id = $1 AND id = ANY($2)`, productID, variantIDs).Scan(&n); err != nil {
		return err
	}
	if n != len(variantIDs) {
		return fieldErr("variant_ids", "invalid", "Every variant must belong to this product.")
	}
	if _, err := tx.Exec(ctx, `UPDATE variants SET image_media_id = NULL
		WHERE product_id = $1 AND image_media_id = $2 AND NOT (id = ANY($3))`, productID, imageID, variantIDs); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE variants SET image_media_id = $2 WHERE product_id = $1 AND id = ANY($3)`, productID, imageID, variantIDs)
	return err
}

func (s *Service) imageViews(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, productID uuid.UUID) ([]ImageView, error) {
	if _, err := q.GetProduct(ctx, productID); err != nil {
		return nil, notFound(err, ErrNotFound)
	}
	views, err := s.mediaViews(ctx, tx, q, productID)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id, image_media_id FROM variants WHERE product_id = $1 AND image_media_id IS NOT NULL ORDER BY position`, productID)
	if err != nil {
		return nil, err
	}
	byImage := map[uuid.UUID][]uuid.UUID{}
	for rows.Next() {
		var vid, mid uuid.UUID
		if err := rows.Scan(&vid, &mid); err != nil {
			rows.Close()
			return nil, err
		}
		byImage[mid] = append(byImage[mid], vid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []ImageView{}
	for _, v := range views {
		if v.Kind != "image" {
			continue
		}
		im := ImageView{ID: v.ID, ProductID: productID, Position: v.Position, Src: v.URL, Preview: v.Preview, Alt: v.Alt,
			AssetID: v.AssetID, Status: v.Status, VariantIDs: byImage[v.ID]}
		if im.VariantIDs == nil {
			im.VariantIDs = []uuid.UUID{}
		}
		out = append(out, im)
	}
	return out, nil
}

// notFound maps a missing row to nf.
func notFound(err, nf error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return nf
	}
	return err
}
