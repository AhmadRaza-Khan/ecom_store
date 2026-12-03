// Package analytics is specs 26: a first-party collector for storefront
// behaviour (sessions, page and product views, carts, checkouts, searches,
// web vitals), exact order facts built from the order tables, daily
// rollups, the report library and dashboard on top of a small query layer,
// live view, the cookie banner, and customer-event integrations (GA4,
// Google Ads, Meta, TikTok, Snapchat pixels plus their server-side APIs,
// and sandboxed custom pixels).
package analytics

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var ErrNotFound = errs.NotFound("not_found", "Not found.")

type Config struct {
	ClientIPSource httpx.ClientIPSource
	AdminURL       string
	// StorefrontURL is a store's public URL (links in report emails).
	StorefrontURL func(handle string) string
}

type Service struct {
	cfg      Config
	tdb      *db.TenantDB
	platform *pgxpool.Pool
	rc       redis.Cmdable
	jobs     *jobs.Client
	keyring  crypto.Keyring
	stores   *tenancy.Resolver
	batch    *batcher
	log      *slog.Logger
	// conversions sends server-side events (tests point it elsewhere).
	conversionBase map[string]string
	// appPixels lists the store's app pixels (apps, specs-v2/43).
	appPixels func(ctx context.Context, tx db.TenantTx) ([]AppPixel, error)
}

func NewService(cfg Config, tdb *db.TenantDB, platform *pgxpool.Pool, rc redis.Cmdable, jc *jobs.Client, kr crypto.Keyring,
	stores *tenancy.Resolver, log *slog.Logger) *Service {
	s := &Service{cfg: cfg, tdb: tdb, platform: platform, rc: rc, jobs: jc, keyring: kr, stores: stores, log: log, conversionBase: map[string]string{}}
	s.batch = newBatcher(s)
	return s
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

func (s *Service) forStore(ctx context.Context, storeID uuid.UUID) (context.Context, error) {
	if sc, ok := tenancy.FromContext(ctx); ok && sc.ID == storeID {
		return ctx, nil
	}
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, err
	}
	return tenancy.NewContext(ctx, sc), nil
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+field, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// location is the store's time zone (days, "today").
func location(tz string) *time.Location {
	if tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			return l
		}
	}
	return time.UTC
}

// ---------- settings ----------

type Settings struct {
	ConsentBanner string `json:"consent_banner"` // never | regions | always
	RetentionDays int    `json:"retention_days"`
	Version       int    `json:"version"`
}

func loadSettings(ctx context.Context, tx db.TenantTx) (Settings, error) {
	st := Settings{ConsentBanner: "regions", RetentionDays: 395}
	err := tx.QueryRow(ctx, `SELECT consent_banner, retention_days, version FROM analytics_settings`).Scan(&st.ConsentBanner, &st.RetentionDays, &st.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	return st, err
}

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	if err := authz.Require(ctx, authz.AnalyticsView); err != nil {
		return Settings{}, err
	}
	var out Settings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = loadSettings(ctx, tx)
		return err
	})
	return out, err
}

func (s *Service) UpdateSettings(ctx context.Context, in Settings) (Settings, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return Settings{}, err
	}
	if in.ConsentBanner != "never" && in.ConsentBanner != "regions" && in.ConsentBanner != "always" {
		return Settings{}, fieldErr("consent_banner", "invalid", "Choose never, regions or always.")
	}
	if in.RetentionDays < 30 || in.RetentionDays > 760 {
		return Settings{}, fieldErr("retention_days", "invalid", "Keep events between 30 and 760 days.")
	}
	var out Settings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		before, err := loadSettings(ctx, tx)
		if err != nil {
			return err
		}
		if before.Version != in.Version {
			return errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO analytics_settings (store_id, consent_banner, retention_days) VALUES ($1, $2, $3)
			ON CONFLICT (store_id) DO UPDATE SET consent_banner = $2, retention_days = $3, version = analytics_settings.version + 1`,
			tx.StoreID(), in.ConsentBanner, in.RetentionDays); err != nil {
			return err
		}
		if out, err = loadSettings(ctx, tx); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "analytics_settings.updated", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"consent_banner": in.ConsentBanner, "retention_days": in.RetentionDays}})
	})
	return out, err
}
