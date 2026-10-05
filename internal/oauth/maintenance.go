package oauth

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/ecom-platform/ecom/internal/oauth/oauthdb"
)

// CleanupArgs deletes expired codes, tokens, PKCE/OIDC/PAR sessions and JTIs.
type CleanupArgs struct{}

func (CleanupArgs) Kind() string { return "oauth.cleanup" }

type CleanupWorker struct {
	river.WorkerDefaults[CleanupArgs]
	Pool *pgxpool.Pool // ecom_platform
}

func (w *CleanupWorker) Work(ctx context.Context, _ *river.Job[CleanupArgs]) error {
	return oauthdb.New(w.Pool).DeleteExpiredOAuthRows(ctx)
}

func CleanupJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return CleanupArgs{}, nil }, nil)
}
