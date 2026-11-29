package launchpad

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Preview: the storefront as it will be at the event's start. A staff
// member's preview link (like a theme preview, 20 §4) makes the renderer
// apply the event's changes in a savepoint of its own transaction, render,
// and roll back. What the preview shows is exactly what the start will do,
// and nothing is ever changed for anyone else.

const previewTTL = time.Hour

type Preview struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// CreatePreview issues a preview link for an event that hasn't started.
func (s *Service) CreatePreview(ctx context.Context, id uuid.UUID, storefrontURL string) (Preview, error) {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return Preview{}, err
	}
	e, err := s.Event(ctx, id)
	if err != nil {
		return Preview{}, err
	}
	if e.Status == "live" || e.Status == "completed" || e.Status == "cancelled" {
		return Preview{}, errs.Conflict("launch_event_started", "This event has already started: view your store instead.")
	}
	if s.rc == nil {
		return Preview{}, errs.Unavailable("preview_unavailable", "Previews aren't available right now.", nil)
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return Preview{}, err
	}
	token := hex.EncodeToString(b)
	if err := s.rc.Set(ctx, cache.ForStore(current(ctx).ID).Key("launch_preview", token), id.String(), previewTTL).Err(); err != nil {
		return Preview{}, err
	}
	return Preview{URL: strings.TrimRight(storefrontURL, "/") + "/?preview_launch=" + token, ExpiresAt: s.now().Add(previewTTL)}, nil
}

// ResolveLaunchPreview returns the event a preview token shows.
func (s *Service) ResolveLaunchPreview(ctx context.Context, storeID uuid.UUID, token string) (uuid.UUID, bool) {
	if len(token) != 48 || s.rc == nil {
		return uuid.Nil, false
	}
	v, err := s.rc.Get(ctx, cache.ForStore(storeID).Key("launch_preview", token)).Result()
	if err != nil {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(v)
	return id, err == nil
}

// ApplyLaunchPreview applies the event's pending changes in tx; the caller
// rolls them back after rendering. A change that can't be applied is left
// out (the pre-flight check reports it).
func (s *Service) ApplyLaunchPreview(ctx context.Context, tx db.TenantTx, id uuid.UUID) (string, error) {
	e, err := loadEvent(ctx, tx, id, false)
	if err != nil {
		return "", err
	}
	if e.Status == "live" || e.Status == "completed" {
		return e.Name, nil
	}
	return e.Name, s.dryRunKeep(ctx, tx, e)
}

// dryRunKeep applies each pending change in its own savepoint, keeping the
// ones that work (the caller's savepoint undoes them all).
func (s *Service) dryRunKeep(ctx context.Context, tx db.TenantTx, e Event) error {
	for _, a := range e.Actions {
		if a.StartStatus == "done" || a.StartStatus == "skipped" {
			continue
		}
		sp, err := tx.PgxTx().Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := s.apply(ctx, tx, actionRow{ID: a.ID, Kind: a.Kind, Params: a.Params}); err != nil {
			if err := sp.Rollback(ctx); err != nil {
				return err
			}
			continue
		}
		if err := sp.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}
