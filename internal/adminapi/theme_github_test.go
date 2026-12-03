package adminapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/github"
	"github.com/sooquna/sooquna/internal/platform/github/githubtest"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/themegit"
)

const ghSecret = "whsec-test"

// githubSetup points the store's GitHub sync at a fake GitHub.
func (e *env) githubSetup() *githubtest.Server {
	e.t.Helper()
	gh := githubtest.New(e.t)
	app, err := github.New(gh.Config(), gh.Client())
	require.NoError(e.t, err)
	*e.svc.ThemeGit = *themegit.NewService(app, themegit.Config{AdminURL: "https://admin.sooquna.test",
		CallbackURL: "https://api.sooquna.test/public/v1/github/callback", WebhookSecret: ghSecret},
		e.tdb, e.plat, e.rc, e.jobs, e.svc.Themes, e.resolver, e.log)
	e.svc.ThemeGit.Subscribe(e.bus)
	return gh
}

// themeDir reads a bundled theme's files, under a folder.
func themeDir(t *testing.T, key, folder string) map[string]string {
	t.Helper()
	root := filepath.Join("..", "..", "themes", key)
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[folder+filepath.ToSlash(rel)] = string(b)
		return nil
	}))
	return out
}

func (e *env) public(method, path string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(e.t.Context(), method, path, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func (e *env) webhook(event string, payload map[string]any, secret string) int {
	body, _ := json.Marshal(payload)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return e.public(http.MethodPost, "/public/v1/github/webhook", body, map[string]string{
		"X-GitHub-Event": event, "X-Hub-Signature-256": "sha256=" + hex.EncodeToString(m.Sum(nil))}).Code
}

func (e *env) syncJobs() int {
	return e.count(`SELECT count(*) FROM river_job WHERE kind = 'themegit.sync' AND state IN ('available', 'scheduled')`)
}

func (e *env) clearSyncJobs() {
	_, err := e.owner.Exec(context.Background(), `DELETE FROM river_job WHERE kind = 'themegit.sync'`)
	require.NoError(e.t, err)
}

func str(s string) *string { return &s }

func TestThemeGitHub(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := plain(e.ownerID)

	// Off until the platform has a GitHub App.
	status, out := e.do(owner, http.MethodGet, e.store("/github"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, false, out["available"])
	status, _ = e.do(owner, http.MethodPost, e.store("/github/link"), map[string]any{"mode": "install"})
	assert.Equal(t, http.StatusUnprocessableEntity, status)

	gh := e.githubSetup()
	gh.Install(77, "acme")
	gh.Install(88, "someone-else")
	gh.User("code-1", 77)
	gh.User("code-2")
	repo, folder := "acme/shop-theme", "storefront/"
	files := themeDir(t, "sahil", folder)
	files["README.md"] = "# Our theme"
	gh.Repo(77, repo, "main", files)
	gh.Repo(77, "acme/empty", "main", map[string]string{"README.md": "# Empty"})
	gh.Repo(88, "else/theme", "main", files)

	// ---- Linking: only installations GitHub says the user can access.
	status, out = e.do(owner, http.MethodPost, e.store("/github/link"), map[string]any{"mode": "authorize"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	link, err := url.Parse(out["url"].(string))
	require.NoError(t, err)
	assert.Equal(t, "/login/oauth/authorize", link.Path)
	state := link.Query().Get("state")
	callback := func(state, code, inst string) string {
		q := url.Values{"state": {state}, "code": {code}}
		if inst != "" {
			q.Set("installation_id", inst)
		}
		rec := e.public(http.MethodGet, "/public/v1/github/callback?"+q.Encode(), nil, nil)
		require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
		return rec.Header().Get("Location")
	}
	back := "https://admin.sooquna.test/store/shop/storefront/themes"
	assert.Equal(t, back+"?github=error", callback(state, "code-1", "88"), "installation 88 isn't that user's")
	link2 := func(mode string) string {
		_, out := e.do(owner, http.MethodPost, e.store("/github/link"), map[string]any{"mode": mode})
		u, _ := url.Parse(out["url"].(string))
		return u.Query().Get("state")
	}
	assert.Equal(t, back+"?github=none", callback(link2("authorize"), "code-2", ""))
	status, out = e.do(owner, http.MethodPost, e.store("/github/link"), map[string]any{"mode": "install"})
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, out["url"], "/apps/sooquna-test/installations/new?state=")
	state = link2("install")
	assert.Equal(t, back+"?github=linked", callback(state, "code-1", "77"))
	assert.Equal(t, "https://admin.sooquna.test", callback(state, "code-1", "77"), "a state works once")
	assert.Equal(t, 1, e.auditCount("github.installation_linked"))

	status, out = e.do(owner, http.MethodGet, e.store("/github"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, true, out["available"])
	insts := out["installations"].([]any)
	require.Len(t, insts, 1)
	assert.Equal(t, "acme", insts[0].(map[string]any)["account"])

	status, out = e.do(owner, http.MethodGet, e.store("/github/installations/77/repositories"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["data"], 2)
	status, out = e.do(owner, http.MethodGet, e.store("/github/installations/77/branches?repo="+repo), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, []any{"main"}, out["data"])
	status, _ = e.do(owner, http.MethodGet, e.store("/github/installations/88/repositories"), nil)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "not linked to this store")

	// ---- Import: the branch's theme (in a folder) becomes a new theme.
	status, out = e.do(owner, http.MethodPost, e.store("/github/connections"), map[string]any{
		"installation_id": 77, "repo": "acme/empty", "branch": "main"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "no theme there: %v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/github/connections"), map[string]any{
		"installation_id": 77, "repo": repo, "branch": "nope", "path": "storefront"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/github/connections"), map[string]any{
		"installation_id": 77, "repo": "bad repo", "branch": "main"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, conn := e.do(owner, http.MethodPost, e.store("/github/connections"), map[string]any{
		"installation_id": 77, "repo": repo, "branch": "main", "path": "/storefront/"})
	require.Equal(t, http.StatusCreated, status, "%v", conn)
	assert.Equal(t, "storefront", conn["path"])
	assert.Equal(t, "connected", conn["status"])
	assert.Equal(t, "https://github.com/acme/shop-theme/tree/main/storefront", conn["url"])
	themeID := conn["theme_id"].(string)
	connID := uuid.MustParse(conn["id"].(string))
	status, th := e.do(owner, http.MethodGet, e.store("/themes/"+themeID), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "github", th["source"])
	assert.Equal(t, "shop-theme (main)", th["name"])
	file := func(p string) string {
		t.Helper()
		status, out := e.do(owner, http.MethodGet, e.store("/themes/"+themeID+"/file?path="+url.QueryEscape(p)), nil)
		if status != http.StatusOK {
			return "<missing>"
		}
		return out["content"].(string)
	}
	const sec = "sections/announcement-bar.liquid"
	assert.Equal(t, files[folder+sec], file(sec))
	status, _ = e.do(owner, http.MethodPost, e.store("/github/connections"), map[string]any{
		"installation_id": 77, "repo": repo, "branch": "main", "path": "storefront"})
	assert.Equal(t, http.StatusConflict, status, "that folder is connected already")
	status, out = e.do(owner, http.MethodGet, e.store("/themes"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 1, "no theme imported for nothing")

	git := e.svc.ThemeGit
	sync := func() themegit.SyncResult {
		t.Helper()
		res, err := git.Sync(ctx, e.storeID, connID)
		require.NoError(t, err)
		return res
	}
	connection := func() map[string]any {
		_, out := e.do(owner, http.MethodGet, e.store("/themes/"+themeID+"/github"), nil)
		return out
	}

	// Nothing new on either side: one request to GitHub.
	n := gh.RequestCount()
	assert.Equal(t, themegit.SyncResult{}, sync())
	assert.Equal(t, n+1, gh.RequestCount())

	// ---- A push updates the theme; files outside the folder or ignored don't count.
	e.clearSyncJobs()
	gh.Push(repo, "main", map[string]*string{
		folder + sec:                     str("<div>from git</div>"),
		folder + "snippets/note.liquid":  str("note"),
		folder + "snippets/draft.liquid": str("draft"),
		folder + ".sooqunaignore":        str("# local only\nsnippets/draft.liquid\n"),
		"docs/notes.md":                  str("not the theme"),
	})
	require.Equal(t, http.StatusNoContent, e.webhook("push", map[string]any{"ref": "refs/heads/main",
		"installation": map[string]any{"id": 77}, "repository": map[string]any{"full_name": "ACME/shop-theme"}}, ghSecret))
	assert.Equal(t, 1, e.syncJobs(), "the push queued a sync")
	require.Equal(t, http.StatusNoContent, e.webhook("push", map[string]any{"ref": "refs/heads/other",
		"installation": map[string]any{"id": 77}, "repository": map[string]any{"full_name": repo}}, ghSecret))
	assert.Equal(t, 1, e.syncJobs(), "another branch: nothing")
	assert.Equal(t, http.StatusUnauthorized, e.webhook("push", map[string]any{}, "wrong"))

	// The job does the sync (one at a time per connection).
	worker := &themegit.SyncWorker{Git: git}
	job := &river.Job[themegit.SyncArgs]{Args: themegit.SyncArgs{Connection: connID, Store: jobs.Store{ID: e.storeID}}}
	var snooze *river.JobSnoozeError
	require.ErrorAs(t, worker.Work(ctx, job), &snooze, "its own writes changed the theme: one more look")
	require.NoError(t, worker.Work(ctx, job))
	assert.Equal(t, "<div>from git</div>", file(sec))
	assert.Equal(t, "note", file("snippets/note.liquid"))
	assert.Equal(t, "<missing>", file("snippets/draft.liquid"), "ignored")
	assert.Equal(t, "<missing>", file(".sooqunaignore"))
	e.clearSyncJobs()
	e.drainEvents()
	assert.Equal(t, 0, e.syncJobs(), "GitHub sync's own changes aren't committed back")
	assert.Equal(t, themegit.SyncResult{}, sync())

	// ---- An admin edit is committed to the branch.
	status, out = e.do(owner, http.MethodPut, e.store("/themes/"+themeID+"/file"), map[string]any{"path": sec, "content": "<div>from admin</div>"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	assert.Equal(t, 1, e.syncJobs(), "the edit queued a sync")
	res := sync()
	assert.Equal(t, 1, res.ToRepo)
	got, _ := gh.File(repo, "main", folder+sec)
	assert.Equal(t, "<div>from admin</div>", got)
	assert.True(t, strings.HasPrefix(gh.Message(gh.Head(repo, "main")), "Update from Sooquna: "+sec), gh.Message(gh.Head(repo, "main")))
	got, _ = gh.File(repo, "main", "docs/notes.md")
	assert.Equal(t, "not the theme", got, "the rest of the repository is untouched")
	assert.Equal(t, themegit.SyncResult{}, sync())

	// The same change on both sides isn't a conflict.
	gh.Push(repo, "main", map[string]*string{folder + "snippets/note.liquid": str("same")})
	_, _ = e.do(owner, http.MethodPut, e.store("/themes/"+themeID+"/file"), map[string]any{"path": "snippets/note.liquid", "content": "same"})
	res = sync()
	assert.Zero(t, res.Conflicts)
	assert.Empty(t, gh.PullRequests())

	// ---- Both changed: the repository wins, the admin's version goes to a PR.
	gh.Push(repo, "main", map[string]*string{folder + sec: str("<div>git v3</div>")})
	_, _ = e.do(owner, http.MethodPut, e.store("/themes/"+themeID+"/file"), map[string]any{"path": sec, "content": "<div>admin v3</div>"})
	res = sync()
	assert.Equal(t, 1, res.Conflicts)
	assert.Equal(t, "<div>git v3</div>", file(sec))
	prs := gh.PullRequests()
	require.Len(t, prs, 1)
	assert.Equal(t, "main", prs[0].Base)
	assert.True(t, strings.HasPrefix(prs[0].Head, "sooquna/conflict-"))
	assert.Contains(t, prs[0].Body, "`storefront/"+sec+"`")
	got, _ = gh.File(repo, prs[0].Head, folder+sec)
	assert.Equal(t, "<div>admin v3</div>", got)
	assert.Equal(t, res.PRURL, connection()["conflict_pr_url"])
	sync()
	assert.Len(t, gh.PullRequests(), 1, "one pull request per conflict")

	// ---- A file the theme refuses isn't applied, is retried, and never reverted.
	gh.Push(repo, "main", map[string]*string{folder + sec: str("{% if %}broken")})
	res = sync()
	require.Len(t, res.Failed, 1)
	assert.Equal(t, sec, res.Failed[0].Path)
	c := connection()
	assert.Equal(t, "error", c["status"])
	assert.Len(t, c["failed_files"], 1)
	assert.Equal(t, "<div>git v3</div>", file(sec))
	res = sync()
	assert.Len(t, res.Failed, 1, "retried")
	got, _ = gh.File(repo, "main", folder+sec)
	assert.Equal(t, "{% if %}broken", got, "the repository keeps the developer's version")
	gh.Push(repo, "main", map[string]*string{folder + sec: str("<div>fixed</div>")})
	sync()
	c = connection()
	assert.Equal(t, "connected", c["status"])
	assert.Empty(t, c["failed_files"])
	assert.Equal(t, "<div>fixed</div>", file(sec))

	// A deletion in the repository deletes from the theme, and back.
	gh.Push(repo, "main", map[string]*string{folder + "snippets/note.liquid": nil})
	assert.Equal(t, 1, sync().ToTheme)
	assert.Equal(t, "<missing>", file("snippets/note.liquid"))
	status, _ = e.do(owner, http.MethodPut, e.store("/themes/"+themeID+"/file"), map[string]any{"path": "snippets/extra.liquid", "content": "x"})
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, 1, sync().ToRepo)
	_, ok := gh.File(repo, "main", folder+"snippets/extra.liquid")
	assert.True(t, ok)

	// ---- Export: an existing theme into an empty branch.
	status, lib := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "dukkan"})
	require.Equal(t, http.StatusCreated, status, "%v", lib)
	status, out = e.do(owner, http.MethodPost, e.store("/github/connections"), map[string]any{
		"installation_id": 77, "repo": repo, "branch": "main", "path": "", "theme_id": lib["id"]})
	assert.Equal(t, http.StatusConflict, status, "around a connected folder: %v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/github/connections"), map[string]any{
		"installation_id": 77, "repo": repo, "branch": "main", "path": "storefront/sub", "theme_id": lib["id"]})
	assert.Equal(t, http.StatusConflict, status, "inside a connected folder: %v", out)
	gh.Repo(77, "acme/docs", "main", map[string]string{"layout/theme.liquid": "x"})
	status, out = e.do(owner, http.MethodPost, e.store("/github/connections"), map[string]any{
		"installation_id": 77, "repo": "acme/docs", "branch": "main", "theme_id": lib["id"]})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "theme files there already: %v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/github/connections"), map[string]any{
		"installation_id": 77, "repo": "acme/empty", "branch": "main", "theme_id": themeID})
	assert.Equal(t, http.StatusConflict, status, "already connected: %v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/github/connections"), map[string]any{
		"installation_id": 77, "repo": "acme/empty", "branch": "main", "theme_id": lib["id"]})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Contains(t, gh.Paths("acme/empty", "main"), "layout/theme.liquid")
	assert.Contains(t, gh.Paths("acme/empty", "main"), "README.md")
	assert.True(t, strings.HasPrefix(gh.Message(gh.Head("acme/empty", "main")), "Add the "))
	exported := uuid.MustParse(out["id"].(string))
	res, err = git.Sync(ctx, e.storeID, exported)
	require.NoError(t, err)
	assert.Equal(t, themegit.SyncResult{}, res, "in agreement after the export")
	status, out = e.do(owner, http.MethodGet, e.store("/github/connections"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 2)
	assert.Equal(t, 2, e.auditCount("theme.github_connected"))

	// Sync now, and the sweep, queue syncs.
	e.clearSyncJobs()
	status, _ = e.do(owner, http.MethodPost, e.store("/themes/"+themeID+"/github/sync"), nil)
	assert.Equal(t, http.StatusAccepted, status)
	assert.Equal(t, 1, e.syncJobs())
	require.NoError(t, (&themegit.SweepWorker{Git: git}).Work(ctx, &river.Job[themegit.SweepArgs]{}))
	assert.Equal(t, 2, e.syncJobs(), "one waiting sync per connection")

	// ---- The App removed from the account: syncing stops until it's back.
	require.Equal(t, http.StatusNoContent, e.webhook("installation", map[string]any{"action": "suspend", "installation": map[string]any{"id": 77}}, ghSecret))
	assert.Equal(t, "disconnected", connection()["status"])
	gh.Push(repo, "main", map[string]*string{folder + sec: str("<div>while suspended</div>")})
	assert.Equal(t, themegit.SyncResult{}, sync())
	assert.Equal(t, "<div>fixed</div>", file(sec))
	require.Equal(t, http.StatusNoContent, e.webhook("installation", map[string]any{"action": "unsuspend", "installation": map[string]any{"id": 77}}, ghSecret))
	assert.Equal(t, "connected", connection()["status"])
	sync()
	assert.Equal(t, "<div>while suspended</div>", file(sec))

	// Repository access removed, or the branch deleted: an error to show.
	require.Equal(t, http.StatusNoContent, e.webhook("installation_repositories", map[string]any{"action": "removed",
		"installation": map[string]any{"id": 77}, "repositories_removed": []any{map[string]any{"full_name": repo}}}, ghSecret))
	assert.Equal(t, "error", connection()["status"])
	gh.DeleteBranch(repo, "main")
	sync()
	assert.Contains(t, connection()["last_error"], "branch no longer exists")

	// ---- Disconnect and unlink.
	status, _ = e.do(owner, http.MethodDelete, e.store("/themes/"+themeID+"/github"), nil)
	assert.Equal(t, http.StatusNoContent, status)
	status, _ = e.do(owner, http.MethodGet, e.store("/themes/"+themeID+"/github"), nil)
	assert.Equal(t, http.StatusNotFound, status)
	status, _ = e.do(owner, http.MethodDelete, e.store("/github/installations/77"), nil)
	assert.Equal(t, http.StatusNoContent, status)
	status, out = e.do(owner, http.MethodGet, e.store("/github/connections"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, out["data"], "the account's connections went with it")
	status, _ = e.do(owner, http.MethodDelete, e.store("/github/installations/77"), nil)
	assert.Equal(t, http.StatusUnprocessableEntity, status)

	// Staff without theme permissions can't link GitHub.
	staff := e.addStaff("staff@example.com", map[string]any{"permissions": []string{"orders.view"}})
	status, _ = e.do(plain(staff), http.MethodPost, e.store("/github/link"), map[string]any{"mode": "install"})
	assert.Equal(t, http.StatusForbidden, status)
}
