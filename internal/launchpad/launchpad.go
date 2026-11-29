// Package launchpad runs timed sale events and scheduled theme publishing
// (specs-v2/57). An event lists changes (switch the theme, change prices,
// publish or hide products and collections, turn discounts on or off,
// swap a menu, open or close the store's password page). At its start one
// job applies them all in one transaction, in order, each keeping a
// snapshot of what it replaced; at its end they're put back from the
// snapshots, in reverse order. Nothing is half-applied: a step that fails
// rolls the whole start back, the staff are alerted, and they retry or
// skip that step.
package launchpad

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
)

var (
	ErrNotFound      = errs.NotFound("launch_event_not_found", "Launch event not found.")
	ErrLocked        = errs.Conflict("launch_event_locked", "This event is running. Its changes can't be edited now.")
	ErrStale         = errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
	ErrScheduleFound = errs.NotFound("theme_schedule_not_found", "Scheduled publish not found.")
)

// MaxActions and MaxPriceChanges bound one event.
const (
	MaxActions      = 50
	MaxPriceChanges = 10000
)

type Service struct {
	tdb     *db.TenantDB
	pool    *pgxpool.Pool // sooquna_platform: the sweep across stores
	rc      redis.Cmdable
	catalog *catalog.Service
	themes  *theme.Service
	notify  *notify.Service
	events  outbox.Emitter
	stores  *tenancy.Resolver
	log     *slog.Logger
	now     func() time.Time
	// storefront is a store's public URL, for warming its cache after a
	// start or an end (nil: no warm-up).
	storefront func(handle string) string
	fetch      func(ctx context.Context, url string) error
}

func NewService(tdb *db.TenantDB, pool *pgxpool.Pool, rc redis.Cmdable, cat *catalog.Service, th *theme.Service, n *notify.Service,
	events outbox.Emitter, stores *tenancy.Resolver, log *slog.Logger) *Service {
	return &Service{tdb: tdb, pool: pool, rc: rc, catalog: cat, themes: th, notify: n, events: events, stores: stores, log: log, now: time.Now}
}

// SetStorefront turns on the cache warm-up: the top pages are fetched from
// the store's public URL right after an event starts or ends.
func (s *Service) SetStorefront(url func(handle string) string, fetch func(ctx context.Context, url string) error) {
	s.storefront, s.fetch = url, fetch
}

// SetClock is for tests.
func (s *Service) SetClock(now func() time.Time) { s.now = now }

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
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// ---------- events ----------

type Event struct {
	ID          uuid.UUID  `json:"id"`
	Name        string     `json:"name"`
	StartsAt    time.Time  `json:"starts_at"`
	EndsAt      *time.Time `json:"ends_at"`
	Status      string     `json:"status"`
	FailedPhase *string    `json:"failed_phase"`
	Error       *string    `json:"error"`
	StartedAt   *time.Time `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at"`
	Preflight   Preflight  `json:"preflight"`
	Actions     []Action   `json:"actions"`
	// Refs names what the changes point at (product, variant, collection,
	// discount, menu and theme ids), for display.
	Refs      map[string]string `json:"refs"`
	CreatedBy string            `json:"created_by"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
	Version   int32             `json:"version"`
}

type Action struct {
	ID          uuid.UUID       `json:"id"`
	Position    int             `json:"position"`
	Kind        string          `json:"kind"`
	Params      json.RawMessage `json:"params"`
	StartStatus string          `json:"start_status"`
	EndStatus   string          `json:"end_status"`
	Error       *string         `json:"error"`
	// Count: how many things it changes (variants, products, discounts…).
	Count int `json:"count"`
}

// Preflight is the last check of an event: errors keep it from starting.
type Preflight struct {
	CheckedAt *time.Time `json:"checked_at"`
	Errors    []Issue    `json:"errors"`
	Warnings  []Issue    `json:"warnings"`
}

type Issue struct {
	Code     string     `json:"code"`
	Message  string     `json:"message"`
	ActionID *uuid.UUID `json:"action_id,omitempty"`
	EventID  *uuid.UUID `json:"event_id,omitempty"` // a conflicting event
}

type ActionInput struct {
	Kind   string          `json:"kind"`
	Params json.RawMessage `json:"params"`
}

type EventInput struct {
	Name     string        `json:"name"`
	StartsAt time.Time     `json:"starts_at"`
	EndsAt   *time.Time    `json:"ends_at"`
	Actions  []ActionInput `json:"actions"`
	Version  int32         `json:"version"`
}

const eventCols = `id, name, starts_at, ends_at, status, failed_phase, error, started_at, ended_at, preflight, created_by, created_at, updated_at, version`

func scanEvent(r pgx.Row) (Event, error) {
	var e Event
	var pf []byte
	err := r.Scan(&e.ID, &e.Name, &e.StartsAt, &e.EndsAt, &e.Status, &e.FailedPhase, &e.Error, &e.StartedAt, &e.EndedAt, &pf, &e.CreatedBy,
		&e.CreatedAt, &e.UpdatedAt, &e.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, ErrNotFound
	}
	_ = json.Unmarshal(pf, &e.Preflight)
	if e.Preflight.Errors == nil {
		e.Preflight.Errors = []Issue{}
	}
	if e.Preflight.Warnings == nil {
		e.Preflight.Warnings = []Issue{}
	}
	e.Actions, e.Refs = []Action{}, map[string]string{}
	return e, err
}

func loadEvent(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Event, error) {
	q := `SELECT ` + eventCols + ` FROM launch_events WHERE id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	e, err := scanEvent(tx.QueryRow(ctx, q, id))
	if err != nil {
		return e, err
	}
	if e.Actions, err = loadActions(ctx, tx, id); err != nil {
		return e, err
	}
	e.Refs, err = refsOf(ctx, tx, e.Actions)
	return e, err
}

func loadActions(ctx context.Context, tx db.TenantTx, eventID uuid.UUID) ([]Action, error) {
	rows, err := tx.Query(ctx, `SELECT id, position, kind, params, start_status, end_status, error FROM launch_event_actions
		WHERE event_id = $1 ORDER BY position`, eventID)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Action, error) {
		var a Action
		err := r.Scan(&a.ID, &a.Position, &a.Kind, &a.Params, &a.StartStatus, &a.EndStatus, &a.Error)
		return a, err
	})
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Count = countOf(list[i].Kind, list[i].Params)
	}
	return list, nil
}

// Events lists the store's events, upcoming first.
func (s *Service) Events(ctx context.Context) ([]Event, error) {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return nil, err
	}
	out := []Event{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+eventCols+` FROM launch_events
			ORDER BY status IN ('completed', 'cancelled'), starts_at DESC, id LIMIT 500`)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Event, error) { return scanEvent(r) })
		if err != nil {
			return err
		}
		for _, e := range list {
			if e.Actions, err = loadActions(ctx, tx, e.ID); err != nil {
				return err
			}
			out = append(out, e)
		}
		return nil
	})
	return out, err
}

func (s *Service) Event(ctx context.Context, id uuid.UUID) (Event, error) {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return Event{}, err
	}
	var e Event
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		e, err = loadEvent(ctx, tx, id, false)
		return err
	})
	return e, err
}

// validate checks an event's fields and every change's settings (whether
// they can be applied is the pre-flight check's job).
func (s *Service) validate(ctx context.Context, tx db.TenantTx, in *EventInput) ([][]byte, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return nil, fieldErr("name", "required", "Give the event a name.")
	}
	if utf8.RuneCountInString(in.Name) > 255 {
		return nil, fieldErr("name", "too_long", "Keep the name under 255 characters.")
	}
	if in.StartsAt.IsZero() {
		return nil, fieldErr("starts_at", "required", "Choose when the event starts.")
	}
	if in.EndsAt != nil && !in.EndsAt.After(in.StartsAt) {
		return nil, fieldErr("ends_at", "before_start", "The event must end after it starts.")
	}
	if len(in.Actions) > MaxActions {
		return nil, fieldErr("actions", "too_many", "An event can have up to 50 changes.")
	}
	out := make([][]byte, len(in.Actions))
	for i, a := range in.Actions {
		raw, err := normalize(ctx, tx, current(ctx).Currency, a.Kind, a.Params, "actions["+itoa(i)+"]")
		if err != nil {
			return nil, err
		}
		out[i] = raw
	}
	return out, nil
}

func (s *Service) saveActions(ctx context.Context, tx db.TenantTx, eventID uuid.UUID, in EventInput, params [][]byte) error {
	if _, err := tx.Exec(ctx, `DELETE FROM launch_event_actions WHERE event_id = $1`, eventID); err != nil {
		return err
	}
	for i, a := range in.Actions {
		if _, err := tx.Exec(ctx, `INSERT INTO launch_event_actions (store_id, id, event_id, position, kind, params) VALUES ($1, $2, $3, $4, $5, $6)`,
			tx.StoreID(), ids.New(), eventID, i, a.Kind, params[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) CreateEvent(ctx context.Context, in EventInput) (Event, error) {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return Event{}, err
	}
	var e Event
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		params, err := s.validate(ctx, tx, &in)
		if err != nil {
			return err
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO launch_events (store_id, id, name, starts_at, ends_at, created_by) VALUES ($1, $2, $3, $4, $5, $6)`,
			tx.StoreID(), id, in.Name, in.StartsAt, in.EndsAt, audit.ActorFrom(ctx).Name); err != nil {
			return err
		}
		if err := s.saveActions(ctx, tx, id, in, params); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "launch_event.created", ResourceType: "launch_event", ResourceID: id.String(),
			Metadata: map[string]any{"name": in.Name, "actions": len(in.Actions)}}); err != nil {
			return err
		}
		e, err = loadEvent(ctx, tx, id, false)
		return err
	})
	return e, err
}

// UpdateEvent edits a draft or scheduled event. A scheduled one is checked
// again (and goes back to draft if it no longer passes). While it's live,
// only its name and end can change.
func (s *Service) UpdateEvent(ctx context.Context, id uuid.UUID, in EventInput) (Event, error) {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return Event{}, err
	}
	var e Event
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := loadEvent(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrStale
		}
		switch cur.Status {
		case "draft", "scheduled", "failed":
			if cur.Status == "failed" && cur.FailedPhase != nil && *cur.FailedPhase == "end" {
				return ErrLocked
			}
			params, err := s.validate(ctx, tx, &in)
			if err != nil {
				return err
			}
			status := cur.Status
			if status == "failed" {
				status = "draft"
			}
			if _, err := tx.Exec(ctx, `UPDATE launch_events SET name = $2, starts_at = $3, ends_at = $4, status = $5, failed_phase = NULL, error = NULL,
				version = version + 1 WHERE id = $1`, id, in.Name, in.StartsAt, in.EndsAt, status); err != nil {
				return err
			}
			if err := s.saveActions(ctx, tx, id, in, params); err != nil {
				return err
			}
			if status == "scheduled" {
				pf, err := s.check(ctx, tx, id)
				if err != nil {
					return err
				}
				if len(pf.Errors) > 0 {
					if _, err := tx.Exec(ctx, `UPDATE launch_events SET status = 'draft' WHERE id = $1`, id); err != nil {
						return err
					}
				}
			}
		case "live":
			in.Name = strings.TrimSpace(in.Name)
			if in.Name == "" {
				return fieldErr("name", "required", "Give the event a name.")
			}
			if in.EndsAt != nil && !in.EndsAt.After(s.now()) {
				return fieldErr("ends_at", "past", "Choose an end in the future, or end the event now.")
			}
			if _, err := tx.Exec(ctx, `UPDATE launch_events SET name = $2, ends_at = $3, version = version + 1 WHERE id = $1`, id, in.Name, in.EndsAt); err != nil {
				return err
			}
		default:
			return ErrLocked
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "launch_event.updated", ResourceType: "launch_event", ResourceID: id.String(),
			Metadata: map[string]any{"name": in.Name}}); err != nil {
			return err
		}
		e, err = loadEvent(ctx, tx, id, false)
		return err
	})
	return e, err
}

// DeleteEvent removes an event whose changes aren't applied.
func (s *Service) DeleteEvent(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.LaunchpadManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := loadEvent(ctx, tx, id, true)
		if err != nil {
			return err
		}
		switch {
		case cur.Status == "running" || cur.Status == "live" || cur.Status == "reverting":
			return errs.Conflict("launch_event_live", "End the event first: its changes are live.")
		case cur.Status == "failed" && cur.FailedPhase != nil && *cur.FailedPhase == "end":
			return errs.Conflict("launch_event_live", "Retry or skip the failed step first: the event's changes are still live.")
		}
		if _, err := tx.Exec(ctx, `DELETE FROM launch_events WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "launch_event.deleted", ResourceType: "launch_event", ResourceID: id.String(),
			Metadata: map[string]any{"name": cur.Name}})
	})
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// refsOf looks up the names of everything the changes point at.
func refsOf(ctx context.Context, tx db.TenantTx, acts []Action) (map[string]string, error) {
	sets := map[string][]uuid.UUID{}
	add := func(kind string, list ...uuid.UUID) { sets[kind] = append(sets[kind], list...) }
	for _, a := range acts {
		switch a.Kind {
		case KindThemePublish:
			var p themePublishParams
			_ = json.Unmarshal(a.Params, &p)
			add("themes", p.ThemeID)
		case KindThemeFile:
			var p themeFileParams
			_ = json.Unmarshal(a.Params, &p)
			if p.ThemeID != nil {
				add("themes", *p.ThemeID)
			}
		case KindProductsPublish, KindCollectionsPublish, KindDiscounts:
			var p struct {
				IDs []uuid.UUID `json:"ids"`
			}
			_ = json.Unmarshal(a.Params, &p)
			add(map[string]string{KindProductsPublish: "products", KindCollectionsPublish: "collections", KindDiscounts: "discounts"}[a.Kind], p.IDs...)
		case KindPrices:
			var p priceParams
			_ = json.Unmarshal(a.Params, &p)
			add("products", p.ProductIDs...)
			if p.CollectionID != nil {
				add("collections", *p.CollectionID)
			}
			for _, c := range p.Changes {
				add("variants", c.VariantID)
			}
		case KindMenu:
			var p menuParams
			_ = json.Unmarshal(a.Params, &p)
			add("menus", p.MenuID)
		}
	}
	queries := map[string]string{
		"themes":      `SELECT id, name FROM themes WHERE id = ANY($1)`,
		"products":    `SELECT id, title FROM products WHERE id = ANY($1)`,
		"collections": `SELECT id, title FROM collections WHERE id = ANY($1)`,
		"discounts":   `SELECT id, title FROM discounts WHERE id = ANY($1)`,
		"menus":       `SELECT id, title FROM menus WHERE id = ANY($1)`,
		"variants": `SELECT v.id, p.title || CASE WHEN v.title = 'Default Title' THEN '' ELSE ' — ' || v.title END FROM variants v
			JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id WHERE v.id = ANY($1)`,
	}
	out := map[string]string{}
	for kind, list := range sets {
		if len(list) == 0 {
			continue
		}
		rows, err := tx.Query(ctx, queries[kind], dedupe(list))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id uuid.UUID
			var name string
			if err := rows.Scan(&id, &name); err != nil {
				rows.Close()
				return nil, err
			}
			out[id.String()] = name
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
