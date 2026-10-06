package media

import (
	"context"
	"io"

	"github.com/google/uuid"

	"github.com/ecom-platform/ecom/internal/media/mediadb"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/storage"
)

// SetReferences records which assets a resource uses (field -> asset ids), so
// the library shows "used in" and refuses silent deletion (specs 24 §5). It
// replaces the resource's previous references; nil clears them.
func SetReferences(ctx context.Context, tx db.TenantTx, refType, refID string, refs map[string][]uuid.UUID) error {
	q := mediadb.New(tx)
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
	return nil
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
