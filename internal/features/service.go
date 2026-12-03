package features

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/storeapps"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var (
	ErrNotFound    = errs.NotFound("feature_not_found", "This feature doesn't exist.")
	ErrUnavailable = errs.Forbidden("feature_unavailable", "Your plan doesn't include this feature. Upgrade to turn it on.")
	ErrLocked      = errs.Forbidden("feature_locked", "This feature was turned off for your store by Sooquna support.")
	ErrConflict    = errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
	ErrBuiltIn     = errs.Conflict("feature_built_in", "This feature is built in: it can be switched off but not uninstalled.")
)

// Plans reports plan features (billing).
type Plans interface {
	Has(ctx context.Context, storeID uuid.UUID, feature string) (bool, error)
}

type Service struct {
	tdb    *db.TenantDB
	rc     redis.Cmdable
	plans  Plans
	events outbox.Emitter
	log    *slog.Logger
}

func NewService(tdb *db.TenantDB, rc redis.Cmdable, jc *jobs.Client, plans Plans, log *slog.Logger) *Service {
	return &Service{tdb: tdb, rc: rc, plans: plans, events: outbox.Emitter{Jobs: jc}, log: log}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

// State is a capability as one store has it.
type State struct {
	Capability
	// Enabled is the effective switch: installed, on, allowed by the plan,
	// not locked.
	Enabled bool `json:"enabled"`
	// Installed: built in, or an app the store has (specs-v2/43).
	Installed    bool           `json:"installed"`
	On           bool           `json:"on"` // the merchant's switch
	Available    bool           `json:"available"`
	Locked       bool           `json:"locked"`
	LockedReason string         `json:"locked_reason,omitempty"`
	Settings     map[string]any `json:"settings"`
	EnabledAt    *time.Time     `json:"enabled_at"`
	UpdatedBy    string         `json:"updated_by,omitempty"`
	Version      int            `json:"version"`
}

type row struct {
	enabled, locked bool
	reason, by      string
	settings        map[string]any
	enabledAt       *time.Time
	version         int
}

func loadRows(ctx context.Context, tx db.TenantTx) (map[string]row, error) {
	rows, err := tx.Query(ctx, `SELECT key, enabled, locked, locked_reason, updated_by, settings, enabled_at, version FROM store_features`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]row{}
	for rows.Next() {
		var k string
		var r row
		var raw []byte
		if err := rows.Scan(&k, &r.enabled, &r.locked, &r.reason, &r.by, &raw, &r.enabledAt, &r.version); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &r.settings)
		out[k] = r
	}
	return out, rows.Err()
}

func (s *Service) available(ctx context.Context, storeID uuid.UUID, c Capability) bool {
	if c.PlanFeature == "" || s.plans == nil {
		return true
	}
	ok, err := s.plans.Has(ctx, storeID, c.PlanFeature)
	if err != nil {
		s.log.WarnContext(ctx, "plan lookup failed", "error", err)
		return false
	}
	return ok
}

func (s *Service) states(ctx context.Context, tx db.TenantTx) ([]State, error) {
	rows, err := loadRows(ctx, tx)
	if err != nil {
		return nil, err
	}
	apps, err := storeapps.Explicit(ctx, tx)
	if err != nil {
		return nil, err
	}
	out := make([]State, 0, len(Registry))
	for _, c := range Registry {
		st := State{Capability: c, On: c.DefaultEnabled, Available: s.available(ctx, tx.StoreID(), c), Version: 0}
		// Lists are never null in the API (the admin reads .length).
		if st.Fields == nil {
			st.Fields = []Field{}
		}
		if st.Requires == nil {
			st.Requires = []string{}
		}
		r, ok := rows[c.Key]
		if ok {
			st.On, st.Locked, st.LockedReason, st.UpdatedBy, st.EnabledAt, st.Version = r.enabled, r.locked, r.reason, r.by, r.enabledAt, r.version
		}
		st.Settings, _ = c.Normalize(r.settings, nil)
		st.Installed = installed(c, apps)
		st.Enabled = st.Installed && st.On && st.Available && !st.Locked
		out = append(out, st)
	}
	// A capability that needs another one is off while that one is.
	byKey := map[string]bool{}
	for _, st := range out {
		byKey[st.Key] = st.Enabled
	}
	for i := range out {
		for _, req := range out[i].Requires {
			if !byKey[req] {
				out[i].Enabled = false
			}
		}
	}
	return out, nil
}

func installed(c Capability, apps map[string]bool) bool {
	if c.BuiltIn {
		return true
	}
	if on, ok := apps[c.Key]; ok {
		return on
	}
	return c.DefaultEnabled
}

// List is every capability with this store's state (admin).
func (s *Service) List(ctx context.Context) ([]State, error) {
	var out []State
	err := s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		var err error
		out, err = s.states(ctx, tx)
		return err
	})
	return out, err
}

// Get is one capability's state.
func (s *Service) Get(ctx context.Context, key string) (State, error) {
	all, err := s.List(ctx)
	if err != nil {
		return State{}, err
	}
	for _, st := range all {
		if st.Key == key {
			return st, nil
		}
	}
	return State{}, ErrNotFound
}

// Set is the effective on/off per capability, with options; other modules
// and the storefront read it inside their store transaction.
type Set struct {
	on       map[string]bool
	settings map[string]map[string]any
}

// On reports whether a capability is on for the store.
func (s Set) On(key string) bool { return s.on[key] }

// Keys lists the capabilities that are on.
func (s Set) Keys() map[string]bool { return s.on }

func (s Set) value(key, field string) any {
	if m := s.settings[key]; m != nil {
		return m[field]
	}
	if c, ok := Lookup(key); ok {
		if f, ok := c.field(field); ok {
			return f.Default
		}
	}
	return nil
}

func (s Set) Int(key, field string) int64 {
	n, _ := s.value(key, field).(int64)
	return n
}

func (s Set) Bool(key, field string) bool {
	b, _ := s.value(key, field).(bool)
	return b
}

func (s Set) String(key, field string) string {
	v, _ := s.value(key, field).(string)
	return v
}

func (s Set) List(key, field string) []string {
	v, _ := s.value(key, field).([]string)
	return v
}

// Enabled loads the store's set in tx (cheap: one small table, the plan
// is cached).
func (s *Service) Enabled(ctx context.Context, tx db.TenantTx) (Set, error) {
	states, err := s.states(ctx, tx)
	if err != nil {
		return Set{}, err
	}
	out := Set{on: make(map[string]bool, len(states)), settings: make(map[string]map[string]any, len(states))}
	for _, st := range states {
		out.on[st.Key] = st.Enabled
		out.settings[st.Key] = st.Settings
	}
	return out, nil
}

// EnabledFor is Enabled in its own transaction.
func (s *Service) EnabledFor(ctx context.Context, storeID uuid.UUID) (Set, error) {
	var out Set
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		out, err = s.Enabled(ctx, tx)
		return err
	})
	return out, err
}

// UpdateInput changes the switch and/or options. Version 0 is fine for a
// capability never changed before.
type UpdateInput struct {
	Enabled  *bool          `json:"enabled"`
	Settings map[string]any `json:"settings"`
	Version  int            `json:"version"`
}

func fieldErr(field, msg string) error {
	return errs.Invalid("invalid_settings", msg, errs.FieldError{Field: field, Code: "invalid", Message: msg})
}

// Update switches a capability and/or saves its options. Switching on an
// app that isn't installed installs it (so API clients keep working).
func (s *Service) Update(ctx context.Context, key string, in UpdateInput) (State, error) {
	return s.update(ctx, key, in, nil)
}

// Install adds an app to the store and switches it on (specs-v2/43).
func (s *Service) Install(ctx context.Context, key string) (State, error) {
	on := true
	return s.update(ctx, key, UpdateInput{Enabled: &on, Version: -1}, &on)
}

// Uninstall switches an app off and removes it from the store's Apps. Its
// options and data stay: installing it again brings them back.
func (s *Service) Uninstall(ctx context.Context, key string) (State, error) {
	off := false
	return s.update(ctx, key, UpdateInput{Enabled: &off, Version: -1}, &off)
}

// update: install is nil for a plain switch; Version -1 skips the check.
func (s *Service) update(ctx context.Context, key string, in UpdateInput, install *bool) (State, error) {
	c, ok := Lookup(key)
	if !ok {
		return State{}, ErrNotFound
	}
	if install != nil && c.BuiltIn {
		return State{}, ErrBuiltIn
	}
	sc := current(ctx)
	var out State
	err := s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('store_features:' || $1::text, 0))`, sc.ID); err != nil {
			return err
		}
		states, err := s.states(ctx, tx)
		if err != nil {
			return err
		}
		var before State
		for _, st := range states {
			if st.Key == key {
				before = st
			}
		}
		if in.Version >= 0 && before.Version != in.Version {
			return ErrConflict
		}
		on := before.On
		if in.Enabled != nil {
			on = *in.Enabled
		}
		if on && !before.On {
			switch {
			case before.Locked:
				return ErrLocked
			case !before.Available:
				return ErrUnavailable
			}
			for _, req := range c.Requires {
				for _, st := range states {
					if st.Key == req && !st.Enabled {
						return errs.Conflict("feature_requires", "Turn on "+req+" first.")
					}
				}
			}
		}
		if on && !c.BuiltIn && (install != nil || !before.Installed) {
			if err := storeapps.Ensure(ctx, tx, key, c.DefaultEnabled); err != nil {
				return err
			}
		}
		if !on && before.On {
			for _, st := range states {
				if st.Enabled && st.Key != key {
					for _, req := range st.Requires {
						if req == key {
							return errs.Conflict("feature_required", "Turn off "+st.Key+" first: it needs this feature.")
						}
					}
				}
			}
		}
		settings, err := c.Normalize(before.Settings, in.Settings)
		if err != nil {
			return fieldErr("settings", err.Error())
		}
		raw, _ := json.Marshal(settings)
		by := actor(ctx)
		if _, err := tx.Exec(ctx, `INSERT INTO store_features (store_id, key, enabled, settings, updated_by, enabled_at)
			VALUES ($1, $2, $3, $4, $5, CASE WHEN $3 THEN now() END)
			ON CONFLICT (store_id, key) DO UPDATE SET enabled = $3, settings = $4, updated_by = $5,
			  enabled_at = CASE WHEN $3 AND NOT store_features.enabled THEN now() WHEN $3 THEN store_features.enabled_at END,
			  version = store_features.version + 1`, sc.ID, key, on, raw, by); err != nil {
			return err
		}
		if states, err = s.states(ctx, tx); err != nil {
			return err
		}
		for _, st := range states {
			if st.Key == key {
				out = st
			}
		}
		if install != nil && !*install {
			changed, err := storeapps.Mark(ctx, tx, key, false, c.DefaultEnabled)
			if err != nil {
				return err
			}
			if changed {
				if err := audit.Write(ctx, tx, audit.Entry{Action: "app.uninstalled", ResourceType: "app", ResourceID: key}); err != nil {
					return err
				}
			}
			if states, err = s.states(ctx, tx); err != nil {
				return err
			}
			for _, st := range states {
				if st.Key == key {
					out = st
				}
			}
		}
		action := "store_feature.updated"
		if on != before.On {
			action = map[bool]string{true: "store_feature.enabled", false: "store_feature.disabled"}[on]
		}
		if err := s.events.Emit(ctx, tx, action, outbox.Resource{Type: "store_feature", ID: key}, map[string]any{"key": key, "enabled": out.Enabled}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "store_feature", ResourceID: key,
			Metadata: map[string]any{"enabled": on, "settings": settings}})
	})
	if err == nil {
		s.purge(ctx, sc.ID)
	}
	return out, err
}

// Lock switches a capability off for a store and stops the merchant from
// turning it back on (platform staff, module 31). An empty reason unlocks.
func (s *Service) Lock(ctx context.Context, storeID uuid.UUID, key string, locked bool, reason string) error {
	if _, ok := Lookup(key); !ok {
		return ErrNotFound
	}
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		c, _ := Lookup(key)
		if _, err := tx.Exec(ctx, `INSERT INTO store_features (store_id, key, enabled, locked, locked_reason, updated_by)
			VALUES ($1, $2, $3, $4, $5, 'platform')
			ON CONFLICT (store_id, key) DO UPDATE SET locked = $4, locked_reason = $5, version = store_features.version + 1`,
			storeID, key, c.DefaultEnabled, locked, reason); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "store_feature.updated", outbox.Resource{Type: "store_feature", ID: key}, map[string]any{"key": key, "locked": locked})
	})
	if err == nil {
		s.purge(ctx, storeID)
	}
	return err
}

// purge drops the store's cached pages now (the event does it again on the
// worker, for other nodes).
func (s *Service) purge(ctx context.Context, storeID uuid.UUID) {
	if s.rc != nil {
		if err := cache.ForStore(storeID).BumpEpoch(ctx, s.rc); err != nil && !errors.Is(err, redis.Nil) {
			s.log.WarnContext(ctx, "page cache purge failed", "error", err)
		}
	}
}

func actor(ctx context.Context) string {
	a := audit.ActorFrom(ctx)
	if a.Name != "" {
		return a.Name
	}
	return a.ID
}
