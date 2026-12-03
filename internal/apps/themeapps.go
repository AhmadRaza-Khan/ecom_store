package apps

// Installed apps on the storefront (specs-v2/43): the renderer asks for the
// store's app layer (render.AppSource) — the blocks and embeds of the app
// versions the store runs, and the embeds it switched on.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// versionTheme is an app version's theme extension, kept in memory (versions
// never change).
type versionTheme struct {
	blocks map[string][]byte // handle → Liquid
	embeds map[string]versionEmbed
}

type versionEmbed struct {
	src       []byte
	target    string
	defaultOn bool
}

type versionThemes struct {
	mu sync.Mutex
	m  map[uuid.UUID]*versionTheme
}

const maxCachedVersions = 500

func (s *Service) versionTheme(ctx context.Context, id uuid.UUID) (*versionTheme, error) {
	s.vthemes.mu.Lock()
	v, ok := s.vthemes.m[id]
	s.vthemes.mu.Unlock()
	if ok {
		return v, nil
	}
	v = &versionTheme{blocks: map[string][]byte{}, embeds: map[string]versionEmbed{}}
	rows, err := s.platform.Query(ctx, `SELECT path, content FROM app_version_files WHERE version_id = $1
		AND (path LIKE 'extensions/theme/blocks/%' OR path LIKE 'extensions/theme/embeds/%')`, id)
	if err != nil {
		return nil, err
	}
	srcs := map[string][]byte{}
	for rows.Next() {
		var p string
		var b []byte
		if err := rows.Scan(&p, &b); err != nil {
			rows.Close()
			return nil, err
		}
		srcs[p] = b
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	exts, err := s.extensions(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, e := range exts {
		switch e.Kind {
		case "theme_block":
			if b, ok := srcs["extensions/theme/blocks/"+e.Handle+".liquid"]; ok {
				v.blocks[e.Handle] = b
			}
		case "theme_embed":
			if b, ok := srcs["extensions/theme/embeds/"+e.Handle+".liquid"]; ok {
				on, _ := e.Config["default_on"].(bool)
				v.embeds[e.Handle] = versionEmbed{src: b, target: e.Target, defaultOn: on}
			}
		}
	}
	s.vthemes.mu.Lock()
	if s.vthemes.m == nil || len(s.vthemes.m) >= maxCachedVersions {
		s.vthemes.m = map[uuid.UUID]*versionTheme{}
	}
	s.vthemes.m[id] = v
	s.vthemes.mu.Unlock()
	return v, nil
}

// installedTheme is an installed app with a theme extension.
type installedTheme struct {
	appID     uuid.UUID
	partner   uuid.UUID
	versionID uuid.UUID
	handle    string
	name      string
}

// themeInstalls lists the store's installed apps that run a version (with
// the partner's handle; switched-off apps are left out).
func (s *Service) themeInstalls(ctx context.Context, tx db.TenantTx) ([]installedTheme, error) {
	rows, err := tx.Query(ctx, `SELECT id, partner_app_id, app_version_id, name FROM apps
		WHERE status = 'active' AND partner_app_id IS NOT NULL AND app_version_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	var out []installedTheme
	for rows.Next() {
		var a installedTheme
		if err := rows.Scan(&a.appID, &a.partner, &a.versionID, &a.name); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return nil, err
	}
	ids := make([]uuid.UUID, len(out))
	for i, a := range out {
		ids[i] = a.partner
	}
	// Versions Sooquna switched off run nothing (specs-v2/43, 31).
	versions := make([]uuid.UUID, len(out))
	for i, a := range out {
		versions[i] = a.versionID
	}
	var off []uuid.UUID
	if err := s.platform.QueryRow(ctx, `SELECT coalesce(array_agg(id), '{}') FROM app_versions WHERE id = ANY($1) AND disabled_at IS NOT NULL`, versions).
		Scan(&off); err != nil {
		return nil, err
	}
	prow, err := s.platform.Query(ctx, `SELECT id, handle FROM partner_apps WHERE id = ANY($1) AND disabled_at IS NULL`, ids)
	if err != nil {
		return nil, err
	}
	handles := map[uuid.UUID]string{}
	for prow.Next() {
		var id uuid.UUID
		var h string
		if err := prow.Scan(&id, &h); err != nil {
			prow.Close()
			return nil, err
		}
		handles[id] = h
	}
	prow.Close()
	if err := prow.Err(); err != nil {
		return nil, err
	}
	kept := out[:0]
	for _, a := range out {
		if h, ok := handles[a.partner]; ok && !slices.Contains(off, a.versionID) {
			a.handle = h
			kept = append(kept, a)
		}
	}
	slices.SortFunc(kept, func(a, b installedTheme) int { return strings.Compare(a.handle, b.handle) })
	return kept, nil
}

type embedRow struct {
	enabled  bool
	settings map[string]any
	updated  time.Time
}

func (s *Service) embedRows(ctx context.Context, tx db.TenantTx) (map[string]embedRow, error) {
	rows, err := tx.Query(ctx, `SELECT app_id, handle, enabled, settings, updated_at FROM store_app_embeds`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]embedRow{}
	for rows.Next() {
		var app uuid.UUID
		var h string
		var r embedRow
		var raw []byte
		if err := rows.Scan(&app, &h, &r.enabled, &raw, &r.updated); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &r.settings)
		out[app.String()+"/"+h] = r
	}
	return out, rows.Err()
}

// ThemeApps is the store's app layer (render.AppSource): nil without apps.
func (s *Service) ThemeApps(ctx context.Context, tx db.TenantTx) (*themepkg.AppLayer, error) {
	installs, err := s.themeInstalls(ctx, tx)
	if err != nil || len(installs) == 0 {
		return nil, err
	}
	rows, err := s.embedRows(ctx, tx)
	if err != nil {
		return nil, err
	}
	layer := &themepkg.AppLayer{Files: map[string][]byte{}, Assets: map[string]string{}}
	var key strings.Builder
	for _, a := range installs {
		v, err := s.versionTheme(ctx, a.versionID)
		if err != nil {
			return nil, err
		}
		if len(v.blocks) == 0 && len(v.embeds) == 0 {
			continue
		}
		fmt.Fprintf(&key, "%s@%s;", a.handle, a.versionID)
		layer.Assets[a.handle] = "/cdn/apps/" + a.versionID.String() + "/assets/"
		for h, src := range v.blocks {
			layer.Files[themepkg.AppBlockPath(a.handle, h)] = src
		}
		handles := make([]string, 0, len(v.embeds))
		for h := range v.embeds {
			handles = append(handles, h)
		}
		slices.Sort(handles)
		for _, h := range handles {
			e := v.embeds[h]
			layer.Files[themepkg.EmbedPath(a.handle, h)] = e.src
			on, settings := e.defaultOn, map[string]any(nil)
			if r, ok := rows[a.appID.String()+"/"+h]; ok {
				on, settings = r.enabled, r.settings
				fmt.Fprintf(&key, "%s:%t:%d;", h, r.enabled, r.updated.UnixMicro())
			}
			if on {
				layer.Embeds = append(layer.Embeds, themepkg.AppEmbed{App: a.handle, Handle: h, Target: e.target, Settings: settings})
			}
		}
	}
	if len(layer.Files) == 0 {
		return nil, nil
	}
	layer.Key = key.String()
	return layer, nil
}

// AppAsset serves a file of an app version (render.AppSource).
func (s *Service) AppAsset(ctx context.Context, versionID uuid.UUID, file string) ([]byte, string, error) {
	var b []byte
	var sha string
	err := s.platform.QueryRow(ctx, `SELECT f.content, f.sha256 FROM app_version_files f JOIN app_versions v ON v.id = f.version_id
		JOIN partner_apps p ON p.id = v.partner_app_id WHERE f.version_id = $1 AND f.path = $2 AND p.disabled_at IS NULL AND v.disabled_at IS NULL`, versionID, file).Scan(&b, &sha)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", errVersionNotFound
	}
	return b, sha, err
}

// bumpStorefront refreshes the store's cached pages (apps changed).
func (s *Service) bumpStorefront(ctx context.Context, storeID uuid.UUID) {
	if s.rc == nil {
		return
	}
	if err := cache.ForStore(storeID).BumpEpoch(ctx, s.rc); err != nil {
		s.log.WarnContext(ctx, "apps: page cache", "store_id", storeID, "error", err)
	}
}
