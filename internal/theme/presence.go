package theme

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/events"
)

// Presence (specs 19 §4): who else has a theme open in the code editor and
// which file. Editors send a heartbeat; changes reach the others through
// the store event stream (theme.presence), so the editor shows them live.

const (
	presenceTTL   = 45 * time.Second // an editor that stops beating drops out
	presenceEvent = "theme.presence"
)

type Editor struct {
	UserID string    `json:"user_id"`
	Name   string    `json:"name"`
	File   string    `json:"file"`
	At     time.Time `json:"at"`
}

func presenceKey(store, themeID uuid.UUID) string {
	return cache.ForStore(store).Key("theme", "presence", themeID.String())
}

// publish sends a store event to open admin sessions (best effort).
func (s *Service) publish(ctx context.Context, store uuid.UUID, typ string, data any) {
	if err := events.Publish(ctx, s.rc, store, typ, data); err != nil {
		s.log.WarnContext(ctx, "theme: publish event", "type", typ, "error", err)
	}
}

// Heartbeat records that the caller has the theme open at file (or left,
// when leaving), and returns everyone else who has it open.
func (s *Service) Heartbeat(ctx context.Context, id uuid.UUID, file string, leaving bool) ([]Editor, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	if err := s.inStore(ctx, func(tx db.TenantTx) error { _, err := getTheme(ctx, tx, id, false); return err }); err != nil {
		return nil, err
	}
	store := current(ctx).ID
	actor := audit.ActorFrom(ctx)
	me := actor.ID
	key := presenceKey(store, id)
	all, err := s.rc.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	var prev *Editor
	if raw, ok := all[me]; ok {
		var e Editor
		if json.Unmarshal([]byte(raw), &e) == nil {
			prev = &e
		}
	}
	if leaving {
		if err := s.rc.HDel(ctx, key, me).Err(); err != nil {
			return nil, err
		}
	} else {
		raw, _ := json.Marshal(Editor{UserID: me, Name: actor.Name, File: file, At: time.Now().UTC()})
		pipe := s.rc.TxPipeline()
		pipe.HSet(ctx, key, me, raw)
		pipe.Expire(ctx, key, presenceTTL)
		if _, err := pipe.Exec(ctx); err != nil {
			return nil, err
		}
	}
	out := []Editor{}
	cutoff := time.Now().Add(-presenceTTL)
	for uid, raw := range all {
		if uid == me {
			continue
		}
		var e Editor
		if json.Unmarshal([]byte(raw), &e) != nil {
			continue
		}
		if e.At.Before(cutoff) {
			_ = s.rc.HDel(ctx, key, uid).Err()
			continue
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Editor) int { return strings.Compare(a.Name, b.Name) })
	// Tell the others only when something they see changed.
	if leaving || prev == nil || prev.File != file {
		s.publish(ctx, store, presenceEvent, map[string]any{"theme_id": id})
	}
	return out, nil
}
