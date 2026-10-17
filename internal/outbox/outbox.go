// Package outbox carries domain events (specs 00 §9). A service emits an event
// inside the transaction that made the change, as a River job, so an event
// exists if and only if the change committed. The dispatcher then fans it out
// to subscribers (search indexing, smart collections, cache purge, webhooks,
// analytics), one delivery job each: a failing subscriber retries on its own
// and never blocks or repeats the others. Subscribers must be idempotent
// (dedupe by event id): delivery is at least once.
package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/sample"
)

type Actor struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
}

type Resource struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Event is the payload every subscriber (and later, webhook) receives.
type Event struct {
	ID         uuid.UUID       `json:"id"`
	Type       string          `json:"type"` // product.updated, collection.deleted, ...
	StoreID    uuid.UUID       `json:"store_id"`
	OccurredAt time.Time       `json:"occurred_at"`
	Actor      Actor           `json:"actor"`
	Resource   Resource        `json:"resource"`
	Data       json.RawMessage `json:"data,omitempty"`
	// Sample: emitted while sample data was seeded or removed (specs 32).
	Sample bool `json:"sample,omitempty"`
}

// SampleWork reports whether the event concerns sample data: emitted during
// sample work, or about a row flagged as sample. Subscribers with outside
// effects (webhooks, emails, invoices, marketing, pixels) skip those.
func (e Event) SampleWork(ctx context.Context, tx db.TenantTx) (bool, error) {
	if e.Sample {
		return true, nil
	}
	return sample.Row(ctx, tx, e.Resource.Type, e.Resource.ID)
}

// DispatchArgs is the outbox row.
type DispatchArgs struct {
	jobs.Store
	Event Event `json:"event"`
	// DedupeKey identifies debounced events (EmitDebounced): only this field
	// counts for uniqueness, so one event per key and period is dispatched.
	DedupeKey string `json:"dedupe_key,omitempty" river:"unique"`
}

func (DispatchArgs) Kind() string { return "event.dispatch" }
func (DispatchArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueEvents, MaxAttempts: 25}
}

// DeliverArgs delivers one event to one subscriber.
type DeliverArgs struct {
	jobs.Store
	Subscriber string `json:"subscriber"`
	Event      Event  `json:"event"`
}

func (DeliverArgs) Kind() string { return "event.deliver" }
func (DeliverArgs) InsertOpts() river.InsertOpts {
	// Unique per (event, subscriber): a re-run dispatch never delivers twice
	// while an earlier delivery is still pending or done.
	return river.InsertOpts{Queue: QueueEvents, MaxAttempts: 20, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

// QueueEvents keeps event fan-out from starving emails and media.
const QueueEvents = "events"

// Emitter writes events in the caller's transaction.
type Emitter struct{ Jobs *jobs.Client }

// Emit records an event of typ about resource. data is the subscriber-facing
// payload (keep it small; subscribers reload what they need by id).
func (e Emitter) Emit(ctx context.Context, tx db.TenantTx, typ string, res Resource, data any) error {
	var raw json.RawMessage
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return fmt.Errorf("outbox: marshal %s: %w", typ, err)
		}
		raw = b
	}
	_, err := jobs.InsertForStore(ctx, e.Jobs, tx, DispatchArgs{Store: jobs.Store{ID: tx.StoreID()}, Event: e.event(ctx, tx, typ, res, raw)}, nil)
	return err
}

func (Emitter) event(ctx context.Context, tx db.TenantTx, typ string, res Resource, raw json.RawMessage) Event {
	a := audit.ActorFrom(ctx)
	return Event{ID: ids.New(), Type: typ, StoreID: tx.StoreID(), OccurredAt: time.Now().UTC(),
		Actor: Actor{Type: a.Type, ID: a.ID}, Resource: res, Sample: sample.Is(ctx)}.withData(raw)
}

func (e Event) withData(raw json.RawMessage) Event { e.Data = raw; return e }

// EmitDebounced emits at most one event per resource and type within period
// (specs 09 §7: inventory_level.updated debounced per item per 2s). Later
// events in the window are dropped, so subscribers must reload current state.
func (e Emitter) EmitDebounced(ctx context.Context, tx db.TenantTx, typ string, res Resource, period time.Duration) error {
	args := DispatchArgs{Store: jobs.Store{ID: tx.StoreID()}, Event: e.event(ctx, tx, typ, res, nil),
		DedupeKey: tx.StoreID().String() + "/" + typ + "/" + res.Type + "/" + res.ID}
	opts := args.InsertOpts()
	opts.UniqueOpts = river.UniqueOpts{ByArgs: true, ByPeriod: period}
	_, err := jobs.InsertForStore(ctx, e.Jobs, tx, args, &opts)
	return err
}

// ---------- subscribers (worker side) ----------

// Handler handles one event inside the event's store transaction.
type Handler func(ctx context.Context, tx db.TenantTx, e Event) error

type subscription struct {
	name    string
	pattern string // path.Match pattern: "product.*", "collection.deleted"
	fn      Handler
}

// Bus holds subscriptions; the worker registers them at startup.
type Bus struct {
	mu   sync.RWMutex
	subs []subscription
}

func NewBus() *Bus { return &Bus{} }

// Subscribe registers handler name (stable: it is part of the delivery job's
// identity) for event types matching pattern.
func (b *Bus) Subscribe(name, pattern string, fn Handler) {
	if _, err := path.Match(pattern, ""); err != nil {
		panic("outbox: bad pattern " + pattern)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if slices.ContainsFunc(b.subs, func(s subscription) bool { return s.name == name }) {
		panic("outbox: duplicate subscriber " + name)
	}
	b.subs = append(b.subs, subscription{name: name, pattern: pattern, fn: fn})
}

func (b *Bus) matching(typ string) []subscription {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []subscription
	for _, s := range b.subs {
		if ok, _ := path.Match(s.pattern, typ); ok {
			out = append(out, s)
		}
	}
	return out
}

func (b *Bus) handler(name string) (Handler, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, s := range b.subs {
		if s.name == name {
			return s.fn, true
		}
	}
	return nil, false
}

// Register adds the dispatch and delivery workers.
func (b *Bus) Register(workers *river.Workers, tdb *db.TenantDB, client func() *jobs.Client, log *slog.Logger) {
	jobs.AddStoreWorker(workers, tdb, func(ctx context.Context, tx db.TenantTx, job *river.Job[DispatchArgs]) error {
		for _, s := range b.matching(job.Args.Event.Type) {
			if _, err := jobs.InsertForStore(ctx, client(), tx, DeliverArgs{Store: job.Args.Store, Subscriber: s.name, Event: job.Args.Event}, nil); err != nil {
				return err
			}
		}
		return nil
	})
	jobs.AddStoreWorker(workers, tdb, func(ctx context.Context, tx db.TenantTx, job *river.Job[DeliverArgs]) error {
		fn, ok := b.handler(job.Args.Subscriber)
		if !ok {
			log.WarnContext(ctx, "event subscriber no longer exists", slog.String("subscriber", job.Args.Subscriber))
			return nil
		}
		return fn(ctx, tx, job.Args.Event)
	})
}

// Deliver runs every matching subscriber for e synchronously (tests, replay).
func (b *Bus) Deliver(ctx context.Context, tdb *db.TenantDB, e Event) error {
	for _, s := range b.matching(e.Type) {
		if err := tdb.WithStore(ctx, e.StoreID, func(tx db.TenantTx) error { return s.fn(ctx, tx, e) }); err != nil {
			return fmt.Errorf("outbox: %s on %s: %w", s.name, e.Type, err)
		}
	}
	return nil
}
