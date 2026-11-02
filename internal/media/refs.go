package media

import (
	"context"
	"io"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/media/mediadb"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/storage"
)

// SetReferences records which assets a resource uses (field -> asset ids), so
// the library shows "used in" and refuses silent deletion (specs 24 §5). It
// replaces the resource's previous references; nil clears them. Product
// media files nothing uses any more (the image was removed or the product
// deleted) are deleted with them.
func SetReferences(ctx context.Context, tx db.TenantTx, refType, refID string, refs map[string][]uuid.UUID) error {
	q := mediadb.New(tx)
	var before []uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT coalesce(array_agg(asset_id), '{}') FROM asset_references WHERE ref_type = $1 AND ref_id = $2`,
		refType, refID).Scan(&before); err != nil {
		return err
	}
	if err := q.RemoveAssetReferences(ctx, mediadb.RemoveAssetReferencesParams{RefType: refType, RefID: refID}); err != nil {
		return err
	}
	for field, assets := range refs {
		for _, a := range assets {
			if err := q.AddAssetReference(ctx, mediadb.AddAssetReferenceParams{StoreID: tx.StoreID(), AssetID: a,
				RefType: refType, RefID: refID, Field: field}); err != nil {
				return err
			}
		}
	}
	return deleteOrphans(ctx, tx, before)
}

// deleteOrphans deletes the product media files among ids that no resource
// references and no live product shows. Pending imports and processing of
// them stop (workers skip deleted assets); they stop counting towards the
// storage limit at once, and the purge job removes them within a minute. Files uploaded to the library stay until deleted there.
func deleteOrphans(ctx context.Context, tx db.TenantTx, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `UPDATE assets a SET deleted_at = now(), version = version + 1
		WHERE a.id = ANY($1) AND a.deleted_at IS NULL AND a.purpose = 'product_media'
		  AND NOT EXISTS (SELECT 1 FROM asset_references r WHERE r.store_id = a.store_id AND r.asset_id = a.id)
		  AND NOT EXISTS (SELECT 1 FROM product_media pm JOIN products p ON p.store_id = pm.store_id AND p.id = pm.product_id
		                  WHERE pm.store_id = a.store_id AND pm.asset_id = a.id AND p.deleted_at IS NULL)`, ids)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	// Deleted files stop counting towards the storage limit at once.
	return mediadb.New(tx).RecomputeUsage(ctx, tx.StoreID())
}

// Views loads assets (in the caller's transaction) for embedding in other
// resources, e.g. product media. Missing or deleted ids are absent.
func (s *Service) Views(ctx context.Context, tx db.TenantTx, ids []uuid.UUID) (map[uuid.UUID]Asset, error) {
	out := map[uuid.UUID]Asset{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := mediadb.New(tx).GetAssetsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, a := range rows {
		out[a.ID] = s.view(a)
	}
	return out, nil
}

// Open streams a stored (ready) asset's original, e.g. an uploaded CSV.
func (s *Service) Open(ctx context.Context, tx db.TenantTx, id uuid.UUID) (io.ReadCloser, Asset, error) {
	a, err := mediadb.New(tx).GetAsset(ctx, id)
	if err != nil {
		return nil, Asset{}, ErrAssetNotFound
	}
	switch {
	case a.Status == mediadb.AssetStatusReady && a.StorageKey != nil:
		rc, err := s.store.Get(ctx, a.Public, *a.StorageKey)
		return rc, s.view(a), err
	case a.Status == mediadb.AssetStatusProcessing && a.StagingKey != nil:
		// Just uploaded: the worker hasn't moved it out of staging yet (an
		// import previewed right after upload). Staging is always private.
		rc, err := s.store.Get(ctx, false, *a.StagingKey)
		return rc, s.view(a), err
	}
	return nil, Asset{}, ErrAssetNotFound
}

// Storage exposes the object store to modules writing generated files
// (exports) into the private bucket.
func (s *Service) Storage() *storage.Store { return s.store }

// EmailLogo is the logo a store's emails show: the checkout logo, else the
// brand logo from onboarding (fallback). Only a public PNG, JPEG or GIF
// original qualifies (the WebP renditions don't show in Outlook); "" when
// there's none.
func (s *Service) EmailLogo(ctx context.Context, storeID uuid.UUID, fallback *uuid.UUID) string {
	var url string
	_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var id *uuid.UUID
		_ = tx.QueryRow(ctx, `SELECT logo_asset_id FROM checkout_settings`).Scan(&id)
		if id == nil {
			id = fallback
		}
		if id == nil {
			return nil
		}
		a, err := mediadb.New(tx).GetAsset(ctx, *id)
		if err != nil {
			return err // no logo
		}
		if a.DeletedAt != nil {
			return nil
		}
		switch a.ContentType {
		case "image/png", "image/jpeg", "image/gif":
			if v := s.view(a); v.URL != "" {
				url = v.URL
			}
		}
		return nil
	})
	return url
}
