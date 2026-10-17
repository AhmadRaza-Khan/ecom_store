// Command ops-api is the ops console's privileged API (spec 31). It listens
// on a loopback address only, behind mTLS with enrolled devices; operators
// reach it through an SSH forward from the desktop app. It holds the
// platform role, runs the destructive actions and writes the ops audit.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/sooquna/sooquna/internal/adminapi"
	"github.com/sooquna/sooquna/internal/app"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/ops/opsapi"
	"github.com/sooquna/sooquna/internal/ops/pki"
	"github.com/sooquna/sooquna/internal/platform/boot"
	"github.com/sooquna/sooquna/internal/platform/config"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/shell"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type cfg struct {
	config.Common
	App            app.Config
	Ops            opsapi.Config
	AccountsURL    string `env:"ACCOUNTS_URL,required"`
	WebAuthnRPID   string `env:"WEBAUTHN_RP_ID,required"`
	EncryptionKeys string `env:"ENCRYPTION_KEYS,required"`
	Argon2         identity.Argon2Params
	Storage        storage.Config
}

func (c cfg) Validate() error {
	if err := c.Common.Validate(); err != nil {
		return err
	}
	if c.PlatformDatabaseURL == "" {
		return fmt.Errorf("DATABASE_PLATFORM_URL: required by ops-api")
	}
	return c.Ops.CheckLoopback()
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "ops-api:", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	c, err := config.Load[cfg]()
	if err != nil {
		return err
	}
	b, err := boot.Start(ctx, "ops-api", c.Common, db.Options{StatementTimeout: 30 * time.Second})
	if err != nil {
		return err
	}
	defer b.Close(context.WithoutCancel(ctx))

	keyring, err := crypto.ParseKeyring(c.EncryptionKeys)
	if err != nil {
		return err
	}
	jobClient, err := jobs.NewInsertClient(b.DB, b.Log)
	if err != nil {
		return err
	}
	platformPool := b.Platform.Pool()
	ids, err := identity.New(identity.Config{AccountsURL: c.AccountsURL, Argon2: c.Argon2, WebAuthnRPID: c.WebAuthnRPID,
		WebAuthnOrigins: []string{c.AccountsURL}}, identity.Deps{DB: b.Platform, Cache: b.Cache, Jobs: jobClient,
		Audit: audit.PlatformRecorder{Pool: platformPool, Log: b.Log}, Keyring: keyring, Log: b.Log})
	if err != nil {
		return err
	}
	resolver := tenancy.NewResolver(b.DB, b.Cache, b.Log)
	objects := storage.New(c.Storage)
	svc := app.Build(c.App, app.Deps{Platform: platformPool, Tenant: b.Tenant, Cache: b.Cache, Jobs: jobClient, Identity: ids,
		Resolver: resolver, Storage: objects, Argon2: c.Argon2, Keyring: keyring, Log: b.Log})

	// The regular admin API, for support sessions only: the principal comes
	// from the session, never from a client token.
	deps := adminapi.ServiceDeps(svc)
	deps.Authenticate, deps.Stores, deps.Identity = opsapi.PrincipalAuth, resolver, ids
	deps.Shell = shell.NewService(b.Tenant, b.Cache, svc.Authz, b.Log)
	deps.Registry, deps.IPSource, deps.Log = authz.NewRegistry(), httpx.IPFromRemoteAddr, b.Log
	admin := adminapi.NewRouter(deps)

	ca, err := pki.LoadCA(c.Ops.TLSDir)
	if err != nil {
		return fmt.Errorf("ops CA (run `opsctl ca init`): %w", err)
	}
	ops, err := opsapi.New(c.Ops, opsapi.Deps{Platform: platformPool, Tenant: b.Tenant, Cache: b.Cache, Jobs: jobClient, Stores: resolver,
		Services: svc, Identity: ids, Hasher: identity.NewHasher(c.Argon2), Storage: objects, CA: ca, Log: b.Log, Admin: admin})
	if err != nil {
		return err
	}
	go ops.RunBackground(ctx)
	return ops.Serve(ctx)
}
