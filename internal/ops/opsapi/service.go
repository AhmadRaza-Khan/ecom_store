// Package opsapi is the ops console's privileged API (spec 31): loopback
// only, mTLS against the ops CA with enrolled devices, WebAuthn operators,
// role permissions, re-auth for destructive actions, and an append-only,
// hash-chained audit of every request.
package opsapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/app"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/ops/pki"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type Config struct {
	// Listen must be a loopback address: ops-api is reachable only through
	// the operator's SSH forward (spec 31 §1.3).
	Listen   string `env:"OPS_LISTEN" envDefault:"127.0.0.1:7443"`
	TLSDir   string `env:"OPS_TLS_DIR" envDefault:".secrets/ops"`
	RPID     string `env:"OPS_WEBAUTHN_RP_ID" envDefault:"ops.sooquna.internal"`
	RPOrigin string `env:"OPS_WEBAUTHN_ORIGIN" envDefault:"https://ops.sooquna.internal"`
	AuditLog string `env:"OPS_AUDIT_LOG" envDefault:".data/ops/audit.jsonl"`
	// Exports of deleted stores (and other large ops downloads).
	ExportDir string `env:"OPS_EXPORT_DIR" envDefault:".data/ops/exports"`
	// RiverUIURL is the job dashboard (riverui, also loopback), embedded read-only.
	RiverUIURL string `env:"OPS_RIVER_UI_URL"`
	// HelpdeskURL links tickets: "https://help.example.com/conversation/{ticket}".
	HelpdeskURL string `env:"OPS_HELPDESK_URL"`

	SessionTTL       time.Duration `env:"OPS_SESSION_TTL" envDefault:"8h"`
	IdleTTL          time.Duration `env:"OPS_IDLE_TTL" envDefault:"30m"`
	ReauthTTL        time.Duration `env:"OPS_REAUTH_TTL" envDefault:"2m"`
	ImpersonationTTL time.Duration `env:"OPS_IMPERSONATION_TTL" envDefault:"30m"`
	// StoreRetention: closed stores are purged after this (spec 02).
	StoreRetention time.Duration `env:"OPS_STORE_RETENTION" envDefault:"2160h"`
	// AllowSoftwareKeys lets operators sign in with a software key kept in the
	// desktop app's keychain instead of a USB security key. Interim only (spec
	// 31 makes hardware keys mandatory): unset it and software keys stop working.
	AllowSoftwareKeys bool `env:"OPS_ALLOW_SOFTWARE_KEYS" envDefault:"false"`
}

// CheckLoopback refuses any listen address that isn't loopback.
func (c Config) CheckLoopback() error {
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return fmt.Errorf("OPS_LISTEN: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("OPS_LISTEN %q: ops-api only listens on a loopback address (127.0.0.1 or ::1)", c.Listen)
	}
	return nil
}

type Deps struct {
	Platform *pgxpool.Pool // sooquna_platform: ops tables and cross-store reads
	Tenant   *db.TenantDB
	Cache    redis.Cmdable
	Jobs     *jobs.Client
	Stores   *tenancy.Resolver
	Services *app.Services
	Identity *identity.Service
	Hasher   *identity.Hasher // storefront passwords (same PHC format as the storefront)
	Storage  *storage.Store
	CA       *pki.CA
	Log      *slog.Logger
	// Admin is the regular admin API, served in-process for support
	// sessions (built by the binary from the app's services).
	Admin http.Handler
}

type Service struct {
	cfg     Config
	d       Deps
	wa      *webauthn.WebAuthn
	audit   *auditLog
	now     func() time.Time
	devices *deviceCache
	seenMu  sync.Mutex
	seen    map[uuid.UUID]time.Time
}

func New(cfg Config, d Deps) (*Service, error) {
	if err := cfg.CheckLoopback(); err != nil {
		return nil, err
	}
	if d.Platform == nil || d.CA == nil {
		return nil, errors.New("opsapi: platform pool and CA are required")
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID: cfg.RPID, RPDisplayName: "Sooquna ops", RPOrigins: []string{cfg.RPOrigin},
		// Hardware keys (or, interim, software keys), user verification required.
		AuthenticatorSelection: protocolSelection(cfg.AllowSoftwareKeys),
	})
	if err != nil {
		return nil, err
	}
	al, err := newAuditLog(d.Platform, cfg.AuditLog, d.Log)
	if err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, d: d, wa: wa, audit: al, now: time.Now, devices: &deviceCache{m: map[string]cachedDevice{}},
		seen: map[uuid.UUID]time.Time{}}, nil
}

// Operator is the signed-in ops user on an enrolled device.
type Operator struct {
	UserID    uuid.UUID `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	DeviceID  uuid.UUID `json:"device_id"`
	SessionID uuid.UUID `json:"session_id"`
}

func (o Operator) Can(p Perm) bool { return RoleHas(o.Role, p) }

type operatorKey struct{}
type deviceKey struct{}

func withOperator(ctx context.Context, o Operator) context.Context {
	return context.WithValue(ctx, operatorKey{}, o)
}

func operatorFrom(ctx context.Context) (Operator, bool) {
	o, ok := ctx.Value(operatorKey{}).(Operator)
	return o, ok
}

// Device is the enrolled machine presenting the client certificate.
type Device struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	Name      string
	Serial    string
	NotAfter  time.Time
	UserEmail string
}

func withDevice(ctx context.Context, d Device) context.Context {
	return context.WithValue(ctx, deviceKey{}, d)
}

func deviceFrom(ctx context.Context) (Device, bool) {
	d, ok := ctx.Value(deviceKey{}).(Device)
	return d, ok
}
