package otel

import (
	"context"
	"io"
	"log/slog"
	"sync"

	"go.opentelemetry.io/otel/trace"
)

type (
	logAttrsKey  struct{}
	logScopeKey  struct{}
	requestScope struct {
		mu    sync.Mutex
		attrs []slog.Attr
	}
)

// WithLogScope starts a request-wide log scope. Attributes added anywhere in the
// request (e.g. store_id resolved by an inner middleware) then appear on every
// later log line of that request, including the access log written by outer
// middleware.
func WithLogScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, logScopeKey{}, &requestScope{})
}

// WithLogAttrs attaches attrs to log records written with ctx: request_id,
// store_id, actor etc. Inside a log scope they are added to the scope (and ctx
// is returned unchanged); otherwise a derived context carries them.
func WithLogAttrs(ctx context.Context, attrs ...slog.Attr) context.Context {
	if s, ok := ctx.Value(logScopeKey{}).(*requestScope); ok {
		s.mu.Lock()
		s.attrs = append(s.attrs, attrs...)
		s.mu.Unlock()
		return ctx
	}
	prev, _ := ctx.Value(logAttrsKey{}).([]slog.Attr)
	next := make([]slog.Attr, 0, len(prev)+len(attrs))
	next = append(append(next, prev...), attrs...)
	return context.WithValue(ctx, logAttrsKey{}, next)
}

// LogAttrs returns the attributes attached with WithLogAttrs.
func LogAttrs(ctx context.Context) []slog.Attr {
	attrs, _ := ctx.Value(logAttrsKey{}).([]slog.Attr)
	if s, ok := ctx.Value(logScopeKey{}).(*requestScope); ok {
		s.mu.Lock()
		attrs = append(attrs[:len(attrs):len(attrs)], s.attrs...)
		s.mu.Unlock()
	}
	return attrs
}

type LogOptions struct {
	Service string
	Version string
	Env     string
	Level   slog.Leveler
	Text    bool // human-readable output for local dev
}

// NewLogger builds the process logger: JSON (or text) to w, PII scrubbing on every
// string value, and context attrs (request/store/actor ids, trace/span ids) added
// to each record logged with a context.
func NewLogger(w io.Writer, o LogOptions) *slog.Logger {
	ho := &slog.HandlerOptions{Level: o.Level, ReplaceAttr: scrubAttr}
	var h slog.Handler
	if o.Text {
		h = slog.NewTextHandler(w, ho)
	} else {
		h = slog.NewJSONHandler(w, ho)
	}
	return slog.New(contextHandler{h}).With(
		slog.String("service", o.Service),
		slog.String("version", o.Version),
		slog.String("env", o.Env),
	)
}

func scrubAttr(groups []string, a slog.Attr) slog.Attr {
	if a.Key == slog.TimeKey || a.Key == slog.LevelKey {
		return a
	}
	if IsSensitiveKey(a.Key) {
		return slog.String(a.Key, Redacted)
	}
	switch a.Value.Kind() {
	case slog.KindString:
		return slog.String(a.Key, Scrub(a.Value.String()))
	case slog.KindAny:
		if err, ok := a.Value.Any().(error); ok {
			return slog.String(a.Key, Scrub(err.Error()))
		}
	default: // numbers, times, durations and bools carry no free-text PII
	}
	return a
}

type contextHandler struct{ slog.Handler }

func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if attrs := LogAttrs(ctx); len(attrs) > 0 {
		r.AddAttrs(attrs...)
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(
			slog.String("trace_id", sc.TraceID().String()),
			slog.String("span_id", sc.SpanID().String()),
		)
	}
	return h.Handler.Handle(ctx, r)
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return contextHandler{h.Handler.WithAttrs(attrs)}
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{h.Handler.WithGroup(name)}
}
