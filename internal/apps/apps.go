// Package apps is specs 30: custom apps a store makes and partner apps it
// installs, their Admin and Storefront API tokens, the public Admin API
// (versioned, rate limited, scope-checked), webhook subscriptions and
// deliveries, and bulk exports.
package apps

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/functions"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/netsafe"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var (
	ErrNotFound    = errs.NotFound("app_not_found", "App not found.")
	ErrVersion     = errs.Conflict("version_conflict", "This app was changed by someone else. Reload and try again.")
	errUninstalled = errs.Conflict("app_uninstalled", "This app is uninstalled.")
)

// ---------- API versions ----------

// Version is a dated Admin/Storefront API version, supported 12 months.
type Version struct {
	Name     string    `json:"name"`
	Released time.Time `json:"released"`
	Sunset   time.Time `json:"sunset"`
}

var Versions = []Version{
	{Name: "2026-10", Released: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Sunset: time.Date(2027, 10, 1, 0, 0, 0, 0, time.UTC)},
}

// CurrentVersion is the newest stable version.
const CurrentVersion = "2026-10"

// deprecationWindow: the last months of a version announce its end.
const deprecationWindow = 90 * 24 * time.Hour

func VersionOf(name string) (Version, bool) {
	for _, v := range Versions {
		if v.Name == name {
			return v, true
		}
	}
	return Version{}, false
}

// Supported reports whether a version can still be called.
func (v Version) Supported(now time.Time) bool {
	return now.Before(v.Sunset) && !now.Before(v.Released)
}

// Deprecated reports a version in its last 90 days.
func (v Version) Deprecated(now time.Time) bool { return now.After(v.Sunset.Add(-deprecationWindow)) }

func supportedVersions(now time.Time) []string {
	var out []string
	for _, v := range Versions {
		if v.Supported(now) {
			out = append(out, v.Name)
		}
	}
	return out
}

// ---------- service ----------

type Config struct {
	ClientIPSource httpx.ClientIPSource
	AdminURL       string // https://admin.sooquna.com
	APIURL         string // https://api.sooquna.com (public Admin API, OAuth token exchange)
	DocsURL        string // API reference (deprecation Link header)
	StorefrontURL  func(handle string) string
}

// Limits reads plan limits ("api_rate_per_sec").
type Limits interface {
	Limit(ctx context.Context, storeID uuid.UUID, key string) (int64, error)
}

// ResourceFetcher reads a public API resource as a caller (webhook payloads,
// bulk exports): GET path (relative to the API version) with eff's rights.
type ResourceFetcher func(ctx context.Context, eff authz.Effective, path string) (status int, body []byte, err error)

type Service struct {
	cfg      Config
	tdb      *db.TenantDB
	platform *pgxpool.Pool
	rc       redis.Cmdable
	keyring  crypto.Keyring
	jobs     *jobs.Client
	events   outbox.Emitter
	notify   *notify.Service
	stores   *tenancy.Resolver
	limits   Limits
	limiter  *ratelimit.Limiter
	storage  *storage.Store
	http     *netsafe.Client
	fetch    ResourceFetcher
	dest     *destinations // EventBridge and Pub/Sub (specs-v2/67)
	gqlBulk  *graphqlBulk  // GraphQL bulk queries (specs-v2/56)
	vthemes  versionThemes // app versions' theme extensions (specs-v2/43)
	// App functions (specs-v2/43 §4): the WebAssembly runtime, loaded
	// modules, and when each failing function was last logged.
	fnOnce    sync.Once
	fnRuntime *functions.Runtime
	fns       fnCache
	runLogMu  sync.Mutex
	runLogged map[string]time.Time
	// pixelsChanged tells analytics a store's app pixels changed.
	pixelsChanged func(ctx context.Context, storeID uuid.UUID)
	// bill issues the monthly apps bill and tells us when it's paid (43 §6).
	bill *billing.Service
	// allowPrivate lets tests deliver to local servers.
	allowPrivate bool
	testTLS      *tls.Config
	log          *slog.Logger
	now          func() time.Time
}

func NewService(cfg Config, tdb *db.TenantDB, platform *pgxpool.Pool, rc redis.Cmdable, kr crypto.Keyring, jc *jobs.Client, n *notify.Service,
	stores *tenancy.Resolver, limits Limits, limiter *ratelimit.Limiter, st *storage.Store, log *slog.Logger) *Service {
	if cfg.DocsURL == "" {
		cfg.DocsURL = "https://sooquna.com/docs/api"
	}
	return &Service{cfg: cfg, tdb: tdb, platform: platform, rc: rc, keyring: kr, jobs: jc, events: outbox.Emitter{Jobs: jc}, notify: n,
		stores: stores, limits: limits, limiter: limiter, storage: st, http: netsafe.New(netsafe.Options{Timeout: 5 * time.Second, NoRedirects: true}),
		log: log, now: time.Now}
}

// SetFetcher connects the public API router (webhook payloads, bulk exports).
func (s *Service) SetFetcher(f ResourceFetcher) { s.fetch = f }

// AllowPrivateEndpoints lets webhooks reach local servers (tests only).
func (s *Service) AllowPrivateEndpoints(tlsConf *tls.Config) {
	s.allowPrivate, s.testTLS = true, tlsConf
	s.http = netsafe.New(netsafe.Options{Timeout: 5 * time.Second, NoRedirects: true, AllowPrivate: true, AnyPort: true, TLS: tlsConf})
}

// SetStorage replaces where bulk exports go (tests).
func (s *Service) SetStorage(st *storage.Store) { s.storage = st }

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

func (s *Service) forStore(ctx context.Context, storeID uuid.UUID) (context.Context, error) {
	if sc, ok := tenancy.FromContext(ctx); ok && sc.ID == storeID {
		return ctx, nil
	}
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, err
	}
	return tenancy.NewContext(ctx, sc), nil
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// ---------- secrets and tokens ----------

const (
	PrefixAdmin      = "sooquna_at_"
	PrefixStorefront = "sooquna_sf_"
	prefixClientID   = "sooquna_ci_"
	prefixSecret     = "sooquna_cs_" //nolint:gosec // G101: a token prefix, not a credential
	base62           = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

func random62(n int) string {
	var b strings.Builder
	max := big.NewInt(int64(len(base62)))
	for range n {
		x, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic(err) // the system's randomness failed
		}
		b.WriteByte(base62[x.Int64()])
	}
	return b.String()
}

// HashToken is how tokens are stored and looked up.
func HashToken(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

func (s *Service) seal(secret string, id uuid.UUID) ([]byte, error) {
	return s.keyring.Encrypt([]byte(secret), id[:])
}

func (s *Service) open(enc []byte, id uuid.UUID) (string, error) {
	b, err := s.keyring.Decrypt(enc, id[:])
	return string(b), err
}

// ---------- apps ----------

type Token struct {
	ID         uuid.UUID  `json:"id"`
	Kind       string     `json:"kind"`
	Prefix     string     `json:"prefix"`
	Last4      string     `json:"last4"`
	Scopes     []string   `json:"scopes"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	// Value is set only in the response that created it.
	Value string `json:"value,omitempty"`
}

type App struct {
	ID             uuid.UUID  `json:"id"`
	Kind           string     `json:"kind"` // custom | partner
	PartnerAppID   *uuid.UUID `json:"partner_app_id,omitempty"`
	Name           string     `json:"name"`
	DeveloperEmail string     `json:"developer_email"`
	Scopes         []string   `json:"scopes"`
	APIVersion     string     `json:"api_version"`
	ClientID       string     `json:"client_id"`
	Status         string     `json:"status"`
	InstalledAt    time.Time  `json:"installed_at"`
	UninstalledAt  *time.Time `json:"uninstalled_at"`
	CreatedBy      string     `json:"created_by"`
	CreatedAt      time.Time  `json:"created_at"`
	Version        int        `json:"version"`
	Tokens         []Token    `json:"tokens"`
	Webhooks       int        `json:"webhooks"`
}

type AppInput struct {
	Name           string   `json:"name"`
	DeveloperEmail string   `json:"developer_email"`
	Scopes         []string `json:"scopes"`
	APIVersion     string   `json:"api_version"`
	Version        int      `json:"version"`
}

func cleanScopes(in []string) ([]string, error) {
	valid := authz.ScopeKeys()
	out := []string{}
	for _, sc := range in {
		sc = strings.TrimSpace(sc)
		if !slices.Contains(valid, sc) {
			return nil, fieldErr("scopes", "invalid_scope", "Unknown scope "+sc+".")
		}
		if !slices.Contains(out, sc) {
			out = append(out, sc)
		}
	}
	// write_x already includes read_x.
	out = slices.DeleteFunc(out, func(sc string) bool {
		return strings.HasPrefix(sc, "read_") && slices.Contains(out, "write_"+strings.TrimPrefix(sc, "read_"))
	})
	slices.Sort(out)
	return out, nil
}

func (in *AppInput) validate() error {
	in.Name = strings.TrimSpace(in.Name)
	in.DeveloperEmail = strings.ToLower(strings.TrimSpace(in.DeveloperEmail))
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 100 {
		return fieldErr("name", "invalid", "Enter a name up to 100 characters.")
	}
	if in.DeveloperEmail != "" && !strings.Contains(in.DeveloperEmail, "@") {
		return fieldErr("developer_email", "invalid", "Enter a valid email.")
	}
	if in.APIVersion == "" {
		in.APIVersion = CurrentVersion
	}
	if v, ok := VersionOf(in.APIVersion); !ok || !v.Supported(time.Now()) {
		return fieldErr("api_version", "invalid", "Choose a supported API version.")
	}
	var err error
	in.Scopes, err = cleanScopes(in.Scopes)
	return err
}

const appCols = `a.id, a.kind, a.partner_app_id, a.name, coalesce(a.developer_email::text, ''), a.scopes, a.api_version, a.client_id, a.status,
	a.installed_at, a.uninstalled_at, a.created_by, a.created_at, a.version,
	(SELECT count(*) FROM webhook_subscriptions w WHERE w.store_id = a.store_id AND w.app_id = a.id)`

func scanApp(r pgx.CollectableRow) (App, error) {
	var a App
	err := r.Scan(&a.ID, &a.Kind, &a.PartnerAppID, &a.Name, &a.DeveloperEmail, &a.Scopes, &a.APIVersion, &a.ClientID, &a.Status, &a.InstalledAt,
		&a.UninstalledAt, &a.CreatedBy, &a.CreatedAt, &a.Version, &a.Webhooks)
	return a, err
}

func (s *Service) tokens(ctx context.Context, tx db.TenantTx, appIDs []uuid.UUID) (map[uuid.UUID][]Token, error) {
	rows, err := tx.Query(ctx, `SELECT app_id, id, kind, prefix, last4, scopes, created_by, created_at, last_used_at, revoked_at
		FROM api_tokens WHERE app_id = ANY($1) ORDER BY created_at DESC`, appIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID][]Token{}
	for rows.Next() {
		var app uuid.UUID
		var t Token
		if err := rows.Scan(&app, &t.ID, &t.Kind, &t.Prefix, &t.Last4, &t.Scopes, &t.CreatedBy, &t.CreatedAt, &t.LastUsedAt, &t.RevokedAt); err != nil {
			return nil, err
		}
		out[app] = append(out[app], t)
	}
	return out, rows.Err()
}

func (s *Service) Apps(ctx context.Context) ([]App, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return nil, err
	}
	var out []App
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+appCols+` FROM apps a ORDER BY a.status, a.created_at DESC`)
		if err != nil {
			return err
		}
		if out, err = pgx.CollectRows(rows, scanApp); err != nil {
			return err
		}
		idList := make([]uuid.UUID, len(out))
		for i, a := range out {
			idList[i] = a.ID
		}
		toks, err := s.tokens(ctx, tx, idList)
		for i := range out {
			out[i].Tokens = nonNilTokens(toks[out[i].ID])
		}
		return err
	})
	if out == nil {
		out = []App{}
	}
	return out, err
}

func nonNilTokens(t []Token) []Token {
	if t == nil {
		return []Token{}
	}
	return t
}

func (s *Service) appIn(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (App, error) {
	q := `SELECT ` + appCols + ` FROM apps a WHERE a.id = $1`
	if lock {
		q += ` FOR UPDATE OF a`
	}
	rows, err := tx.Query(ctx, q, id)
	if err != nil {
		return App{}, err
	}
	a, err := pgx.CollectExactlyOneRow(rows, scanApp)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	toks, err := s.tokens(ctx, tx, []uuid.UUID{id})
	a.Tokens = nonNilTokens(toks[id])
	return a, err
}

func (s *Service) App(ctx context.Context, id uuid.UUID) (App, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return App{}, err
	}
	var a App
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		a, err = s.appIn(ctx, tx, id, false)
		return err
	})
	return a, err
}

// CreateCustomApp makes a custom app with its Admin API token (returned once).
func (s *Service) CreateCustomApp(ctx context.Context, in AppInput) (App, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return App{}, err
	}
	if err := in.validate(); err != nil {
		return App{}, err
	}
	var a App
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM apps WHERE kind = 'custom' AND status = 'active'`).Scan(&n); err != nil {
			return err
		}
		if n >= 50 {
			return fieldErr("name", "too_many", "A store can have up to 50 custom apps.")
		}
		id := ids.New()
		secret, err := s.seal(prefixSecret+random62(40), id)
		if err != nil {
			return err
		}
		var email *string
		if in.DeveloperEmail != "" {
			email = &in.DeveloperEmail
		}
		if _, err := tx.Exec(ctx, `INSERT INTO apps (store_id, id, kind, name, developer_email, scopes, api_version, client_id, client_secret_enc, created_by)
			VALUES ($1, $2, 'custom', $3, $4, $5, $6, $7, $8, $9)`, tx.StoreID(), id, in.Name, email, in.Scopes, in.APIVersion,
			prefixClientID+random62(24), secret, audit.ActorFrom(ctx).Name); err != nil {
			return err
		}
		tok, err := s.issueToken(ctx, tx, id, "admin", in.Scopes)
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "app.created", ResourceType: "app", ResourceID: id.String(),
			Metadata: map[string]any{"name": in.Name, "scopes": in.Scopes}}); err != nil {
			return err
		}
		if a, err = s.appIn(ctx, tx, id, false); err != nil {
			return err
		}
		for i := range a.Tokens {
			if a.Tokens[i].ID == tok.ID {
				a.Tokens[i].Value = tok.Value
			}
		}
		return nil
	})
	return a, err
}

// issueToken creates a token (the value is only in the result).
func (s *Service) issueToken(ctx context.Context, tx db.TenantTx, appID uuid.UUID, kind string, scopes []string) (Token, error) {
	prefix := PrefixAdmin
	if kind == "storefront" {
		prefix, scopes = PrefixStorefront, []string{}
	}
	value := prefix + random62(40)
	t := Token{ID: ids.New(), Kind: kind, Prefix: prefix, Last4: value[len(value)-4:], Scopes: scopes, CreatedBy: audit.ActorFrom(ctx).Name,
		CreatedAt: s.now(), Value: value}
	_, err := tx.Exec(ctx, `INSERT INTO api_tokens (store_id, id, app_id, kind, prefix, token_hash, last4, scopes, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, tx.StoreID(), t.ID, appID, kind, prefix, HashToken(value), t.Last4, scopes, t.CreatedBy)
	return t, err
}

// UpdateApp changes a custom app (its tokens follow the new scopes).
func (s *Service) UpdateApp(ctx context.Context, id uuid.UUID, in AppInput) (App, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return App{}, err
	}
	if err := in.validate(); err != nil {
		return App{}, err
	}
	var a App
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.appIn(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrVersion
		}
		if cur.Status != "active" {
			return errUninstalled
		}
		if cur.Kind != "custom" {
			// partner apps: only their API version is the store's choice
			in.Name, in.Scopes = cur.Name, cur.Scopes
		}
		var email *string
		if in.DeveloperEmail != "" {
			email = &in.DeveloperEmail
		}
		if _, err := tx.Exec(ctx, `UPDATE apps SET name = $2, developer_email = $3, scopes = $4, api_version = $5, version = version + 1 WHERE id = $1`,
			id, in.Name, email, in.Scopes, in.APIVersion); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE api_tokens SET scopes = $2 WHERE app_id = $1 AND kind = 'admin' AND revoked_at IS NULL`, id, in.Scopes); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "app.updated", ResourceType: "app", ResourceID: id.String(),
			Changes: map[string]audit.Change{"scopes": {From: cur.Scopes, To: in.Scopes}}}); err != nil {
			return err
		}
		a, err = s.appIn(ctx, tx, id, false)
		return err
	})
	return a, err
}

// IssueToken makes a new token for an app (admin: optionally revoking the
// others, a rotation).
func (s *Service) IssueToken(ctx context.Context, appID uuid.UUID, kind string, revokeOthers bool) (Token, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return Token{}, err
	}
	if kind != "admin" && kind != "storefront" {
		return Token{}, fieldErr("kind", "invalid", "Choose admin or storefront.")
	}
	var t Token
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		a, err := s.appIn(ctx, tx, appID, true)
		if err != nil {
			return err
		}
		if a.Status != "active" {
			return errUninstalled
		}
		if a.Kind != "custom" && kind == "admin" {
			return errs.Conflict("partner_app_token", "Partner apps get their token when they're installed.")
		}
		if revokeOthers {
			if _, err := tx.Exec(ctx, `UPDATE api_tokens SET revoked_at = now() WHERE app_id = $1 AND kind = $2 AND revoked_at IS NULL`, appID, kind); err != nil {
				return err
			}
		}
		if t, err = s.issueToken(ctx, tx, appID, kind, a.Scopes); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "app.token_created", ResourceType: "app", ResourceID: appID.String(),
			Metadata: map[string]any{"kind": kind, "last4": t.Last4, "rotated": revokeOthers}})
	})
	return t, err
}

func (s *Service) RevokeToken(ctx context.Context, appID, tokenID uuid.UUID) error {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE api_tokens SET revoked_at = now() WHERE app_id = $1 AND id = $2 AND revoked_at IS NULL`, appID, tokenID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "app.token_revoked", ResourceType: "app", ResourceID: appID.String(),
			Metadata: map[string]any{"token_id": tokenID}})
	})
}

// Credentials are the app's client id and secret (signs its webhooks).
type Credentials struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

// Secret reveals a custom app's client secret (step-up, audited).
func (s *Service) Secret(ctx context.Context, appID uuid.UUID, rotate bool) (Credentials, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return Credentials{}, err
	}
	var c Credentials
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var kind string
		var enc []byte
		err := tx.QueryRow(ctx, `SELECT kind, client_id, client_secret_enc FROM apps WHERE id = $1 FOR UPDATE`, appID).Scan(&kind, &c.ClientID, &enc)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if kind != "custom" {
			return errs.Conflict("partner_app_secret", "The partner who built this app holds its secret.")
		}
		if rotate {
			c.ClientSecret = prefixSecret + random62(40)
			if enc, err = s.seal(c.ClientSecret, appID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE apps SET client_secret_enc = $2, version = version + 1 WHERE id = $1`, appID, enc); err != nil {
				return err
			}
		} else if c.ClientSecret, err = s.open(enc, appID); err != nil {
			return err
		}
		action := "app.secret_revealed"
		if rotate {
			action = "app.secret_rotated"
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "app", ResourceID: appID.String()})
	})
	return c, err
}

// Uninstall revokes an app: tokens stop working, its webhooks stop after
// app/uninstalled is sent to it.
func (s *Service) Uninstall(ctx context.Context, appID uuid.UUID) error {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return err
	}
	defer s.bumpStorefront(ctx, current(ctx).ID) // its blocks and embeds leave the storefront
	return s.inStore(ctx, func(tx db.TenantTx) error {
		a, err := s.appIn(ctx, tx, appID, true)
		if err != nil {
			return err
		}
		if a.Status != "active" {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE apps SET status = 'uninstalled', uninstalled_at = now(), version = version + 1 WHERE id = $1`, appID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE api_tokens SET revoked_at = coalesce(revoked_at, now()) WHERE app_id = $1`, appID); err != nil {
			return err
		}
		// Its plans and usage stop at the day (billed in arrears, so prorated).
		if err := endCharges(ctx, tx, appID); err != nil {
			return err
		}
		if err := s.queueUninstalled(ctx, tx, a); err != nil {
			return err
		}
		if err := s.queueShopRedact(ctx, tx, a); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE webhook_subscriptions SET status = 'disabled', disabled_at = now() WHERE app_id = $1 AND topic NOT IN ('app/uninstalled', 'shop/redact')`,
			appID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "app.uninstalled", ResourceType: "app", ResourceID: appID.String(),
			Metadata: map[string]any{"name": a.Name}})
	})
}
