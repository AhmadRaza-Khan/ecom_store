// Package ai is the AI Builder (sooquna-specs/suqoona-ai-builder-brief.txt):
// merchants ask in plain language and an agent on the Claude API does the
// work through tools that call the platform's existing services. Every
// change lands in a changeset (theme changes in the editor's draft, content
// changes held aside) that the merchant previews, applies and can undo.
// See AI_NOTES.md for how it fits the platform.
package ai

import (
	"context"
	"log/slog"
	"net/http"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/ai/aiconfig"
	"github.com/sooquna/sooquna/internal/ai/llm"
	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/controls"
	"github.com/sooquna/sooquna/internal/localize"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
)

// Deps are the platform services the AI works through.
type Deps struct {
	Tenant   *db.TenantDB
	Cache    redis.Cmdable
	Jobs     *jobs.Client
	Model    llm.Client // nil: AI is off (no API key)
	Config   *aiconfig.Config
	Themes   *theme.Service
	Catalog  *catalog.Service
	Content  *content.Service
	Localize *localize.Service
	Billing  *billing.Service
	// StorefrontURL is a store's storefront base URL (preview links).
	StorefrontURL func(handle string) string
	// Worker side: acting as the merchant in background jobs, and the
	// cross-store retention purge (sooquna_platform pool).
	Stores   *tenancy.Resolver
	Authz    *authz.Service
	Platform *pgxpool.Pool
	Log      *slog.Logger
	// specs-v2/54: the ops console's per-store switch (feature flag "ai_off"),
	// and what the assistant and image tools read.
	Controls  *controls.Service
	Media     *media.Service
	Analytics *analytics.Service
	// ImageTools is the background-removal service's address ("" = off).
	ImageTools string
}

type Service struct {
	Deps
	limiter     *ratelimit.Limiter
	imageClient *http.Client // tests: the removal service's client
	smartSearch func() bool  // the platform has a search embedder
	running     sync.Map     // job id -> context.CancelFunc (jobs this process runs)
}

func NewService(d Deps) *Service {
	if d.Config == nil {
		d.Config = aiconfig.Default()
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	return &Service{Deps: d, limiter: ratelimit.New(d.Cache)}
}

// Enabled: an API key is configured and the kill switches are off for the store.
func (s *Service) Enabled(ctx context.Context) bool {
	if s.Model == nil || !s.Config.StoreEnabled(current(ctx).Handle) {
		return false
	}
	// Turned off for this store from the ops console (abuse, a complaint).
	sc := current(ctx)
	return s.Controls == nil || !s.Controls.Enabled(ctx, "ai_off", controls.Target{StoreID: sc.ID, Country: sc.Country, Status: sc.Status})
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.Tenant.WithStore(ctx, current(ctx).ID, fn)
}

// Register adds the AI workers (batch results, retention) to the worker.
func (s *Service) Register(w *river.Workers) {
	river.AddWorker(w, &batchWorker{s: s})
	river.AddWorker(w, &retentionWorker{s: s})
	river.AddWorker(w, &imageEditWorker{s: s})
}

// SetImageTools points the image tools at a removal service (tests).
func (s *Service) SetImageTools(url string, c *http.Client) { s.ImageTools, s.imageClient = url, c }

// SetSmartSearchAvailable tells the AI settings whether smart search can be offered.
func (s *Service) SetSmartSearchAvailable(fn func() bool) { s.smartSearch = fn }
