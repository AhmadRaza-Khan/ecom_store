// Package config loads process configuration from environment variables only.
// Every binary embeds Common and adds its own fields; Load validates at boot so a
// misconfigured process never starts serving.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/caarlos0/env/v11"
)

type Env string

const (
	EnvLocal      Env = "local"
	EnvTest       Env = "test"
	EnvStaging    Env = "staging"
	EnvProduction Env = "production"
)

// Common is configuration shared by every binary.
type Common struct {
	Env       Env    `env:"SOOQUNA_ENV" envDefault:"local"`
	LogLevel  string `env:"LOG_LEVEL" envDefault:"info"`
	LogFormat string `env:"LOG_FORMAT" envDefault:"json"` // json | text

	DatabaseURL string `env:"DATABASE_URL,required"` // sooquna_app role (RLS enforced)
	// sooquna_platform role (BYPASSRLS) for global tables; optional, only binaries
	// that touch global tables configure it.
	PlatformDatabaseURL string `env:"DATABASE_PLATFORM_URL"`
	ValkeyURL           string `env:"VALKEY_URL,required"`

	// OTLP exporter reads the standard OTEL_EXPORTER_OTLP_* vars itself; tracing is
	// disabled when the endpoint is empty.
	OTLPEndpoint     string  `env:"OTEL_EXPORTER_OTLP_ENDPOINT"`
	TraceSampleRatio float64 `env:"OTEL_TRACE_SAMPLE_RATIO" envDefault:"1"`
	SentryDSN        string  `env:"SENTRY_DSN"`

	// DrainDelay is how long /readyz reports "draining" before servers stop accepting,
	// giving Caddy health checks time to take the node out of rotation.
	DrainDelay      time.Duration `env:"DRAIN_DELAY" envDefault:"5s"`
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT" envDefault:"30s"`
}

func (c Common) Validate() error {
	var errs []error
	switch c.Env {
	case EnvLocal, EnvTest, EnvStaging, EnvProduction:
	default:
		errs = append(errs, fmt.Errorf("SOOQUNA_ENV: unknown environment %q", c.Env))
	}
	if _, err := c.SlogLevel(); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	if c.LogFormat != "json" && c.LogFormat != "text" {
		errs = append(errs, fmt.Errorf("LOG_FORMAT: must be json or text, got %q", c.LogFormat))
	}
	if c.TraceSampleRatio < 0 || c.TraceSampleRatio > 1 {
		errs = append(errs, errors.New("OTEL_TRACE_SAMPLE_RATIO: must be within [0,1]"))
	}
	return errors.Join(errs...)
}

func (c Common) SlogLevel() (slog.Level, error) {
	var l slog.Level
	err := l.UnmarshalText([]byte(c.LogLevel))
	return l, err
}

// Load parses environment variables into T and runs its Validate method, if any.
func Load[T any]() (T, error) {
	cfg, err := env.ParseAs[T]()
	if err != nil {
		return cfg, fmt.Errorf("config: %w", err)
	}
	if v, ok := any(&cfg).(interface{ Validate() error }); ok {
		if err := v.Validate(); err != nil {
			return cfg, fmt.Errorf("config: %w", err)
		}
	}
	return cfg, nil
}
