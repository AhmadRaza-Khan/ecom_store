package httpx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/otel"
)

const HeaderRequestID = "X-Request-Id"

var (
	httpRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "HTTP requests by service, route pattern, method and status.",
	}, []string{"service", "route", "method", "status"})
	httpDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "HTTP request latency by service and route pattern.",
		Buckets: []float64{.005, .01, .025, .05, .1, .2, .3, .4, .5, .75, 1, 2, 5, 10},
	}, []string{"service", "route", "method"})
)

type ctxKey int

const (
	keyRequestID ctxKey = iota
	keyLogger
)

// RequestID returns the request id set by the RequestID middleware.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(keyRequestID).(string)
	return id
}

// Logger returns the request-scoped logger (falls back to slog.Default).
func Logger(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(keyLogger).(*slog.Logger); ok {
		return l
	}
	return slog.Default()
}

// NewRouter returns a chi router with the standard middleware stack:
// tracing -> request id -> recover -> access log + metrics, plus /healthz and /readyz.
func NewRouter(service string, log *slog.Logger, h *Health) chi.Router {
	r := chi.NewRouter()
	r.Use(
		Trace(service),
		RequestIDMiddleware(log),
		Recoverer,
		Observe(service),
	)
	r.Get("/healthz", h.Live)
	r.Get("/readyz", h.Ready)
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, r, errs.NotFound("not_found", "The requested resource was not found."))
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		writeProblem(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed.", nil)
	})
	return r
}

// Trace starts a server span per request, continuing any incoming W3C trace context.
func Trace(service string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return otelhttp.NewHandler(next, service,
			otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string { return r.Method }),
			otelhttp.WithFilter(func(r *http.Request) bool {
				return r.URL.Path != "/healthz" && r.URL.Path != "/readyz"
			}),
		)
	}
}

// RequestIDMiddleware accepts a well-formed incoming X-Request-Id (from Caddy) or
// mints one, echoes it in the response, and attaches request_id and Cloudflare's
// cf_ray to every log line for the request.
func RequestIDMiddleware(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get(HeaderRequestID)
			if !validRequestID(id) {
				id = ids.New().String()
			}
			w.Header().Set(HeaderRequestID, id)

			attrs := []slog.Attr{slog.String("request_id", id)}
			if ray := r.Header.Get("Cf-Ray"); ray != "" && len(ray) <= 64 {
				attrs = append(attrs, slog.String("cf_ray", ray))
			}
			span := trace.SpanFromContext(r.Context())
			span.SetAttributes(attribute.String("request_id", id))

			ctx := otel.WithLogScope(r.Context())
			ctx = context.WithValue(ctx, keyRequestID, id)
			ctx = otel.WithLogAttrs(ctx, attrs...)
			ctx = context.WithValue(ctx, keyLogger, log)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func validRequestID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !isIDChar(c) {
			return false
		}
	}
	return true
}

func isIDChar(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

// Recoverer turns panics into a logged, reported 500 problem response.
func Recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer recoverPanic(w, r)
		next.ServeHTTP(w, r)
	})
}

func recoverPanic(w http.ResponseWriter, r *http.Request) {
	rec := recover()
	if rec == nil {
		return
	}
	if e, ok := rec.(error); ok && errors.Is(e, http.ErrAbortHandler) {
		panic(rec)
	}
	ctx := r.Context()
	err := fmt.Errorf("panic: %v", rec)
	Logger(ctx).ErrorContext(ctx, "panic recovered",
		slog.Any("error", err), slog.String("stack", string(debug.Stack())))
	otel.CaptureError(ctx, err)
	WriteError(w, r, &errs.Error{Kind: errs.KindInternal, Code: "internal_error", Message: "An unexpected error occurred."})
}

// Observe records RED metrics and an access log line per request, labelled by the
// chi route pattern (never the raw path, to keep cardinality bounded).
func Observe(service string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)

			route := "unmatched"
			if rc := chi.RouteContext(r.Context()); rc != nil && rc.RoutePattern() != "" {
				route = rc.RoutePattern()
			}
			status := ww.Status()
			if status == 0 {
				status = http.StatusOK
			}
			elapsed := time.Since(start)

			httpRequests.WithLabelValues(service, route, r.Method, strconv.Itoa(status)).Inc()
			httpDuration.WithLabelValues(service, route, r.Method).Observe(elapsed.Seconds())

			span := trace.SpanFromContext(r.Context())
			span.SetName(r.Method + " " + route)
			span.SetAttributes(attribute.String("http.route", route))

			level := slog.LevelInfo
			switch {
			case route == "/healthz" || route == "/readyz":
				level = slog.LevelDebug
			case status >= 500:
				level = slog.LevelError
			case status >= 400:
				level = slog.LevelWarn
			}
			Logger(r.Context()).LogAttrs(r.Context(), level, "http request",
				slog.String("method", r.Method),
				slog.String("route", route),
				slog.Int("status", status),
				slog.Int64("latency_ms", elapsed.Milliseconds()),
				slog.Int("bytes", ww.BytesWritten()),
			)
		})
	}
}
