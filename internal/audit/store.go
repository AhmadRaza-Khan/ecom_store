package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"reflect"
	"sort"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ecom-platform/ecom/internal/audit/auditdb"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/otel"
)

// Actor is who performed the request; set by the Admin API middleware (or a
// worker) and read when writing audit rows.
type Actor struct {
	Type      string // user | api_client | customer | system | ops
	ID        string
	Name      string // snapshot: later renames don't rewrite history
	IP        netip.Addr
	UserAgent string
	RequestID string
}

type actorKey struct{}

func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

// ActorFrom returns the request actor, or the "system" actor outside requests.
func ActorFrom(ctx context.Context) Actor {
	if a, ok := ctx.Value(actorKey{}).(Actor); ok {
		return a
	}
	return Actor{Type: "system"}
}

// Change is one field's before/after value.
type Change struct {
	From any `json:"from"`
	To   any `json:"to"`
}

// Entry is one store audit event.
type Entry struct {
	Action       string // e.g. "staff.invited", "product.updated"
	ResourceType string
	ResourceID   string
	Changes      map[string]Change
	Metadata     map[string]any
}

// ---------- per-request counter (audit coverage of mutating routes) ----------

type counterKey struct{}

// WithCounter starts counting audit rows written during a request.
func WithCounter(ctx context.Context) context.Context {
	return context.WithValue(ctx, counterKey{}, new(atomic.Int64))
}

// Count returns how many audit rows were written in this request.
// Replayed marks the request as covered by an earlier audited request (an
// idempotent replay writes nothing new).
func Replayed(ctx context.Context) {
	if c, ok := ctx.Value(counterKey{}).(*atomic.Int64); ok {
		c.Add(1)
	}
}

func Count(ctx context.Context) int64 {
	if c, ok := ctx.Value(counterKey{}).(*atomic.Int64); ok {
		return c.Load()
	}
	return 0
}

// Write records e for the transaction's store, in that transaction: the event
// exists if and only if the change committed (specs 03 §7).
func Write(ctx context.Context, tx db.TenantTx, e Entry) error {
	a := ActorFrom(ctx)
	var ip *netip.Addr
	if a.IP.IsValid() {
		ip = &a.IP
	}
	changes, err := marshalOpt(redactChanges(e.Changes))
	if err != nil {
		return err
	}
	meta, err := marshalOpt(redactMap(e.Metadata))
	if err != nil {
		return err
	}
	if err := auditdb.New(tx).InsertAuditEvent(ctx, auditdb.InsertAuditEventParams{
		StoreID: tx.StoreID(), ID: ids.New(), OccurredAt: time.Now().UTC(),
		ActorType: a.Type, ActorID: a.ID, ActorNameSnapshot: a.Name, Ip: ip, UserAgent: truncate(a.UserAgent, 512),
		RequestID: a.RequestID, Action: e.Action, ResourceType: e.ResourceType, ResourceID: e.ResourceID,
		Changes: changes, Metadata: meta,
	}); err != nil {
		return fmt.Errorf("audit: %w", err)
	}
	if c, ok := ctx.Value(counterKey{}).(*atomic.Int64); ok {
		c.Add(1)
	}
	return nil
}

func marshalOpt(v map[string]any) ([]byte, error) {
	if len(v) == 0 {
		return nil, nil
	}
	return json.Marshal(v)
}

// Diff returns the fields that differ between two values of the same struct
// (or map) type, by their JSON names. Sensitive fields are redacted.
func Diff(before, after any) map[string]Change {
	b, a := toMap(before), toMap(after)
	keys := map[string]bool{}
	for k := range b {
		keys[k] = true
	}
	for k := range a {
		keys[k] = true
	}
	out := map[string]Change{}
	for k := range keys {
		if k == "updated_at" || k == "version" {
			continue
		}
		if !reflect.DeepEqual(b[k], a[k]) {
			out[k] = Change{From: b[k], To: a[k]}
		}
	}
	return out
}

func toMap(v any) map[string]any {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	m := map[string]any{}
	_ = json.Unmarshal(raw, &m)
	return m
}

func redactChanges(c map[string]Change) map[string]any {
	if len(c) == 0 {
		return nil
	}
	out := make(map[string]any, len(c))
	for k, v := range c {
		if otel.IsSensitiveKey(k) {
			v = Change{From: otel.Redacted, To: otel.Redacted}
		}
		out[k] = v
	}
	return out
}

func redactMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if otel.IsSensitiveKey(k) {
			v = otel.Redacted
		}
		out[k] = v
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ---------- platform (accounts realm) events ----------

// PlatformRecorder persists account-level events (logins, MFA changes...) to
// platform_audit_events, and mirrors them to the structured log; security
// alerts go to the log at WARN for the security channel.
type PlatformRecorder struct {
	Pool *pgxpool.Pool // ecom_platform
	Log  *slog.Logger
}

func (r PlatformRecorder) Record(ctx context.Context, e Event) {
	LogRecorder{Log: r.Log}.Record(ctx, e)
	var ip *netip.Addr
	if addr, err := netip.ParseAddr(e.IP); err == nil {
		ip = &addr
	}
	resType, resID := splitResource(e.Resource)
	meta, _ := marshalOpt(redactMap(e.Data))
	if err := auditdb.New(r.Pool).InsertPlatformAuditEvent(ctx, auditdb.InsertPlatformAuditEventParams{
		ID: ids.New(), ActorType: e.ActorType, ActorID: e.ActorID, Ip: ip, UserAgent: truncate(e.UserAgent, 512),
		RequestID: ActorFrom(ctx).RequestID, Action: e.Action, ResourceType: resType, ResourceID: resID,
		Metadata: meta, Security: e.SecurityAlert,
	}); err != nil {
		r.Log.ErrorContext(ctx, "platform audit write failed", slog.Any("error", err), slog.String("audit_action", e.Action))
	}
}

func splitResource(r string) (string, string) {
	for i := 0; i < len(r); i++ {
		if r[i] == ':' {
			return r[:i], r[i+1:]
		}
	}
	return r, ""
}

// SortedKeys is a helper for deterministic output in tests and UIs.
func SortedKeys(c map[string]Change) []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
