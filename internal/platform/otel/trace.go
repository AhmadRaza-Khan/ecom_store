// Package otel sets up logs, traces and error reporting for every binary.
// Metrics use prometheus/client_golang's default registry (exposed on the ops listener).
package otel

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/getsentry/sentry-go"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
)

type TraceOptions struct {
	Service     string
	Version     string
	Env         string
	Endpoint    string // empty disables export; the exporter reads OTEL_EXPORTER_OTLP_* itself
	SampleRatio float64
}

// SetupTracing installs the global tracer provider and W3C propagators. The returned
// shutdown flushes pending spans.
func SetupTracing(ctx context.Context, o TraceOptions) (func(context.Context) error, error) {
	otelapi.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{}))
	if o.Endpoint == "" {
		return func(context.Context) error { return nil }, nil
	}

	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("otel: trace exporter: %w", err)
	}
	res, err := resource.Merge(resource.Default(), resource.NewWithAttributes(semconv.SchemaURL,
		semconv.ServiceName(o.Service),
		semconv.ServiceVersion(o.Version),
		semconv.DeploymentEnvironment(o.Env),
	))
	if err != nil {
		return nil, fmt.Errorf("otel: resource: %w", err)
	}
	// Head sampling here; the collector applies tail sampling (all errors + slow, 5% rest).
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(o.SampleRatio))),
	)
	otelapi.SetTracerProvider(tp)
	return tp.Shutdown, nil
}

// Tracer returns a named tracer from the global provider.
func Tracer(name string) trace.Tracer { return otelapi.Tracer(name) }

type SentryOptions struct {
	DSN     string
	Release string
	Env     string
}

// SetupSentry initialises error reporting; a no-op when DSN is empty. Events are
// scrubbed of PII before sending.
func SetupSentry(o SentryOptions) (func(), error) {
	if o.DSN == "" {
		return func() {}, nil
	}
	err := sentry.Init(sentry.ClientOptions{
		Dsn:         o.DSN,
		Release:     o.Release,
		Environment: o.Env,
		BeforeSend: func(e *sentry.Event, _ *sentry.EventHint) *sentry.Event {
			e.Message = Scrub(e.Message)
			for i := range e.Exception {
				e.Exception[i].Value = Scrub(e.Exception[i].Value)
			}
			if e.Request != nil {
				e.Request.Cookies = ""
				e.Request.Data = ""
				for k := range e.Request.Headers {
					if IsSensitiveKey(k) {
						e.Request.Headers[k] = Redacted
					}
				}
			}
			e.User = sentry.User{ID: e.User.ID}
			return e
		},
	})
	if err != nil {
		return nil, fmt.Errorf("otel: sentry: %w", err)
	}
	return func() { sentry.Flush(2 * time.Second) }, nil
}

// CaptureError reports err to Sentry with the request's hub when available.
func CaptureError(ctx context.Context, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	hub := sentry.GetHubFromContext(ctx)
	if hub == nil {
		hub = sentry.CurrentHub()
	}
	hub.CaptureException(err)
}
