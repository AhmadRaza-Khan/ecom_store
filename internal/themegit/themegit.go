// Package themegit keeps themes in sync with GitHub branches (specs-v2/47
// §2). A store links installations of the Sooquna GitHub App (proved to be
// the staff member's by GitHub), then connects a theme to a repository's
// branch, optionally in a folder of a monorepo. From then on:
//
//   - a push to the branch updates the theme (webhook → sync job);
//   - changes made in admin (theme editor, code editor, CLI) are committed
//     to the branch by the App;
//   - a file changed on both sides since they last agreed keeps the
//     repository's version in the theme, and the admin's version goes to a
//     separate branch with a pull request, so nothing is lost and the
//     repository stays the source of truth.
//
// Each connection stores the version of every file both sides last agreed
// on (theme_git_files: its git blob sha and theme sha), so a sync knows
// which side changed without reading contents, and a file the theme refuses
// (say, a Liquid error pushed to the live theme) is retried, never reverted.
package themegit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/github"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
)

// Config: where GitHub sends people and events back.
type Config struct {
	AdminURL      string // https://admin.sooquna.com
	CallbackURL   string // https://api.sooquna.com/public/v1/github/callback
	WebhookSecret string
}

type Service struct {
	gh     *github.App // nil: not set up
	cfg    Config
	tdb    *db.TenantDB
	pool   *pgxpool.Pool // sooquna_platform: webhooks find connections across stores
	rc     redis.Cmdable
	jobs   *jobs.Client
	themes *theme.Service
	stores *tenancy.Resolver
	log    *slog.Logger
}

func NewService(gh *github.App, cfg Config, tdb *db.TenantDB, pool *pgxpool.Pool, rc redis.Cmdable, jc *jobs.Client,
	themes *theme.Service, stores *tenancy.Resolver, log *slog.Logger) *Service {
	return &Service{gh: gh, cfg: cfg, tdb: tdb, pool: pool, rc: rc, jobs: jc, themes: themes, stores: stores, log: log}
}

var (
	ErrNotAvailable  = errs.Invalid("github_not_available", "GitHub isn't set up on this platform yet.")
	ErrNotFound      = errs.NotFound("github_connection_not_found", "This theme isn't connected to GitHub.")
	ErrInstallation  = errs.Invalid("github_installation", "Link this GitHub account to the store first.")
	ErrStateExpired  = errs.Invalid("github_state", "This link has expired. Start again from Storefront › Themes.")
	errBranchMissing = errors.New("the branch no longer exists on GitHub, or the Sooquna app lost access to the repository")
)

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

// Available: the platform has a GitHub App.
func (s *Service) Available() bool { return s != nil && s.gh != nil }

// ---------- installations ----------

type Installation struct {
	ID          int64  `json:"id"`
	Account     string `json:"account"`
	AccountType string `json:"account_type"`
	Suspended   bool   `json:"suspended"`
}

type Status struct {
	Available     bool           `json:"available"`
	App           string         `json:"app,omitempty"` // github.com/apps/<slug>
	Installations []Installation `json:"installations"`
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return Status{}, err
	}
	st := Status{Available: s.Available(), Installations: []Installation{}}
	if !st.Available {
		return st, nil
	}
	st.App = "https://github.com/apps/" + s.gh.Slug()
	list, err := s.installations(ctx)
	st.Installations = list
	return st, err
}

func (s *Service) installations(ctx context.Context) ([]Installation, error) {
	var out []Installation
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT installation_id, account_login, account_type, suspended FROM github_installations ORDER BY account_login`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Installation, error) {
			var in Installation
			return in, r.Scan(&in.ID, &in.Account, &in.AccountType, &in.Suspended)
		})
		return err
	})
	if out == nil {
		out = []Installation{}
	}
	return out, err
}

func (s *Service) hasInstallation(ctx context.Context, tx db.TenantTx, id int64) error {
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM github_installations WHERE installation_id = $1 AND NOT suspended)`, id).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrInstallation
	}
	return nil
}

// Link starts linking GitHub accounts to the store: install the App on an
// account ("install"), or identify yourself to link accounts the App is
// already installed on ("authorize"). Both come back to Callback.
func (s *Service) Link(ctx context.Context, mode string) (string, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return "", err
	}
	if !s.Available() || s.rc == nil {
		return "", ErrNotAvailable
	}
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	state := hex.EncodeToString(b)
	raw, _ := json.Marshal(map[string]string{"store": current(ctx).ID.String(), "actor": audit.ActorFrom(ctx).Name,
		"actor_id": audit.ActorFrom(ctx).ID})
	if err := s.rc.Set(ctx, cache.GlobalKey("github_link", state), raw, 30*time.Minute).Err(); err != nil {
		return "", err
	}
	if mode == "authorize" {
		return s.gh.AuthorizeURL(state, s.cfg.CallbackURL), nil
	}
	return s.gh.InstallURL(state), nil
}

// Callback is where GitHub sends the staff member back. The installations
// linked are only those GitHub says the signed-in GitHub user can access
// (an installation id in the URL alone proves nothing).
func (s *Service) Callback(ctx context.Context, state, code, installationID string) (string, error) {
	back := strings.TrimRight(s.cfg.AdminURL, "/")
	if !s.Available() || s.rc == nil || state == "" {
		return back, ErrStateExpired
	}
	raw, err := s.rc.GetDel(ctx, cache.GlobalKey("github_link", state)).Bytes()
	if err != nil {
		return back, ErrStateExpired
	}
	var st map[string]string
	_ = json.Unmarshal(raw, &st)
	storeID, err := uuid.Parse(st["store"])
	if err != nil {
		return back, ErrStateExpired
	}
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return back, err
	}
	back += "/store/" + url.PathEscape(sc.Handle) + "/storefront/themes"
	if code == "" {
		// Installed without user authorization (the App must ask for it
		// during installation), or cancelled.
		return back + "?github=cancelled", nil
	}
	list, err := s.gh.UserInstallations(ctx, code, s.cfg.CallbackURL)
	if err != nil {
		return back + "?github=error", err
	}
	if installationID != "" {
		want, _ := strconv.ParseInt(installationID, 10, 64)
		list = slices.DeleteFunc(list, func(in github.Installation) bool { return in.ID != want })
		if len(list) == 0 {
			return back + "?github=error", errs.Forbidden("github_installation", "That GitHub installation isn't one your GitHub account can access.")
		}
	}
	if len(list) == 0 {
		return back + "?github=none", nil
	}
	ctx = tenancy.NewContext(ctx, sc)
	ctx = audit.WithActor(ctx, audit.Actor{Type: "user", Name: st["actor"], ID: st["actor_id"]})
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		for _, in := range list {
			if _, err := tx.Exec(ctx, `INSERT INTO github_installations (store_id, installation_id, account_login, account_type, suspended, created_by)
				VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (store_id, installation_id) DO UPDATE SET account_login = $3, account_type = $4, suspended = $5`,
				storeID, in.ID, in.Account.Login, firstNonEmpty(in.Account.Type, "User"), in.SuspendedAt != nil, st["actor"]); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, audit.Entry{Action: "github.installation_linked", ResourceType: "github_installation",
				ResourceID: strconv.FormatInt(in.ID, 10), Metadata: map[string]any{"account": in.Account.Login}}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return back + "?github=error", err
	}
	return back + "?github=linked", nil
}

// Unlink removes a GitHub account from the store; its theme connections end.
func (s *Service) Unlink(ctx context.Context, installationID int64) error {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM github_installations WHERE installation_id = $1`, installationID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrInstallation
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "github.installation_unlinked", ResourceType: "github_installation",
			ResourceID: strconv.FormatInt(installationID, 10)})
	})
}

type Repo struct {
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
}

// Repos the App can access on a linked account.
func (s *Service) Repos(ctx context.Context, installationID int64) ([]Repo, error) {
	if err := s.connectable(ctx, installationID); err != nil {
		return nil, err
	}
	list, err := s.gh.Repos(ctx, installationID)
	if err != nil {
		return nil, githubErr(err)
	}
	out := make([]Repo, 0, len(list))
	for _, r := range list {
		out = append(out, Repo{FullName: r.FullName, Private: r.Private, DefaultBranch: r.DefaultBranch})
	}
	return out, nil
}

func (s *Service) Branches(ctx context.Context, installationID int64, repo string) ([]string, error) {
	if err := s.connectable(ctx, installationID); err != nil {
		return nil, err
	}
	if !repoRe.MatchString(repo) {
		return nil, errs.Invalid("invalid_repo", "Choose a repository.")
	}
	list, err := s.gh.Branches(ctx, installationID, repo)
	return list, githubErr(err)
}

func (s *Service) connectable(ctx context.Context, installationID int64) error {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return err
	}
	if !s.Available() {
		return ErrNotAvailable
	}
	return s.inStore(ctx, func(tx db.TenantTx) error { return s.hasInstallation(ctx, tx, installationID) })
}

// githubErr turns GitHub's answers into messages for the merchant.
func githubErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, github.ErrNotFound):
		return errs.Invalid("github_not_found", "GitHub couldn't find that: check the Sooquna app still has access to the repository.")
	case errors.Is(err, github.ErrNoAccess):
		return errs.Invalid("github_no_access", "The Sooquna GitHub app doesn't have access to that. Change its repository access on GitHub.")
	}
	return err
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// systemIn acts in a store as GitHub sync.
func (s *Service) systemIn(ctx context.Context, storeID uuid.UUID) (context.Context, error) {
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, err
	}
	ctx = tenancy.NewContext(ctx, sc)
	ctx = authz.WithEffective(ctx, authz.Effective{StoreID: storeID, Kind: "system", ActorName: ActorName,
		Permissions: []authz.Permission{authz.ThemesView, authz.ThemesEditCode, authz.ThemesPublish}})
	return audit.WithActor(ctx, audit.Actor{Type: "system", ID: ActorID, Name: ActorName}), nil
}

// ActorName / ActorID mark the theme changes GitHub sync makes (so they
// aren't committed back).
const (
	ActorName = "GitHub"
	ActorID   = "github-sync"
)

func newID() uuid.UUID { return ids.New() }

func errMessage(err error) string {
	var e *errs.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return fmt.Sprint(err)
}
