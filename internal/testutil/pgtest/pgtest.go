// Package pgtest gives integration tests a real, fully migrated Postgres.
//
// One container is started per test binary (package). Migrations run once into a
// template database; each New(t) clones the template, which takes milliseconds, so
// every test gets an isolated database. Ryuk removes the container when the test
// process exits.
package pgtest

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	sooqunadb "github.com/sooquna/sooquna/db"
	"github.com/sooquna/sooquna/internal/platform/db/migrate"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
	"github.com/sooquna/sooquna/themes"
)

// Image matches production (managed Postgres 18) and deploy/compose.
const Image = "postgres:18-alpine"

const templateDB = "sooquna_template"

// DB holds connection URLs for one isolated test database, one per role.
type DB struct {
	Name        string
	OwnerURL    string // sooquna_owner (migrations, BYPASSRLS)
	AppURL      string // sooquna_app (RLS enforced)
	PlatformURL string // sooquna_platform (BYPASSRLS)
}

var (
	once     sync.Once
	baseURL  *url.URL // superuser URL to the container
	startErr error
	counter  atomic.Int64
)

// New returns a fresh migrated database for this test, dropped at cleanup.
func New(t testing.TB) *DB {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: skipped with -short")
	}
	once.Do(func() { startErr = start() })
	if startErr != nil {
		t.Fatalf("pgtest: %v", startErr)
	}

	ctx := context.Background()
	name := fmt.Sprintf("test_%d_%d", time.Now().UnixNano()%1e6, counter.Add(1))
	if err := superExec(ctx, "postgres",
		fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s OWNER sooquna_owner", name, templateDB)); err != nil {
		t.Fatalf("pgtest: clone template: %v", err)
	}
	t.Cleanup(func() {
		_ = superExec(context.Background(), "postgres", fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", name))
	})
	return &DB{
		Name:        name,
		OwnerURL:    roleURL("sooquna_owner", name),
		AppURL:      roleURL("sooquna_app", name),
		PlatformURL: roleURL("sooquna_platform", name),
	}
}

func start() error {
	ctx := context.Background()
	ctr, err := postgres.Run(ctx, Image,
		postgres.WithDatabase("postgres"),
		postgres.WithUsername("postgres"),
		postgres.WithPassword("postgres"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(90*time.Second)),
	)
	if err != nil {
		return fmt.Errorf("start container: %w", err)
	}
	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return err
	}
	if baseURL, err = url.Parse(dsn); err != nil {
		return err
	}

	if err := superExec(ctx, "postgres", sooqunadb.RolesSQL); err != nil {
		return fmt.Errorf("create roles: %w", err)
	}
	if err := superExec(ctx, "postgres", "CREATE DATABASE "+templateDB+" OWNER sooquna_owner"); err != nil {
		return err
	}
	if err := superExec(ctx, templateDB, "ALTER SCHEMA public OWNER TO sooquna_owner"); err != nil {
		return err
	}

	m, err := migrate.Open(ctx, roleURL("sooquna_owner", templateDB), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		return err
	}
	err = m.Up(ctx)
	_ = m.Close()
	if err != nil {
		return fmt.Errorf("migrate template: %w", err)
	}
	// First-party themes, as `migrate up` loads them.
	conn, err := pgx.Connect(ctx, roleURL("sooquna_owner", templateDB))
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if _, err := themepkg.LoadLibrary(ctx, conn, themes.FS); err != nil {
		return fmt.Errorf("theme library: %w", err)
	}
	return nil
}

func roleURL(role, dbname string) string {
	u := *baseURL
	u.User = url.UserPassword(role, role) // local/test passwords from db/bootstrap/roles.sql
	u.Path = "/" + dbname
	return u.String()
}

func superExec(ctx context.Context, dbname, sql string) error {
	u := *baseURL
	u.Path = "/" + dbname
	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	for _, stmt := range strings.Split(sql, ";") {
		if strings.TrimSpace(stripComments(stmt)) == "" {
			continue
		}
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func stripComments(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}
