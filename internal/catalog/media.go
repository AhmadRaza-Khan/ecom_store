package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

const MaxMediaPerProduct = 250

var ErrMediaNotFound = errs.NotFound("media_not_found", "Media not found.")

// MediaInput attaches an uploaded asset (24) or an external video link.
type MediaInput struct {
	AssetID     *uuid.UUID `json:"asset_id"`
	ExternalURL string     `json:"external_url"`
	Alt         string     `json:"alt"`
}

var videoHosts = map[string]bool{"youtube.com": true, "www.youtube.com": true, "youtu.be": true, "vimeo.com": true, "player.vimeo.com": true}

// ProductMediaInput is one entry of a product's media list (create and
// update): media it already has (id), an image to fetch from a URL (url), a
// file already in the store (asset_id) or a YouTube/Vimeo link
// (external_url). Exactly one of them.
type ProductMediaInput struct {
	ID          *uuid.UUID `json:"id,omitempty"`
	URL         string     `json:"url,omitempty"`
	AssetID     *uuid.UUID `json:"asset_id,omitempty"`
	ExternalURL string     `json:"external_url,omitempty"`
	Alt         string     `json:"alt"`
}

// syncMedia makes the product's media exactly items, in that order, and
// returns their ids in order. URLs become files fetched in the background
// (status processing until resized). Media left out are removed from the
// product; their files stay in the library.
func (s *Service) syncMedia(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, productID uuid.UUID, items []ProductMediaInput) ([]uuid.UUID, error) {
	if len(items) > MaxMediaPerProduct {
		return nil, fieldErr("media", "too_many", fmt.Sprintf("A product can have at most %d media.", MaxMediaPerProduct))
	}
	cur, err := q.ProductMedia(ctx, productID)
	if err != nil {
		return nil, err
	}
	have := map[uuid.UUID]string{} // id -> alt
	for _, m := range cur {
		have[m.ID] = m.Alt
	}
	order := make([]uuid.UUID, 0, len(items))
	kept := map[uuid.UUID]bool{}
	for i, it := range items {
		field := fmt.Sprintf("media[%d]", i)
		n := 0
		for _, set := range []bool{it.ID != nil, strings.TrimSpace(it.URL) != "", it.AssetID != nil, strings.TrimSpace(it.ExternalURL) != ""} {
			if set {
				n++
			}
		}
		if n != 1 {
			return nil, fieldErr(field, "invalid", "Give exactly one of id, url, asset_id or external_url.")
		}
		if it.ID != nil {
			alt, ok := have[*it.ID]
			if !ok || kept[*it.ID] {
				return nil, fieldErr(field+".id", "unknown", "This media doesn't belong to the product (or is listed twice).")
			}
			kept[*it.ID] = true
			if a := clean(it.Alt, 512); a != alt {
				if _, err := q.UpdateProductMedia(ctx, catalogdb.UpdateProductMediaParams{ID: *it.ID, ProductID: productID, Alt: a}); err != nil {
					return nil, err
				}
			}
			order = append(order, *it.ID)
			continue
		}
		in := MediaInput{AssetID: it.AssetID, ExternalURL: it.ExternalURL, Alt: it.Alt}
		if u := strings.TrimSpace(it.URL); u != "" {
			a, err := s.media.ImportURLTx(ctx, tx, u, "product_media")
			if err != nil {
				return nil, fieldErr(field+".url", "invalid", errs.As(err).Message)
			}
			in.AssetID = &a.ID
		}
		p, err := s.newMediaRow(ctx, tx, productID, in)
		if err != nil {
			if e := errs.As(err); e.Kind == errs.KindInvalid {
				return nil, fieldErr(field, e.Code, e.Message)
			}
			return nil, err
		}
		m, err := q.InsertProductMedia(ctx, p)
		if err != nil {
			return nil, err
		}
		order = append(order, m.ID)
	}
	for _, m := range cur {
		if kept[m.ID] {
			continue
		}
		if _, err := q.DeleteProductMedia(ctx, catalogdb.DeleteProductMediaParams{ID: m.ID, ProductID: productID}); err != nil {
			return nil, err
		}
		id := m.ID
		if err := q.UnsetVariantImage(ctx, &id); err != nil {
			return nil, err
		}
	}
	for i, id := range order {
		if err := q.SetMediaPosition(ctx, catalogdb.SetMediaPositionParams{ID: id, ProductID: productID, Position: int32(i + 1)}); err != nil { //nolint:gosec // <= 250
			return nil, err
		}
	}
	ms, err := q.ProductMedia(ctx, productID)
	if err != nil {
		return nil, err
	}
	var assets []uuid.UUID
	for _, m := range ms {
		if m.AssetID != nil {
			assets = append(assets, *m.AssetID)
		}
	}
	return order, media.SetReferences(ctx, tx, resourceProduct, productID.String(), map[string][]uuid.UUID{"media": assets})
}

// newMediaRow validates one new media item: a file in this store (image,
// video or 3D model) or a YouTube/Vimeo link.
func (s *Service) newMediaRow(ctx context.Context, tx db.TenantTx, productID uuid.UUID, in MediaInput) (catalogdb.InsertProductMediaParams, error) {
	p := catalogdb.InsertProductMediaParams{StoreID: tx.StoreID(), ID: ids.New(), ProductID: productID, Alt: clean(in.Alt, 512)}
	switch {
	case in.AssetID != nil:
		assets, err := s.media.Views(ctx, tx, []uuid.UUID{*in.AssetID})
		if err != nil {
			return p, err
		}
		a, ok := assets[*in.AssetID]
		if !ok {
			return p, errs.Invalid("asset_not_found", "That file doesn't exist in this store.")
		}
		switch a.Kind {
		case "image", "video", "model3d":
			p.Kind = catalogdb.ProductMediaKind(a.Kind)
		default:
			return p, errs.Invalid("unsupported_media", "Only images, videos and 3D models can be product media.")
		}
		p.AssetID = in.AssetID
		if p.Alt == "" {
			p.Alt = a.Alt
		}
	case in.ExternalURL != "":
		u, err := url.Parse(strings.TrimSpace(in.ExternalURL))
		if err != nil || u.Scheme != "https" || !videoHosts[strings.ToLower(u.Hostname())] {
			return p, errs.Invalid("invalid_video_url", "Use a YouTube or Vimeo link.")
		}
		link := u.String()
		p.Kind, p.ExternalUrl = catalogdb.ProductMediaKindExternalVideo, &link
	default:
		return p, errs.Invalid("media_required", "Choose a file or enter a video link.")
	}
	return p, nil
}

func (s *Service) AttachMedia(ctx context.Context, productID uuid.UUID, in MediaInput) (MediaView, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return MediaView{}, err
	}
	var out MediaView
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		if _, err := q.GetProductForUpdate(ctx, productID); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		existing, err := q.ProductMedia(ctx, productID)
		if err != nil {
			return err
		}
		if len(existing) >= MaxMediaPerProduct {
			return errs.Invalid("too_many_media", "A product can have at most 250 media.")
		}
		p, err := s.newMediaRow(ctx, tx, productID, in)
		if err != nil {
			return err
		}
		m, err := q.InsertProductMedia(ctx, p)
		if err != nil {
			return err
		}
		if err := s.afterMediaChange(ctx, tx, q, productID, "product.media_added", m.ID); err != nil {
			return err
		}
		views, err := s.mediaViews(ctx, tx, q, productID)
		for _, v := range views {
			if v.ID == m.ID {
				out = v
			}
		}
		return err
	})
	return out, err
}

func (s *Service) UpdateMedia(ctx context.Context, productID, mediaID uuid.UUID, alt string) error {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		_, err := q.UpdateProductMedia(ctx, catalogdb.UpdateProductMediaParams{ID: mediaID, ProductID: productID, Alt: clean(alt, 512)})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMediaNotFound
		}
		if err != nil {
			return err
		}
		return s.afterMediaChange(ctx, tx, q, productID, "product.media_updated", mediaID)
	})
}

// ReorderMedia sets the order; ids must be exactly the product's media.
func (s *Service) ReorderMedia(ctx context.Context, productID uuid.UUID, order []uuid.UUID) error {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		cur, err := q.ProductMedia(ctx, productID)
		if err != nil {
			return err
		}
		have := map[uuid.UUID]bool{}
		for _, m := range cur {
			have[m.ID] = true
		}
		seen := map[uuid.UUID]bool{}
		for _, id := range order {
			if !have[id] || seen[id] {
				return errs.Invalid("invalid_order", "The order must list each of the product's media once.")
			}
			seen[id] = true
		}
		if len(order) != len(cur) {
			return errs.Invalid("invalid_order", "The order must list each of the product's media once.")
		}
		for i, id := range order {
			if err := q.SetMediaPosition(ctx, catalogdb.SetMediaPositionParams{ID: id, ProductID: productID, Position: int32(i + 1)}); err != nil { //nolint:gosec // <= 250
				return err
			}
		}
		return s.afterMediaChange(ctx, tx, q, productID, "product.media_reordered", uuid.Nil)
	})
}

// RemoveMedia detaches media from the product (the file stays in the library).
func (s *Service) RemoveMedia(ctx context.Context, productID, mediaID uuid.UUID) error {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		if _, err := q.DeleteProductMedia(ctx, catalogdb.DeleteProductMediaParams{ID: mediaID, ProductID: productID}); errors.Is(err, pgx.ErrNoRows) {
			return ErrMediaNotFound
		} else if err != nil {
			return err
		}
		if err := q.UnsetVariantImage(ctx, &mediaID); err != nil {
			return err
		}
		return s.afterMediaChange(ctx, tx, q, productID, "product.media_removed", mediaID)
	})
}

// afterMediaChange keeps asset references, the product version (caches) and
// the audit log and events in step with media edits.
func (s *Service) afterMediaChange(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, productID uuid.UUID, action string, mediaID uuid.UUID) error {
	ms, err := q.ProductMedia(ctx, productID)
	if err != nil {
		return err
	}
	var assets []uuid.UUID
	for _, m := range ms {
		if m.AssetID != nil {
			assets = append(assets, *m.AssetID)
		}
	}
	if err := media.SetReferences(ctx, tx, resourceProduct, productID.String(), map[string][]uuid.UUID{"media": assets}); err != nil {
		return err
	}
	if err := q.TouchProduct(ctx, productID); err != nil {
		return err
	}
	meta := map[string]any{}
	if mediaID != uuid.Nil {
		meta["media_id"] = mediaID.String()
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: resourceProduct, ResourceID: productID.String(), Metadata: meta}); err != nil {
		return err
	}
	return s.events.Emit(ctx, tx, "product.updated", outbox.Resource{Type: resourceProduct, ID: productID.String()}, nil)
}

func (s *Service) mediaViews(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, productID uuid.UUID) ([]MediaView, error) {
	ms, err := q.ProductMedia(ctx, productID)
	if err != nil {
		return nil, err
	}
	var assetIDs []uuid.UUID
	for _, m := range ms {
		if m.AssetID != nil {
			assetIDs = append(assetIDs, *m.AssetID)
		}
	}
	assets, err := s.media.Views(ctx, tx, assetIDs)
	if err != nil {
		return nil, err
	}
	out := make([]MediaView, 0, len(ms))
	for _, m := range ms {
		v := MediaView{ID: m.ID, Kind: string(m.Kind), AssetID: m.AssetID, ExternalURL: m.ExternalUrl, Alt: m.Alt, Position: m.Position}
		if m.AssetID != nil {
			a, ok := assets[*m.AssetID]
			if !ok {
				v.Status = "missing"
			} else {
				v.Status, v.URL, v.Preview = a.Status, a.URL, preview(a)
			}
		} else {
			v.Status = "ready"
		}
		out = append(out, v)
	}
	return out, nil
}

// preview: the smallest rendition at least 200px wide, for lists and editors.
func preview(a media.Asset) string {
	best := ""
	bestW := 0
	for _, v := range a.Variants {
		if v.Format != "webp" {
			continue
		}
		if v.Width >= 200 && (bestW == 0 || v.Width < bestW) {
			best, bestW = v.URL, v.Width
		}
	}
	if best == "" {
		return a.URL
	}
	return best
}
