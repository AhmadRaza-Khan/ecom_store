package themestore

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
)

// InstallArgs adds a bought theme to the store (unpublished), unless the
// store already has a copy.
type InstallArgs struct {
	StoreID uuid.UUID `json:"store_id"`
	Key     string    `json:"key"`
}

func (InstallArgs) Kind() string { return "themestore.install" }
func (InstallArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 5, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

type InstallWorker struct {
	river.WorkerDefaults[InstallArgs]
	Store *Service
}

const actorName = "Theme store"

func (w *InstallWorker) Work(ctx context.Context, job *river.Job[InstallArgs]) error {
	return w.Store.install(ctx, job.Args.StoreID, job.Args.Key)
}

func (s *Service) install(ctx context.Context, storeID uuid.UUID, key string) error {
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return err
	}
	ctx = tenancy.NewContext(ctx, sc)
	ctx = authz.WithEffective(ctx, authz.Effective{StoreID: storeID, Kind: "system", ActorName: actorName,
		Permissions: []authz.Permission{authz.ThemesView, authz.ThemesPublish}})
	ctx = audit.WithActor(ctx, audit.Actor{Type: "system", ID: "theme-store", Name: actorName})
	var has bool
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM themes WHERE library_key = $1)`, key).Scan(&has)
	}); err != nil || has {
		return err
	}
	_, err = s.themes.AddFromLibrary(ctx, key)
	if errors.Is(err, theme.ErrTooMany) {
		// The store is at its theme limit: it adds the theme itself after
		// removing one (the license is there).
		s.log.InfoContext(ctx, "themestore: bought theme not added, store at its theme limit", slog.String("store_id", storeID.String()))
		return nil
	}
	return err
}
