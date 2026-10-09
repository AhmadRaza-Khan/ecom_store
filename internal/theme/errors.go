package theme

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// RenderError is one Liquid error the storefront hit while rendering a
// theme (specs 17 §4: the live site renders the section empty; the merchant
// sees the error here).
type RenderError struct {
	Path    string    `json:"path"`
	Message string    `json:"message"`
	URL     string    `json:"url"`
	At      time.Time `json:"at"`
}

// ErrorsKey is the Valkey hash the storefront writes (one field per file +
// message, kept 7 days).
func ErrorsKey(store, themeID uuid.UUID) string {
	return cache.ForStore(store).Key("theme_errors", themeID.String())
}

// Errors returns a theme's recent render errors, newest first.
func (s *Service) Errors(ctx context.Context, id uuid.UUID) ([]RenderError, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	if err := s.inStore(ctx, func(tx db.TenantTx) error { _, err := getTheme(ctx, tx, id, false); return err }); err != nil {
		return nil, err
	}
	m, err := s.rc.HGetAll(ctx, ErrorsKey(current(ctx).ID, id)).Result()
	if err != nil {
		return nil, err
	}
	out := make([]RenderError, 0, len(m))
	for _, raw := range m {
		var e RenderError
		if json.Unmarshal([]byte(raw), &e) == nil {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out, nil
}

// ClearErrors forgets a theme's errors (after a fix).
func (s *Service) ClearErrors(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
		return err
	}
	return s.rc.Del(ctx, ErrorsKey(current(ctx).ID, id)).Err()
}
