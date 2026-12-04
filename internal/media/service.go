// Package media is the file library and image pipeline (specs 24): direct-to-
// storage uploads, magic-byte validation, processing jobs, and asset metadata.
package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/media/mediadb"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/events"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/tenancy"
)

const (
	uploadURLTTL    = 5 * time.Minute
	uploadExpiry    = 24 * time.Hour // orphan cleanup (specs 24 §7)
	sniffBytes      = 512
	defaultQuotaGiB = 5
)

var (
	ErrAssetNotFound  = errs.NotFound("asset_not_found", "File not found.")
	ErrUploadNotFound = errs.NotFound("upload_not_found", "Upload not found or expired.")
)

// Quotas returns a store's storage limit (module 29 plan limits). Nil means
// the default quota.
type Quotas interface {
	StorageBytes(ctx context.Context, storeID uuid.UUID) (int64, error)
}

type Service struct {
	tdb    *db.TenantDB
	store  *storage.Store
	jobs   *jobs.Client
	rc     redis.Cmdable
	quotas Quotas
	log    *slog.Logger
}

func NewService(tdb *db.TenantDB, st *storage.Store, jc *jobs.Client, rc redis.Cmdable, quotas Quotas, log *slog.Logger) *Service {
	return &Service{tdb: tdb, store: st, jobs: jc, rc: rc, quotas: quotas, log: log}
}

// SetStorage swaps the object store (tests use an in-memory S3).
func (s *Service) SetStorage(st *storage.Store) { s.store = st }

func (s *Service) quota(ctx context.Context, storeID uuid.UUID) (int64, error) {
	if s.quotas != nil {
		return s.quotas.StorageBytes(ctx, storeID)
	}
	return defaultQuotaGiB << 30, nil
}

func storeOf(ctx context.Context) (uuid.UUID, error) {
	sc, ok := tenancy.FromContext(ctx)
	if !ok {
		return uuid.Nil, ErrAssetNotFound
	}
	return sc.ID, nil
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx, q *mediadb.Queries) error) error {
	storeID, err := storeOf(ctx)
	if err != nil {
		return err
	}
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error { return fn(tx, mediadb.New(tx)) })
	var e *errs.Error
	if err != nil && !errors.As(err, &e) {
		return errs.Internal(err)
	}
	return err
}

// ---------- upload flow ----------

type UploadRequest struct {
	Filename    string     `json:"filename"`
	ContentType string     `json:"content_type"`
	Size        int64      `json:"size"`
	Purpose     string     `json:"purpose"`
	ReplacesID  *uuid.UUID `json:"replaces_id,omitempty"` // "replace file"
}

type UploadTicket struct {
	UploadID  uuid.UUID         `json:"upload_id"`
	URL       string            `json:"url"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expires_at"`
}

func cleanFilename(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	if name == "" || name == "." || name == "/" {
		name = "file"
	}
	if len(name) > 255 {
		name = name[:255]
	}
	return name
}

// CreateUpload checks permission, type, size and quota *before* any bytes are
// sent (specs 24 §8), then returns a presigned PUT to a private staging key.
// Nothing becomes public until the worker has sanitized it.
func (s *Service) CreateUpload(ctx context.Context, in UploadRequest) (UploadTicket, error) {
	p, ok := Purposes[in.Purpose]
	if !ok {
		return UploadTicket{}, errs.Invalid("invalid_purpose", "Unknown upload purpose.")
	}
	if err := authz.Require(ctx, p.Permission); err != nil {
		return UploadTicket{}, err
	}
	declared := strings.ToLower(strings.TrimSpace(in.ContentType))
	if strings.Contains(declared, "html") || strings.Contains(declared, "javascript") {
		return UploadTicket{}, errs.Invalid("type_not_allowed", "This file type is not allowed.")
	}
	if declared == "" || declared == "application/octet-stream" {
		declared = typeByExtension(in.Filename) // browsers send no type for .glb and .usdz
	}
	kind := KindOf(declared)
	if !p.Kinds[kind] {
		return UploadTicket{}, errs.Invalid("type_not_allowed", "This file type is not allowed here.")
	}
	if in.Size <= 0 || in.Size > p.MaxBytes[kind] {
		return UploadTicket{}, errs.Invalid("file_too_large",
			fmt.Sprintf("Files of this type can be at most %d MB.", p.MaxBytes[kind]/mb),
			errs.FieldError{Field: "size", Code: "too_large", Message: "File is too large."})
	}
	storeID, err := storeOf(ctx)
	if err != nil {
		return UploadTicket{}, err
	}
	limit, err := s.quota(ctx, storeID)
	if err != nil {
		return UploadTicket{}, errs.Internal(err)
	}
	e, _ := authz.FromContext(ctx)
	id := ids.New()
	key := storage.StoreKey(storeID, "uploads", id.String())
	var ticket UploadTicket
	err = s.inStore(ctx, func(_ db.TenantTx, q *mediadb.Queries) error {
		used, err := q.GetUsage(ctx, storeID)
		if err != nil {
			return err
		}
		if used+in.Size > limit {
			return errs.Forbidden("storage_quota_exceeded",
				fmt.Sprintf("Storage limit reached (%.1f of %.1f GB used). Delete files or upgrade your plan.",
					float64(used)/(1<<30), float64(limit)/(1<<30)))
		}
		if in.ReplacesID != nil {
			if _, err := q.GetAsset(ctx, *in.ReplacesID); err != nil {
				return ErrAssetNotFound
			}
		}
		up, err := q.InsertUpload(ctx, mediadb.InsertUploadParams{
			StoreID: storeID, ID: id, Purpose: p.Key, Filename: cleanFilename(in.Filename), ContentType: declared,
			SizeBytes: in.Size, StorageKey: key, ReplacesID: in.ReplacesID, CreatedBy: &e.UserID,
			ExpiresAt: time.Now().Add(uploadExpiry),
		})
		if err != nil {
			return err
		}
		url, hdr, err := s.store.PresignPut(ctx, false, key, declared, in.Size, uploadURLTTL)
		if err != nil {
			return err
		}
		ticket = UploadTicket{UploadID: up.ID, URL: url, Method: "PUT", Headers: map[string]string{},
			ExpiresAt: time.Now().Add(uploadURLTTL)}
		for k := range hdr {
			ticket.Headers[k] = hdr.Get(k)
		}
		return nil
	})
	return ticket, err
}

// CompleteUpload verifies what actually arrived (size, magic bytes) and
// creates or replaces the asset, then queues processing.
func (s *Service) CompleteUpload(ctx context.Context, uploadID uuid.UUID) (Asset, error) {
	var out mediadb.Asset
	err := s.inStore(ctx, func(tx db.TenantTx, q *mediadb.Queries) error {
		up, err := q.GetUploadForUpdate(ctx, uploadID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (up.Status != mediadb.UploadStatusPending || time.Now().After(up.ExpiresAt))) {
			return ErrUploadNotFound
		}
		if err != nil {
			return err
		}
		p := Purposes[up.Purpose]
		if err := authz.Require(ctx, p.Permission); err != nil {
			return err
		}
		info, err := s.store.Head(ctx, false, up.StorageKey)
		if errors.Is(err, storage.ErrNotFound) {
			return errs.Invalid("upload_missing", "The file was not received. Upload it again.")
		}
		if err != nil {
			return err
		}
		if info.Size != up.SizeBytes {
			return errs.Invalid("upload_size_mismatch", "The uploaded file does not match its declared size.")
		}
		head, err := s.store.ReadPrefix(ctx, false, up.StorageKey, sniffBytes)
		if err != nil {
			return err
		}
		sniffed := Sniff(head)
		if sniffed == "" || !p.Types[sniffed] || !compatible(up.ContentType, sniffed) {
			_ = s.store.Delete(ctx, false, up.StorageKey)
			return errs.Invalid("type_mismatch", "The file content does not match an allowed file type.")
		}
		kind := KindOf(sniffed)
		if !p.Kinds[kind] {
			_ = s.store.Delete(ctx, false, up.StorageKey)
			return errs.Invalid("type_not_allowed", "This file type is not allowed here.")
		}

		action := "asset.created"
		if up.ReplacesID != nil {
			out, err = q.ReplaceAssetSource(ctx, mediadb.ReplaceAssetSourceParams{
				ID: *up.ReplacesID, Filename: up.Filename, ContentType: sniffed, SizeBytes: up.SizeBytes,
				Kind: kind, StagingKey: &up.StorageKey,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrAssetNotFound
			}
			action = "asset.replaced"
		} else {
			out, err = q.InsertAsset(ctx, mediadb.InsertAssetParams{
				StoreID: tx.StoreID(), ID: ids.New(), Kind: kind, Purpose: p.Key, Filename: up.Filename,
				ContentType: sniffed, SizeBytes: up.SizeBytes, Public: p.Public, StagingKey: &up.StorageKey,
				Status: mediadb.AssetStatusProcessing, CreatedBy: up.CreatedBy,
			})
		}
		if err != nil {
			return err
		}
		if err := q.CompleteUpload(ctx, mediadb.CompleteUploadParams{ID: up.ID, AssetID: &out.ID}); err != nil {
			return err
		}
		if err := q.AddUsage(ctx, mediadb.AddUsageParams{StoreID: tx.StoreID(), Delta: up.SizeBytes}); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, ProcessArgs{Store: jobs.Store{ID: tx.StoreID()}, AssetID: out.ID}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "asset", ResourceID: out.ID.String(),
			Metadata: map[string]any{"filename": out.Filename, "content_type": sniffed, "size": up.SizeBytes, "purpose": p.Key}})
	})
	if err != nil {
		return Asset{}, err
	}
	return s.view(out), nil
}

// ImportBytes stores a file the platform supplies (sample data images,
// specs 32) as a new asset, under the same checks as an upload: allowed
// type for the purpose (by content), size and storage quota. Processing
// (sanitizing, renditions) runs in the background as for uploads.
func (s *Service) ImportBytes(ctx context.Context, purpose, filename string, data []byte) (Asset, error) {
	p, ok := Purposes[purpose]
	if !ok {
		return Asset{}, errs.Invalid("invalid_purpose", "Unknown upload purpose.")
	}
	if err := authz.Require(ctx, p.Permission); err != nil {
		return Asset{}, err
	}
	sniffed := Sniff(data[:min(len(data), sniffBytes)])
	kind := KindOf(sniffed)
	if sniffed == "" || !p.Types[sniffed] || !p.Kinds[kind] {
		return Asset{}, errs.Invalid("type_not_allowed", "This file type is not allowed here.")
	}
	size := int64(len(data))
	if size == 0 || size > p.MaxBytes[kind] {
		return Asset{}, errs.Invalid("file_too_large", fmt.Sprintf("Files of this type can be at most %d MB.", p.MaxBytes[kind]/mb))
	}
	storeID, err := storeOf(ctx)
	if err != nil {
		return Asset{}, err
	}
	limit, err := s.quota(ctx, storeID)
	if err != nil {
		return Asset{}, errs.Internal(err)
	}
	key := storage.StoreKey(storeID, "uploads", ids.New().String())
	if err := s.store.Put(ctx, false, key, bytes.NewReader(data), size, storage.PutOptions{ContentType: sniffed}); err != nil {
		return Asset{}, err
	}
	var by *uuid.UUID
	if e, ok := authz.FromContext(ctx); ok && e.UserID != uuid.Nil {
		by = &e.UserID
	}
	var out mediadb.Asset
	err = s.inStore(ctx, func(tx db.TenantTx, q *mediadb.Queries) error {
		used, err := q.GetUsage(ctx, storeID)
		if err != nil {
			return err
		}
		if used+size > limit {
			return errs.Forbidden("storage_quota_exceeded", "Storage limit reached. Delete files or upgrade your plan.")
		}
		out, err = q.InsertAsset(ctx, mediadb.InsertAssetParams{
			StoreID: tx.StoreID(), ID: ids.New(), Kind: kind, Purpose: p.Key, Filename: cleanFilename(filename),
			ContentType: sniffed, SizeBytes: size, Public: p.Public, StagingKey: &key, Status: mediadb.AssetStatusProcessing, CreatedBy: by,
		})
		if err != nil {
			return err
		}
		if err := q.AddUsage(ctx, mediadb.AddUsageParams{StoreID: tx.StoreID(), Delta: size}); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, ProcessArgs{Store: jobs.Store{ID: tx.StoreID()}, AssetID: out.ID}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "asset.created", ResourceType: "asset", ResourceID: out.ID.String(),
			Metadata: map[string]any{"filename": out.Filename, "content_type": sniffed, "size": size, "purpose": p.Key}})
	})
	if err != nil {
		_ = s.store.Delete(ctx, false, key)
		return Asset{}, err
	}
	return s.view(out), nil
}

// ImportURL queues a fetch of a remote file (product CSV import, migrations).
// The worker fetches through the SSRF-safe client.
func (s *Service) ImportURL(ctx context.Context, rawURL, purpose string) (Asset, error) {
	p, ok := Purposes[purpose]
	if !ok || !p.Public {
		return Asset{}, errs.Invalid("invalid_purpose", "Unknown upload purpose.")
	}
	if err := authz.Require(ctx, p.Permission); err != nil {
		return Asset{}, err
	}
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return Asset{}, errs.Invalid("invalid_url", "Enter an http(s) URL.")
	}
	var out Asset
	err := s.inStore(ctx, func(tx db.TenantTx, _ *mediadb.Queries) error {
		var err error
		out, err = s.ImportURLTx(ctx, tx, rawURL, p.Key)
		return err
	})
	return out, err
}

// ImportURLTx creates an asset fetched from rawURL in the background, inside
// the caller's transaction. The caller has checked permissions (e.g. a product
// CSV import job importing "Image Src" columns).
func (s *Service) ImportURLTx(ctx context.Context, tx db.TenantTx, rawURL, purpose string) (Asset, error) {
	p, ok := Purposes[purpose]
	if !ok || !p.Public {
		return Asset{}, errs.Invalid("invalid_purpose", "Unknown upload purpose.")
	}
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return Asset{}, errs.Invalid("invalid_url", "Enter an http(s) URL.")
	}
	var by *uuid.UUID
	if e, ok := authz.FromContext(ctx); ok {
		by = &e.UserID
	}
	q := mediadb.New(tx)
	out, err := q.InsertAsset(ctx, mediadb.InsertAssetParams{
		StoreID: tx.StoreID(), ID: ids.New(), Kind: mediadb.AssetKindImage, Purpose: p.Key,
		Filename: cleanFilename(path.Base(strings.SplitN(rawURL, "?", 2)[0])), ContentType: "application/octet-stream",
		Public: p.Public, Status: mediadb.AssetStatusUploading, CreatedBy: by,
	})
	if err != nil {
		return Asset{}, err
	}
	if _, err := jobs.InsertForStore(ctx, s.jobs, tx, ImportArgs{Store: jobs.Store{ID: tx.StoreID()}, AssetID: out.ID, URL: rawURL}, nil); err != nil {
		return Asset{}, err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "asset.import_requested", ResourceType: "asset", ResourceID: out.ID.String(),
		Metadata: map[string]any{"url": rawURL}}); err != nil {
		return Asset{}, err
	}
	return s.view(out), nil
}

// ---------- library ----------

// Variant is one generated rendition stored with the asset.
type Variant struct {
	Width  int    `json:"width"`
	Height int    `json:"height,omitempty"`
	Format string `json:"format"`
	Key    string `json:"key"`
	Size   int64  `json:"size"`
}

type VariantView struct {
	Width  int    `json:"width"`
	Height int    `json:"height,omitempty"`
	Format string `json:"format"`
	URL    string `json:"url"`
}

type Asset struct {
	ID              uuid.UUID         `json:"id"`
	Kind            string            `json:"kind"`
	Filename        string            `json:"filename"`
	ContentType     string            `json:"content_type"`
	Size            int64             `json:"size"`
	Width           *int32            `json:"width,omitempty"`
	Height          *int32            `json:"height,omitempty"`
	DurationMS      *int32            `json:"duration_ms,omitempty"`
	Alt             string            `json:"alt"`
	AltTranslations map[string]string `json:"alt_translations"`
	FocalX          *float32          `json:"focal_x,omitempty"`
	FocalY          *float32          `json:"focal_y,omitempty"`
	DominantColor   *string           `json:"dominant_color,omitempty"`
	Blurhash        *string           `json:"blurhash,omitempty"`
	Status          string            `json:"status"`
	Error           *string           `json:"error,omitempty"`
	Public          bool              `json:"public"`
	URL             string            `json:"url,omitempty"` // public original
	Variants        []VariantView     `json:"variants"`
	CreatedAt       time.Time         `json:"created_at"`
	Version         int32             `json:"version"`
}

func (s *Service) view(a mediadb.Asset) Asset {
	v := Asset{ID: a.ID, Kind: string(a.Kind), Filename: a.Filename, ContentType: a.ContentType, Size: a.SizeBytes,
		Width: a.Width, Height: a.Height, DurationMS: a.DurationMs, Alt: a.Alt, FocalX: a.FocalX, FocalY: a.FocalY,
		DominantColor: a.DominantColor, Blurhash: a.Blurhash, Status: string(a.Status), Error: a.Error,
		Public: a.Public, CreatedAt: a.CreatedAt, Version: a.Version, Variants: []VariantView{}, AltTranslations: map[string]string{}}
	_ = json.Unmarshal(a.AltTranslations, &v.AltTranslations)
	if a.Public && a.StorageKey != nil && a.Status == mediadb.AssetStatusReady {
		v.URL = s.store.PublicURL(*a.StorageKey)
		var vars []Variant
		_ = json.Unmarshal(a.Variants, &vars)
		for _, x := range vars {
			v.Variants = append(v.Variants, VariantView{Width: x.Width, Height: x.Height, Format: x.Format, URL: s.store.PublicURL(x.Key)})
		}
	}
	return v
}

func requireLibrary(ctx context.Context) error {
	if authz.Require(ctx, authz.SettingsFiles) == nil || authz.Require(ctx, authz.ProductsEdit) == nil {
		return nil
	}
	return authz.ErrForbidden
}

type ListFilter struct {
	Kind   string
	Query  string
	Limit  int
	Before *struct {
		T  time.Time
		ID uuid.UUID
	}
}

func (s *Service) List(ctx context.Context, f ListFilter) ([]Asset, bool, error) {
	if err := requireLibrary(ctx); err != nil {
		return nil, false, err
	}
	p := mediadb.ListAssetsParams{Lim: int32(min(max(f.Limit, 1), 250) + 1)} //nolint:gosec // bounded
	if f.Kind != "" {
		k := mediadb.AssetKind(f.Kind)
		if !k.Valid() {
			return nil, false, errs.Invalid("invalid_filter", "Unknown kind.")
		}
		p.Kind = &k
	}
	if f.Query != "" {
		q := strings.ReplaceAll(strings.ReplaceAll(f.Query, "%", `\%`), "_", `\_`)
		p.Q = &q
	}
	if f.Before != nil {
		p.BeforeTime, p.BeforeID = &f.Before.T, &f.Before.ID
	}
	var rows []mediadb.Asset
	err := s.inStore(ctx, func(_ db.TenantTx, q *mediadb.Queries) error {
		var err error
		rows, err = q.ListAssets(ctx, p)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	more := len(rows) > int(p.Lim)-1
	if more {
		rows = rows[:len(rows)-1]
	}
	out := make([]Asset, len(rows))
	for i, r := range rows {
		out[i] = s.view(r)
	}
	return out, more, nil
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (Asset, error) {
	if err := requireLibrary(ctx); err != nil {
		return Asset{}, err
	}
	var a mediadb.Asset
	err := s.inStore(ctx, func(_ db.TenantTx, q *mediadb.Queries) error {
		var err error
		a, err = q.GetAsset(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAssetNotFound
		}
		return err
	})
	return s.view(a), err
}

type MetaUpdate struct {
	Alt             string            `json:"alt"`
	AltTranslations map[string]string `json:"alt_translations"`
	FocalX          *float32          `json:"focal_x"`
	FocalY          *float32          `json:"focal_y"`
	Version         int32             `json:"version"`
}

func (s *Service) UpdateMeta(ctx context.Context, id uuid.UUID, in MetaUpdate) (Asset, error) {
	if err := requireLibrary(ctx); err != nil {
		return Asset{}, err
	}
	for _, f := range []*float32{in.FocalX, in.FocalY} {
		if f != nil && (*f < 0 || *f > 1) {
			return Asset{}, errs.Invalid("invalid_focal_point", "Focal point coordinates must be between 0 and 1.")
		}
	}
	if len(in.Alt) > 512 {
		return Asset{}, errs.Invalid("alt_too_long", "Alt text can be at most 512 characters.")
	}
	if in.AltTranslations == nil {
		in.AltTranslations = map[string]string{}
	}
	tr, _ := json.Marshal(in.AltTranslations)
	var a mediadb.Asset
	err := s.inStore(ctx, func(tx db.TenantTx, q *mediadb.Queries) error {
		before, err := q.GetAsset(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAssetNotFound
		}
		if err != nil {
			return err
		}
		a, err = q.UpdateAssetMeta(ctx, mediadb.UpdateAssetMetaParams{ID: id, Alt: strings.TrimSpace(in.Alt), AltTranslations: tr,
			FocalX: in.FocalX, FocalY: in.FocalY, Version: in.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "This file was changed by someone else. Reload and try again.")
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "asset.updated", ResourceType: "asset", ResourceID: id.String(),
			Changes: audit.Diff(map[string]any{"alt": before.Alt, "focal_x": before.FocalX, "focal_y": before.FocalY},
				map[string]any{"alt": a.Alt, "focal_x": a.FocalX, "focal_y": a.FocalY})})
	})
	return s.view(a), err
}

type Reference struct {
	RefType string `json:"ref_type"`
	RefID   string `json:"ref_id"`
	Field   string `json:"field"`
}

func (s *Service) Usage(ctx context.Context, id uuid.UUID) ([]Reference, error) {
	if err := requireLibrary(ctx); err != nil {
		return nil, err
	}
	out := []Reference{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *mediadb.Queries) error {
		rows, err := q.ListAssetReferences(ctx, id)
		for _, r := range rows {
			out = append(out, Reference{RefType: r.RefType, RefID: r.RefID, Field: r.Field})
		}
		return err
	})
	return out, err
}

// Delete deletes a file for good: it stops counting towards the storage
// limit at once, and the purge job removes its stored copies and its row
// right after. Referenced files need force=true so merchants see what will
// break.
func (s *Service) Delete(ctx context.Context, id uuid.UUID, force bool) error {
	if err := requireLibrary(ctx); err != nil {
		return err
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *mediadb.Queries) error {
		refs, err := q.ListAssetReferences(ctx, id)
		if err != nil {
			return err
		}
		if len(refs) > 0 && !force {
			return errs.Conflict("asset_in_use", fmt.Sprintf("This file is used in %d place(s). Delete anyway with force=true.", len(refs)))
		}
		a, err := q.SoftDeleteAsset(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAssetNotFound
		}
		if err != nil {
			return err
		}
		// The space is free now, not after the nightly recount.
		if err := q.RecomputeUsage(ctx, tx.StoreID()); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "asset.deleted", ResourceType: "asset", ResourceID: id.String(),
			Metadata: map[string]any{"filename": a.Filename, "references": len(refs)}})
	})
	if err == nil && s.jobs != nil {
		// Best effort: the minutely purge catches anything this misses.
		if _, jerr := s.jobs.Insert(ctx, PurgeArgs{}, nil); jerr != nil {
			s.log.WarnContext(ctx, "media: queue purge", "error", jerr)
		}
	}
	return err
}

type StorageUsage struct {
	BytesUsed  int64 `json:"bytes_used"`
	QuotaBytes int64 `json:"quota_bytes"`
}

func (s *Service) StorageUsage(ctx context.Context) (StorageUsage, error) {
	if err := requireLibrary(ctx); err != nil {
		return StorageUsage{}, err
	}
	storeID, err := storeOf(ctx)
	if err != nil {
		return StorageUsage{}, err
	}
	var u StorageUsage
	if u.QuotaBytes, err = s.quota(ctx, storeID); err != nil {
		return u, errs.Internal(err)
	}
	err = s.inStore(ctx, func(_ db.TenantTx, q *mediadb.Queries) error {
		u.BytesUsed, err = q.GetUsage(ctx, storeID)
		return err
	})
	return u, err
}

// DownloadURL returns a 5-minute signed URL for a private file (digital goods,
// imports). Public files are linked directly.
func (s *Service) DownloadURL(ctx context.Context, id uuid.UUID) (string, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return "", err
	}
	if a.Public {
		return a.URL, nil
	}
	var key string
	err = s.inStore(ctx, func(_ db.TenantTx, q *mediadb.Queries) error {
		row, err := q.GetAsset(ctx, id)
		if err == nil && row.StorageKey != nil {
			key = *row.StorageKey
		}
		return err
	})
	if err != nil || key == "" {
		return "", ErrAssetNotFound
	}
	return s.store.PresignGet(ctx, false, key, a.Filename, 5*time.Minute)
}

// PrivateURL is a short-lived signed URL for a private file, read in the
// caller's store transaction. It checks no staff permission: the caller has
// already decided the buyer may have the file (digital downloads).
func (s *Service) PrivateURL(ctx context.Context, tx db.TenantTx, id uuid.UUID, ttl time.Duration) (string, error) {
	var key, filename string
	err := tx.QueryRow(ctx, `SELECT coalesce(storage_key, ''), filename FROM assets WHERE id = $1 AND deleted_at IS NULL AND status = 'ready'`, id).
		Scan(&key, &filename)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && key == "") {
		return "", ErrAssetNotFound
	}
	if err != nil {
		return "", err
	}
	return s.store.PresignGet(ctx, false, key, filename, ttl)
}

// Publish notifies admin clients (SSE, module 07) that an asset changed.
func Publish(ctx context.Context, rc redis.Cmdable, storeID uuid.UUID, typ string, assetID uuid.UUID) {
	_ = events.Publish(ctx, rc, storeID, typ, map[string]string{"id": assetID.String()})
}
