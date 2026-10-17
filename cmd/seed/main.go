// Command seed fills a development database with realistic stores
// (specs 32 §4): known dev users, provisioned stores with sample products,
// customers, orders, discounts and content, made through the real services
// so every invariant holds. --load-test bulk-loads large stores with COPY.
// It refuses to run in production or against a non-local database.
//
//	go run ./cmd/seed                                     one fashion store
//	go run ./cmd/seed --stores 4 --industry mixed         one store per industry
//	go run ./cmd/seed --stores 2 --products-per-store 60 --orders-per-store 200
//	go run ./cmd/seed --load-test --stores 1000 --products-per-store 1000 --orders-per-store 5000
//
// Logins (dev only): owner@sooquna.test, staff@sooquna.test,
// partner@sooquna.test, all with the password printed at the end.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/sooquna/sooquna/internal/app"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/media/mediaproc"
	"github.com/sooquna/sooquna/internal/partner"
	"github.com/sooquna/sooquna/internal/platform/boot"
	"github.com/sooquna/sooquna/internal/platform/config"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/sample"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type cfg struct {
	config.Common
	App            app.Config
	AccountsURL    string `env:"ACCOUNTS_URL,required"`
	WebAuthnRPID   string `env:"WEBAUTHN_RP_ID,required"`
	EncryptionKeys string `env:"ENCRYPTION_KEYS,required"`
	Argon2         identity.Argon2Params
	Storage        storage.Config
}

type flags struct {
	stores, products, orders, customers  int
	industry, locales, country, password string
	seed                                 uint64
	withThemes, loadTest, noImages       bool
	allowHost                            string
	days                                 int
}

func main() {
	var f flags
	flag.IntVar(&f.stores, "stores", 1, "stores to create")
	flag.IntVar(&f.products, "products-per-store", 0, "products per store (0: the industry's sample set)")
	flag.IntVar(&f.orders, "orders-per-store", 40, "orders per store")
	flag.IntVar(&f.customers, "customers-per-store", 25, "customers per store")
	flag.IntVar(&f.days, "days", 60, "spread orders over this many days")
	flag.StringVar(&f.industry, "industry", "fashion", "fashion | electronics | grocery | beauty | mixed (cycles)")
	flag.StringVar(&f.locales, "locale", "en,ar", "store languages; the first is primary")
	flag.StringVar(&f.country, "country", "QA", "store country (ISO code)")
	flag.Uint64Var(&f.seed, "seed", 42, "random seed (same seed, same data)")
	flag.BoolVar(&f.withThemes, "with-themes", false, "also add every library theme to each store")
	flag.BoolVar(&f.loadTest, "load-test", false, "bulk-load with COPY (millions of rows; skips pictures and report facts)")
	flag.BoolVar(&f.noImages, "no-images", false, "skip product pictures")
	flag.StringVar(&f.password, "password", "sooquna-dev-pass", "password for the dev users")
	flag.StringVar(&f.allowHost, "allow-db-host", "", "a non-local database host you confirm is a dev/staging database")
	flag.Parse()
	if err := run(f); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

// guard refuses production: the environment, and any database that isn't
// local unless named on the command line (and never in production).
func guard(c cfg, f flags) error {
	if c.Env == config.EnvProduction {
		return errors.New("refusing to seed: SOOQUNA_ENV is production")
	}
	for _, dsn := range []string{c.DatabaseURL, c.PlatformDatabaseURL} {
		if dsn == "" {
			continue
		}
		u, err := url.Parse(dsn)
		if err != nil {
			return fmt.Errorf("database URL: %w", err)
		}
		host := u.Hostname()
		if localHost(host) || (f.allowHost != "" && host == f.allowHost) {
			continue
		}
		return fmt.Errorf("refusing to seed %q: not a local database (pass --allow-db-host %s if it is a dev or staging database)", host, host)
	}
	return nil
}

func localHost(h string) bool {
	if h == "localhost" || h == "postgres" || h == "db" || h == "host.docker.internal" ||
		strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".test") || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func run(f flags) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c, err := config.Load[cfg]()
	if err != nil {
		return err
	}
	if err := guard(c, f); err != nil {
		return err
	}
	b, err := boot.Start(ctx, "seed", c.Common, db.Options{StatementTimeout: 10 * time.Minute})
	if err != nil {
		return err
	}
	defer b.Close(context.WithoutCancel(ctx))
	keyring, err := crypto.ParseKeyring(c.EncryptionKeys)
	if err != nil {
		return err
	}
	jc, err := jobs.NewInsertClient(b.DB, b.Log)
	if err != nil {
		return err
	}
	platform := b.Platform.Pool()
	ids, err := identity.New(identity.Config{AccountsURL: c.AccountsURL, Argon2: c.Argon2, WebAuthnRPID: c.WebAuthnRPID,
		WebAuthnOrigins: []string{c.AccountsURL}}, identity.Deps{DB: b.Platform, Cache: b.Cache, Jobs: jc,
		Audit: audit.PlatformRecorder{Pool: platform, Log: b.Log}, Keyring: keyring, Log: b.Log})
	if err != nil {
		return err
	}
	resolver := tenancy.NewResolver(b.DB, b.Cache, b.Log)
	svc := app.Build(c.App, app.Deps{Platform: platform, Tenant: b.Tenant, Cache: b.Cache, Jobs: jc, Identity: ids, Resolver: resolver,
		Storage: storage.New(c.Storage), Argon2: c.Argon2, Keyring: keyring, Log: b.Log})
	if !f.noImages && !f.loadTest {
		if err := mediaproc.StartVips(); err != nil {
			return fmt.Errorf("pictures need libvips (or pass --no-images): %w", err)
		}
		svc.Sample.SetRasterizer(func(svg []byte) ([]byte, error) { return mediaproc.RasterizeSVG(svg, 86) })
	}

	s := &seeder{f: f, svc: svc, ids: ids, b: b, resolver: resolver, log: b.Log}
	owner, err := s.user(ctx, "owner@sooquna.test", "Dana Owner", "merchant")
	if err != nil {
		return err
	}
	staff, err := s.user(ctx, "staff@sooquna.test", "Sami Staff", "merchant")
	if err != nil {
		return err
	}
	partnerUser, err := s.user(ctx, "partner@sooquna.test", "Paola Partner", "partner")
	if err != nil {
		return err
	}

	if f.loadTest {
		if f.orders == 40 {
			f.orders, s.f.orders = 5000, 5000
		}
		return s.loadTest(ctx, owner, staff)
	}
	start := time.Now()
	var made []store.Created
	for i := 0; i < f.stores; i++ {
		industry := f.industry
		if industry == "mixed" {
			industry = sample.Industries[i%len(sample.Industries)]
		}
		cr, err := s.store(ctx, owner, i, industry)
		if err != nil {
			return fmt.Errorf("store %d: %w", i+1, err)
		}
		if err := s.addStaff(ctx, cr.StoreID, staff.ID); err != nil {
			return err
		}
		_, err = svc.Sample.SeedNow(ctx, cr.StoreID, sample.KindDeveloper, sample.Options{Industry: industry, Products: f.products,
			Customers: f.customers, Orders: f.orders, Days: f.days, Seed: f.seed + uint64(i), NoImages: f.noImages}) //nolint:gosec // i >= 0
		if err != nil {
			return fmt.Errorf("store %s: %w", cr.Handle, err)
		}
		made = append(made, cr)
		fmt.Printf("  %-28s %-12s %s\n", cr.Handle, industry, svc.Stores.StorefrontURL(cr.Handle))
	}
	// A partner with a development store.
	if err := s.partnerStore(ctx, partnerUser); err != nil {
		b.Log.Warn("partner development store", slog.Any("error", err))
	}
	fmt.Printf("\nSeeded %d store(s) in %s.\n", len(made), time.Since(start).Round(time.Second))
	fmt.Printf("Admin: %s   logins: owner@sooquna.test, staff@sooquna.test, partner@sooquna.test / %s\n", c.App.AdminURL, f.password)
	if !f.noImages {
		fmt.Println("Pictures finish processing in the worker (make dev runs it).")
	}
	return nil
}

type seeder struct {
	f        flags
	svc      *app.Services
	ids      *identity.Service
	b        *boot.Base
	resolver *tenancy.Resolver
	log      *slog.Logger
}

// user returns a verified dev user, creating it once.
func (s *seeder) user(ctx context.Context, email, name, kind string) (identity.User, error) {
	u, err := s.ids.UserByEmail(ctx, email)
	if err != nil {
		res, serr := s.ids.Signup(ctx, identity.SignupInput{Email: email, Password: s.f.password, Name: name},
			identity.Client{IP: netip.MustParseAddr("127.0.0.1")})
		if serr != nil {
			return u, fmt.Errorf("dev user %s: %w", email, serr)
		}
		u = res.User
	}
	if _, err := s.b.Platform.Pool().Exec(ctx, `UPDATE users SET email_verified_at = coalesce(email_verified_at, now()) WHERE id = $1`, u.ID); err != nil {
		return u, err
	}
	if _, err := s.svc.Partner.Onboard(ctx, u.ID, onboarding(kind, name, s.f.country), netip.MustParseAddr("127.0.0.1")); err != nil &&
		!strings.Contains(err.Error(), "already") {
		s.log.Debug("onboarding", slog.String("user", email), slog.Any("error", err))
	}
	return s.ids.UserByEmail(ctx, email)
}

func onboarding(kind, name, country string) partner.OnboardingInput {
	in := partner.OnboardingInput{Type: kind, Name: name, Country: country, Locale: "en"}
	if kind == "partner" {
		in.Partner = &struct {
			Company         string   `json:"company"`
			Website         string   `json:"website"`
			Services        []string `json:"services"`
			TeamSize        string   `json:"team_size"`
			AcceptAgreement bool     `json:"accept_agreement"`
		}{Company: "Dev Agency", Website: "https://agency.example.com", Services: []string{"store_setup"}, TeamSize: "2-10", AcceptAgreement: true}
	}
	return in
}

// store creates and fully provisions one store (the real wizard path).
func (s *seeder) store(ctx context.Context, owner identity.User, i int, industry string) (store.Created, error) {
	locales := strings.Split(s.f.locales, ",")
	name := fmt.Sprintf("%s Dev %d", strings.ToUpper(industry[:1])+industry[1:], i+1)
	if s.f.loadTest {
		name = fmt.Sprintf("Load %d", i+1)
	}
	cr, err := s.svc.Stores.Create(ctx, owner, store.CreateInput{Name: name, Country: s.f.country, Locales: locales, Industry: industry, Plan: "grow"})
	if err != nil {
		return cr, err
	}
	w := &store.ProvisionWorker{Store: s.svc.Stores}
	for attempt := 1; attempt <= 3; attempt++ {
		if err = w.Work(ctx, &river.Job[store.ProvisionArgs]{JobRow: &rivertype.JobRow{Attempt: attempt},
			Args: store.ProvisionArgs{Store: jobs.Store{ID: cr.StoreID}}}); err == nil {
			break
		}
	}
	if err != nil {
		return cr, fmt.Errorf("provisioning: %w", err)
	}
	// Dev stores are on an active plan: the 3-trials-per-owner rule is for
	// real signups, not for a seeded database.
	if err := pgx.BeginFunc(ctx, s.b.Platform.Pool(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'active', trial_ends_at = NULL, current_period_start = now(),
			current_period_end = now() + interval '30 days' WHERE store_id = $1 AND status = 'trialing'`, cr.StoreID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE stores SET status = 'active' WHERE id = $1 AND status = 'trial'`, cr.StoreID)
		return err
	}); err != nil {
		return cr, err
	}
	if err := s.resolver.InvalidateStore(ctx, cr.StoreID); err != nil {
		return cr, err
	}
	if s.f.withThemes {
		if err := s.addThemes(ctx, cr.StoreID); err != nil {
			return cr, err
		}
	}
	return cr, nil
}

func (s *seeder) ownerCtx(ctx context.Context, storeID uuid.UUID) (context.Context, error) {
	sc, err := s.resolver.ByID(ctx, storeID)
	if err != nil {
		return ctx, err
	}
	eff := authz.Effective{StoreID: storeID, Kind: "system", ActorName: "Seeder", Permissions: authz.All()}
	return tenancy.NewContext(audit.WithActor(authz.WithEffective(ctx, eff), audit.Actor{Type: "system", Name: "Seeder"}), sc), nil
}

func (s *seeder) addThemes(ctx context.Context, storeID uuid.UUID) error {
	ctx, err := s.ownerCtx(ctx, storeID)
	if err != nil {
		return err
	}
	lib, err := s.svc.Themes.Library(ctx)
	if err != nil {
		return err
	}
	have, err := s.svc.Themes.List(ctx)
	if err != nil {
		return err
	}
	for _, t := range lib {
		dup := false
		for _, h := range have {
			if h.Name == t.Name {
				dup = true
			}
		}
		if !dup {
			if _, err := s.svc.Themes.AddFromLibrary(ctx, t.Key); err != nil {
				return fmt.Errorf("theme %s: %w", t.Key, err)
			}
		}
	}
	return nil
}

// addStaff gives the staff user the order-fulfilment role in a store.
func (s *seeder) addStaff(ctx context.Context, storeID, userID uuid.UUID) error {
	return s.b.Tenant.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO store_members (store_id, user_id, kind, role_key, status, accepted_at)
			VALUES ($1, $2, 'staff', 'orders_fulfilment', 'active', now()) ON CONFLICT DO NOTHING`, storeID, userID)
		return err
	})
}

func (s *seeder) partnerStore(ctx context.Context, u identity.User) error {
	var org uuid.UUID
	if err := s.b.Platform.Pool().QueryRow(ctx, `SELECT o.id FROM organizations o JOIN organization_members m ON m.org_id = o.id
		WHERE m.user_id = $1 AND o.type = 'partner' LIMIT 1`, u.ID).Scan(&org); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("the partner user has no partner organization")
		}
		return err
	}
	cr, err := s.svc.Partner.CreateDevStore(ctx, u, org, store.CreateInput{Name: "Partner Dev Store", Country: s.f.country,
		Locales: strings.Split(s.f.locales, ",")})
	if err != nil {
		return err
	}
	w := &store.ProvisionWorker{Store: s.svc.Stores}
	return w.Work(ctx, &river.Job[store.ProvisionArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: store.ProvisionArgs{Store: jobs.Store{ID: cr.StoreID}}})
}
