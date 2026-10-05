// Package audit records security- and business-relevant actions. Module 03 adds
// the persistent audit log (audit_events, admin viewer, retention); until then
// events go to the structured log, which already carries request/actor context.
package audit

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
)

type Event struct {
	Action        string // e.g. "auth.login.succeeded", "auth.mfa.enabled"
	ActorType     string // "user", "system", "api_client"
	ActorID       string
	StoreID       uuid.UUID // zero for platform-level events
	Resource      string    // e.g. "user:0192..."
	Data          map[string]any
	IP            string
	UserAgent     string
	SecurityAlert bool // routed to the security channel (e.g. refresh-token reuse)
}

type Recorder interface {
	Record(ctx context.Context, e Event)
}

// LogRecorder writes events to the structured log.
type LogRecorder struct {
	Log *slog.Logger
}

func (r LogRecorder) Record(ctx context.Context, e Event) {
	attrs := []slog.Attr{
		slog.String("audit_action", e.Action),
		slog.String("actor_type", e.ActorType),
		slog.String("actor_id", e.ActorID),
		slog.String("resource", e.Resource),
	}
	if e.StoreID != uuid.Nil {
		attrs = append(attrs, slog.String("audit_store_id", e.StoreID.String()))
	}
	if e.IP != "" {
		attrs = append(attrs, slog.String("ip", e.IP))
	}
	if len(e.Data) > 0 {
		attrs = append(attrs, slog.Any("data", e.Data))
	}
	level := slog.LevelInfo
	if e.SecurityAlert {
		level = slog.LevelWarn
		attrs = append(attrs, slog.Bool("security_alert", true))
	}
	r.Log.LogAttrs(ctx, level, "audit", attrs...)
}

// Memory collects events, for tests.
type Memory struct {
	Events []Event
}

func (m *Memory) Record(_ context.Context, e Event) { m.Events = append(m.Events, e) }

// Has reports whether an event with action was recorded.
func (m *Memory) Has(action string) bool {
	for _, e := range m.Events {
		if e.Action == action {
			return true
		}
	}
	return false
}
