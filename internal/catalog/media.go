package catalog

import (
	"context"
	"encoding/json"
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
	// USDZAssetID: for a 3D model, the merchant's own USDZ for iPhone and
	// iPad AR (specs-v2/68). Without one, a USDZ is made from the model.
	USDZAssetID *uuid.UUID `json:"usdz_asset_id,omitempty"`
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
	USDZAssetID *uuid.UUID `json:"usdz_asset_id,omitempty"` // 3D models: the merchant's own USDZ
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
			if it.USDZAssetID != nil {
				if err := s.setUSDZ(ctx, tx, productID, *it.ID, it.USDZAssetID); err != nil {
					return nil, fieldErr(field+".usdz_asset_id", "invalid", errs.As(err).Message)
				}
			}
			order = append(order, *it.ID)
			continue
		}
		in := MediaInput{AssetID: it.AssetID, ExternalURL: it.ExternalURL, Alt: it.Alt, USDZAssetID: it.USDZAssetID}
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
		if in.USDZAssetID != nil {
			if err := s.setUSDZ(ctx, tx, productID, m.ID, in.USDZAssetID); err != nil {
				return nil, fieldErr(field+".usdz_asset_id", "invalid", errs.As(err).Message)
			}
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
		if u := usdzOf(m.Sources); u != nil {
			assets = append(assets, *u)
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
		case "model3d":
			if a.ContentType == usdzType {
				return p, errs.Invalid("usdz_needs_model", "Add the 3D model as a .glb file; a USDZ goes with it, for iPhone and iPad.")
			}
			p.Kind = catalogdb.ProductMediaKind(a.Kind)
		case "image", "video":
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
		if in.USDZAssetID != nil {
			if err := s.setUSDZ(ctx, tx, productID, m.ID, in.USDZAssetID); err != nil {
				return err
			}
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

// MediaUpdate changes a media's alt text and, for a 3D model, its USDZ
// (usdz_asset_id: an id sets it, "" removes it, left out keeps it).
type MediaUpdate struct {
	Alt         string  `json:"alt"`
	USDZAssetID *string `json:"usdz_asset_id,omitempty"`
}

func (s *Service) UpdateMedia(ctx context.Context, productID, mediaID uuid.UUID, in MediaUpdate) error {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		_, err := q.UpdateProductMedia(ctx, catalogdb.UpdateProductMediaParams{ID: mediaID, ProductID: productID, Alt: clean(in.Alt, 512)})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMediaNotFound
		}
		if err != nil {
			return err
		}
		if in.USDZAssetID != nil {
			var u *uuid.UUID
			if *in.USDZAssetID != "" {
				id, err := uuid.Parse(*in.USDZAssetID)
				if err != nil {
					return fieldErr("usdz_asset_id", "invalid", "Not a file id.")
				}
				u = &id
			}
			if err := s.setUSDZ(ctx, tx, productID, mediaID, u); err != nil {
				return err
			}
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
	if err := s.refreshMediaRefs(ctx, tx, q, productID); err != nil {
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
	var modelIDs []uuid.UUID
	for _, m := range ms {
		if m.Kind == catalogdb.ProductMediaKindModel3d && m.AssetID != nil {
			modelIDs = append(modelIDs, *m.AssetID)
			if u := usdzOf(m.Sources); u != nil {
				assetIDs = append(assetIDs, *u)
			}
		}
	}
	assets, err := s.media.Views(ctx, tx, assetIDs)
	if err != nil {
		return nil, err
	}
	models, err := s.modelViews(ctx, tx, modelIDs)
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
			if ok && m.Kind == catalogdb.ProductMediaKindModel3d {
				mv := models[a.ID]
				if mv.Warnings == nil {
					mv.Warnings = []string{}
				}
				var usdz *media.Asset
				if u := usdzOf(m.Sources); u != nil {
					mv.USDZAssetID = u
					if x, ok := assets[*u]; ok {
						usdz = &x
					}
				}
				mv.GLBURL, mv.USDZURL, mv.PosterURL = ModelSources(a, usdz)
				if v.Preview == a.URL {
					v.Preview = mv.PosterURL // a model has no image until it's rendered
				}
				v.Model = &mv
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

// ---------- 3D models (specs-v2/68) ----------

const usdzType = "model/vnd.usdz+zip"

// setUSDZ sets (or, with nil, removes) a 3D model media's own USDZ.
func (s *Service) setUSDZ(ctx context.Context, tx db.TenantTx, productID, mediaID uuid.UUID, assetID *uuid.UUID) error {
	var kind string
	err := tx.QueryRow(ctx, `SELECT kind::text FROM product_media WHERE id = $1 AND product_id = $2`, mediaID, productID).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMediaNotFound
	}
	if err != nil {
		return err
	}
	if assetID == nil {
		_, err = tx.Exec(ctx, `UPDATE product_media SET sources = sources - 'usdz_asset_id' WHERE id = $1`, mediaID)
		return err
	}
	if kind != "model3d" {
		return errs.Invalid("usdz_needs_model", "A USDZ file goes with a 3D model.", errs.FieldError{Field: "usdz_asset_id", Code: "invalid", Message: "Only 3D models take a USDZ file."})
	}
	views, err := s.media.Views(ctx, tx, []uuid.UUID{*assetID})
	if err != nil {
		return err
	}
	a, ok := views[*assetID]
	if !ok || a.ContentType != usdzType {
		return errs.Invalid("usdz_invalid", "Choose a .usdz file from this store.", errs.FieldError{Field: "usdz_asset_id", Code: "invalid", Message: "Choose a .usdz file."})
	}
	_, err = tx.Exec(ctx, `UPDATE product_media SET sources = sources || jsonb_build_object('usdz_asset_id', $2::text) WHERE id = $1`, mediaID, assetID.String())
	return err
}

func (s *Service) refreshMediaRefs(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, productID uuid.UUID) error {
	ms, err := q.ProductMedia(ctx, productID)
	if err != nil {
		return err
	}
	var assets []uuid.UUID
	for _, m := range ms {
		if m.AssetID != nil {
			assets = append(assets, *m.AssetID)
		}
		if u := usdzOf(m.Sources); u != nil {
			assets = append(assets, *u)
		}
	}
	return media.SetReferences(ctx, tx, resourceProduct, productID.String(), map[string][]uuid.UUID{"media": assets})
}

func usdzOf(sources []byte) *uuid.UUID {
	var src struct {
		USDZ *uuid.UUID `json:"usdz_asset_id"`
	}
	_ = json.Unmarshal(sources, &src)
	return src.USDZ
}

// ModelView is what a product's 3D model media carries in the API.
type ModelView struct {
	GLBURL        string             `json:"glb_url"`            // what viewers load (optimized when it could be)
	USDZURL       string             `json:"usdz_url,omitempty"` // iOS Quick Look: the merchant's, else the converted one
	USDZAssetID   *uuid.UUID         `json:"usdz_asset_id,omitempty"`
	PosterURL     string             `json:"poster_url,omitempty"`
	Vertices      int64              `json:"vertices"`
	Triangles     int64              `json:"triangles"`
	FileSize      int64              `json:"file_size"`
	OptimizedSize *int64             `json:"optimized_size,omitempty"`
	Dimensions    map[string]float64 `json:"dimensions,omitempty"` // metres
	Warnings      []string           `json:"warnings"`
}

func (s *Service) modelViews(ctx context.Context, tx db.TenantTx, ids []uuid.UUID) (map[uuid.UUID]ModelView, error) {
	out := map[uuid.UUID]ModelView{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT asset_id, vertices, triangles, file_size, optimized_size, dimensions, validation_report->'warnings'
		FROM model_metadata WHERE asset_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var v ModelView
		var dims, warns []byte
		if err := rows.Scan(&id, &v.Vertices, &v.Triangles, &v.FileSize, &v.OptimizedSize, &dims, &warns); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(dims, &v.Dimensions)
		_ = json.Unmarshal(warns, &v.Warnings)
		out[id] = v
	}
	return out, rows.Err()
}

// ModelSources picks a model asset's URLs: the optimized GLB when there is
// one, the USDZ (the merchant's own first), the largest poster.
func ModelSources(a media.Asset, usdz *media.Asset) (glb, usdzURL, poster string) {
	glb = a.URL
	best := 0
	for _, v := range a.Variants {
		switch v.Format {
		case "glb":
			glb = v.URL
		case "usdz":
			usdzURL = v.URL
		case "poster":
			if v.Width >= best {
				poster, best = v.URL, v.Width
			}
		}
	}
	if usdz != nil && usdz.URL != "" {
		usdzURL = usdz.URL
	}
	return glb, usdzURL, poster
}
