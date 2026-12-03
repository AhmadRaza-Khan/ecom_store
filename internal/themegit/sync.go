package themegit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/github"
	"github.com/sooquna/sooquna/internal/theme"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

type FailedFile struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

type Connection struct {
	ID             uuid.UUID    `json:"id"`
	ThemeID        uuid.UUID    `json:"theme_id"`
	InstallationID int64        `json:"installation_id"`
	Repo           string       `json:"repo"`
	Branch         string       `json:"branch"`
	Path           string       `json:"path"`
	URL            string       `json:"url"`
	Status         string       `json:"status"` // connected | error | disconnected
	LastError      string       `json:"last_error,omitempty"`
	FailedFiles    []FailedFile `json:"failed_files"`
	LastSyncedSHA  string       `json:"last_synced_sha,omitempty"`
	LastSyncedAt   *time.Time   `json:"last_synced_at,omitempty"`
	ConflictPRURL  string       `json:"conflict_pr_url,omitempty"`
	CreatedAt      time.Time    `json:"created_at"`

	themeVersion int
}

const connCols = `id, theme_id, installation_id, repo, branch, path, status, last_error, failed_files, last_synced_sha, last_synced_at,
	conflict_pr_url, created_at, theme_version`

func scanConn(r pgx.Row) (Connection, error) {
	var c Connection
	var failed []byte
	err := r.Scan(&c.ID, &c.ThemeID, &c.InstallationID, &c.Repo, &c.Branch, &c.Path, &c.Status, &c.LastError, &failed, &c.LastSyncedSHA,
		&c.LastSyncedAt, &c.ConflictPRURL, &c.CreatedAt, &c.themeVersion)
	_ = json.Unmarshal(failed, &c.FailedFiles)
	if c.FailedFiles == nil {
		c.FailedFiles = []FailedFile{}
	}
	c.URL = "https://github.com/" + c.Repo + "/tree/" + c.Branch
	if c.Path != "" {
		c.URL += "/" + c.Path
	}
	return c, err
}

func getConn(ctx context.Context, tx db.TenantTx, where string, arg any) (Connection, error) {
	// nosemgrep: sql-string-concat -- connCols and where are this package's fixed fragments; the value is $1
	c, err := scanConn(tx.QueryRow(ctx, `SELECT `+connCols+` FROM theme_git_connections WHERE `+where, arg))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// Connections: the store's themes connected to GitHub.
func (s *Service) Connections(ctx context.Context) ([]Connection, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return nil, err
	}
	var out []Connection
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		// nosemgrep: sql-string-concat -- connCols is a fixed column list
		rows, err := tx.Query(ctx, `SELECT `+connCols+` FROM theme_git_connections ORDER BY created_at`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Connection, error) { return scanConn(r) })
		return err
	})
	if out == nil {
		out = []Connection{}
	}
	return out, err
}

func (s *Service) ForTheme(ctx context.Context, themeID uuid.UUID) (Connection, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return Connection{}, err
	}
	var c Connection
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		c, err = getConn(ctx, tx, "theme_id = $1", themeID)
		return err
	})
	return c, err
}

type ConnectInput struct {
	InstallationID int64      `json:"installation_id"`
	Repo           string     `json:"repo"`
	Branch         string     `json:"branch"`
	Path           string     `json:"path"`
	ThemeID        *uuid.UUID `json:"theme_id"` // set: put this theme in an empty folder; nil: import the branch's theme
}

var errAlreadyConnected = errs.Conflict("github_already_connected",
	"That theme is already connected, or another theme is connected to that folder of the branch (or a folder inside or around it).")

var (
	branchRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,250}$`)
	folderRe = regexp.MustCompile(`^[A-Za-z0-9._ -]+(/[A-Za-z0-9._ -]+)*$`)
)

func (in *ConnectInput) validate() error {
	in.Repo, in.Branch = strings.TrimSpace(in.Repo), strings.TrimSpace(in.Branch)
	in.Path = strings.Trim(strings.TrimSpace(in.Path), "/")
	var fe []errs.FieldError
	if !repoRe.MatchString(in.Repo) {
		fe = append(fe, errs.FieldError{Field: "repo", Code: "invalid", Message: "Choose a repository."})
	}
	if !branchRe.MatchString(in.Branch) || strings.Contains(in.Branch, "..") {
		fe = append(fe, errs.FieldError{Field: "branch", Code: "invalid", Message: "Choose a branch."})
	}
	if in.Path != "" && (!folderRe.MatchString(in.Path) || strings.Contains(in.Path, "..")) {
		fe = append(fe, errs.FieldError{Field: "path", Code: "invalid", Message: "A folder like themes/my-theme, or empty for the repository's root."})
	}
	if len(fe) > 0 {
		return errs.Invalid("invalid_connection", "Check the repository, branch and folder.", fe...)
	}
	return nil
}

// snapshot is one side's files: theme path → id (git sha or theme sha).
type snapshot map[string]string

// repoState reads the branch at a commit: theme files under the folder
// (minus the ignore file's), and the globs to ignore.
func (s *Service) repoState(ctx context.Context, c Connection, commit string) (snapshot, []string, error) {
	all, err := s.gh.Files(ctx, c.InstallationID, c.Repo, commit)
	if err != nil {
		return nil, nil, err
	}
	prefix := ""
	if c.Path != "" {
		prefix = c.Path + "/"
	}
	var ignore []string
	if sha, ok := all[prefix+themepkg.IgnoreFile]; ok {
		b, err := s.gh.Blob(ctx, c.InstallationID, c.Repo, sha)
		if err != nil {
			return nil, nil, err
		}
		ignore = themepkg.ParseIgnore(b)
	}
	out := snapshot{}
	for full, sha := range all {
		p, ok := strings.CutPrefix(full, prefix)
		if ok && themepkg.ValidPath(p) && !themepkg.Ignored(ignore, p) {
			out[p] = sha
		}
	}
	return out, ignore, nil
}

// fetch reads repository files' contents: one archive download when there
// are many, blobs when few.
func (s *Service) fetch(ctx context.Context, c Connection, commit string, want map[string]string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(want))
	if len(want) == 0 {
		return out, nil
	}
	prefix := ""
	if c.Path != "" {
		prefix = c.Path + "/"
	}
	if len(want) > 30 {
		all, err := s.gh.Archive(ctx, c.InstallationID, c.Repo, commit)
		if err != nil {
			return nil, err
		}
		for p, sha := range want {
			b, ok := all[prefix+p]
			if !ok || github.BlobSHA(b) != sha {
				return nil, fmt.Errorf("github: %s changed while reading the repository", p)
			}
			out[p] = b
		}
		return out, nil
	}
	for p, sha := range want {
		b, err := s.gh.Blob(ctx, c.InstallationID, c.Repo, sha)
		if err != nil {
			return nil, err
		}
		out[p] = b
	}
	return out, nil
}

func repoPath(c Connection, p string) string {
	if c.Path == "" {
		return p
	}
	return c.Path + "/" + p
}

// Connect connects a theme to a branch: either importing the theme the
// branch has (a new unpublished theme), or putting an existing theme into a
// branch (or folder) with no theme yet.
func (s *Service) Connect(ctx context.Context, in ConnectInput) (Connection, error) {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return Connection{}, err
	}
	if !s.Available() {
		return Connection{}, ErrNotAvailable
	}
	if err := in.validate(); err != nil {
		return Connection{}, err
	}
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.hasInstallation(ctx, tx, in.InstallationID); err != nil {
			return err
		}
		var taken bool
		// One theme per folder, and no folder inside another's.
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM theme_git_connections WHERE lower(repo) = lower($1) AND branch = $2
			AND (path = $3 OR path = '' OR $3 = '' OR starts_with(path, $3 || '/') OR starts_with($3, path || '/')))`,
			in.Repo, in.Branch, in.Path).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return errAlreadyConnected
		}
		return nil
	}); err != nil {
		return Connection{}, err
	}
	c := Connection{InstallationID: in.InstallationID, Repo: in.Repo, Branch: in.Branch, Path: in.Path}
	head, err := s.gh.Head(ctx, c.InstallationID, c.Repo, c.Branch)
	if errors.Is(err, github.ErrNotFound) {
		return Connection{}, errs.Invalid("github_branch_not_found", "That branch doesn't exist (an empty repository needs a first commit). Create it on GitHub first.")
	}
	if err != nil {
		return Connection{}, githubErr(err)
	}
	repo, _, err := s.repoState(ctx, c, head)
	if err != nil {
		return Connection{}, githubErr(err)
	}
	base := map[string][2]string{} // path → git sha, theme sha
	var t theme.Theme
	if in.ThemeID == nil {
		if _, ok := repo["layout/theme.liquid"]; !ok {
			return Connection{}, errs.Invalid("github_no_theme", "There's no theme in that folder of the branch (no layout/theme.liquid). Choose a theme to put there instead, or another folder.")
		}
		files, err := s.fetch(ctx, c, head, repo)
		if err != nil {
			return Connection{}, githubErr(err)
		}
		name := c.Repo[strings.IndexByte(c.Repo, '/')+1:] + " (" + c.Branch + ")"
		if t, err = s.themes.Import(ctx, name, themepkg.Files(files)); err != nil {
			return Connection{}, err
		}
		for p, b := range files {
			base[p] = [2]string{repo[p], themepkg.Sha(b)}
		}
	} else {
		if len(repo) > 0 {
			return Connection{}, errs.Invalid("github_folder_not_empty", "That folder of the branch already has theme files. Import it instead (connect without choosing a theme), or choose an empty branch or folder.")
		}
		if t, err = s.themes.Get(ctx, *in.ThemeID); err != nil {
			return Connection{}, err
		}
		if err := s.ensureFree(ctx, t.ID); err != nil {
			return Connection{}, err
		}
		files, err := s.themes.AllFiles(ctx, t.ID)
		if err != nil {
			return Connection{}, err
		}
		changes := make([]github.Change, 0, len(files))
		for _, p := range files.Paths() {
			changes = append(changes, github.Change{Path: repoPath(c, p), Content: files[p]})
			base[p] = [2]string{github.BlobSHA(files[p]), themepkg.Sha(files[p])}
		}
		commit, err := s.gh.Commit(ctx, c.InstallationID, c.Repo, head, "Add the "+t.Name+" theme from Sooquna", changes)
		if err != nil {
			return Connection{}, githubErr(err)
		}
		if err := s.gh.MoveBranch(ctx, c.InstallationID, c.Repo, c.Branch, commit); err != nil {
			return Connection{}, githubErr(err)
		}
		head = commit
	}
	c.ID, c.ThemeID = newID(), t.ID
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO theme_git_connections (store_id, id, theme_id, installation_id, repo, branch, path, last_synced_sha,
			last_synced_at, theme_version, created_by) SELECT $1, $2, $3, $4, $5, $6, $7, $8, now(), version, $9 FROM themes WHERE id = $3`,
			tx.StoreID(), c.ID, c.ThemeID, c.InstallationID, c.Repo, c.Branch, c.Path, head, audit.ActorFrom(ctx).Name); err != nil {
			var pe *pgconn.PgError
			if errors.As(err, &pe) && pe.Code == "23505" {
				return errAlreadyConnected
			}
			return err
		}
		if err := saveBase(ctx, tx, c.ID, base, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.github_connected", ResourceType: "theme", ResourceID: c.ThemeID.String(),
			Metadata: map[string]any{"repo": c.Repo, "branch": c.Branch, "path": c.Path, "imported": in.ThemeID == nil}})
	})
	if err != nil {
		return Connection{}, err
	}
	return s.ForTheme(ctx, c.ThemeID)
}

func (s *Service) ensureFree(ctx context.Context, themeID uuid.UUID) error {
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM theme_git_connections WHERE theme_id = $1`, themeID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return errs.Conflict("github_already_connected", "That theme is already connected to GitHub.")
		}
		return nil
	})
}

// Disconnect stops syncing; the theme and the repository stay as they are.
func (s *Service) Disconnect(ctx context.Context, themeID uuid.UUID) error {
	if err := authz.Require(ctx, authz.ThemesPublish); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := getConn(ctx, tx, "theme_id = $1", themeID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM theme_git_connections WHERE id = $1`, c.ID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.github_disconnected", ResourceType: "theme", ResourceID: themeID.String(),
			Metadata: map[string]any{"repo": c.Repo, "branch": c.Branch}})
	})
}

// SyncNow queues a sync (the theme's page "Sync now").
func (s *Service) SyncNow(ctx context.Context, themeID uuid.UUID) error {
	if err := authz.Require(ctx, authz.ThemesEditCode); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := getConn(ctx, tx, "theme_id = $1", themeID)
		if err != nil {
			return err
		}
		if err := s.enqueue(ctx, tx, c.ID, 0); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.github_sync_requested", ResourceType: "theme", ResourceID: themeID.String()})
	})
}

// ---------- the agreed versions ----------

func loadBase(ctx context.Context, tx db.TenantTx, conn uuid.UUID) (map[string][2]string, error) {
	rows, err := tx.Query(ctx, `SELECT path, git_sha, theme_sha FROM theme_git_files WHERE connection_id = $1`, conn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][2]string{}
	for rows.Next() {
		var p, g, t string
		if err := rows.Scan(&p, &g, &t); err != nil {
			return nil, err
		}
		out[p] = [2]string{g, t}
	}
	return out, rows.Err()
}

// saveBase records agreed versions (set) and forgets files gone from both
// sides (drop).
func saveBase(ctx context.Context, tx db.TenantTx, conn uuid.UUID, set map[string][2]string, drop []string) error {
	if len(set) > 0 {
		paths := make([]string, 0, len(set))
		gits := make([]string, 0, len(set))
		themes := make([]string, 0, len(set))
		for p, v := range set {
			paths, gits, themes = append(paths, p), append(gits, v[0]), append(themes, v[1])
		}
		if _, err := tx.Exec(ctx, `INSERT INTO theme_git_files (store_id, connection_id, path, git_sha, theme_sha)
			SELECT $1, $2, p, g, t FROM unnest($3::text[], $4::text[], $5::text[]) AS x(p, g, t)
			ON CONFLICT (store_id, connection_id, path) DO UPDATE SET git_sha = EXCLUDED.git_sha, theme_sha = EXCLUDED.theme_sha`,
			tx.StoreID(), conn, paths, gits, themes); err != nil {
			return err
		}
	}
	if len(drop) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM theme_git_files WHERE connection_id = $1 AND path = ANY($2)`, conn, drop); err != nil {
			return err
		}
	}
	return nil
}

// ---------- the sync ----------

// SyncResult says what one sync did.
type SyncResult struct {
	ToTheme   int    // files written to (or deleted from) the theme
	ToRepo    int    // files committed to the branch
	Conflicts int    // admin changes put on a separate branch
	PRURL     string // that branch's pull request
	Failed    []FailedFile
}

// Sync brings a connection's theme and branch together (the job's work).
func (s *Service) Sync(ctx context.Context, storeID, connID uuid.UUID) (SyncResult, error) {
	var res SyncResult
	if !s.Available() {
		return res, nil
	}
	ctx, err := s.systemIn(ctx, storeID)
	if err != nil {
		return res, err
	}
	var c Connection
	var base map[string][2]string
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		if c, err = getConn(ctx, tx, "id = $1", connID); err != nil {
			return err
		}
		base, err = loadBase(ctx, tx, connID)
		return err
	}); err != nil {
		if errors.Is(err, ErrNotFound) {
			return res, nil // disconnected meanwhile
		}
		return res, err
	}
	if c.Status == "disconnected" {
		return res, nil
	}
	res, err = s.sync(ctx, c, base)
	if err != nil {
		if errors.Is(err, github.ErrNotFastForward) {
			return res, err // someone pushed meanwhile: the job runs again
		}
		msg := errMessage(githubErr(err))
		if errors.Is(err, errBranchMissing) {
			msg = errBranchMissing.Error()
		}
		s.log.WarnContext(ctx, "github sync", "connection", connID, "error", err)
		_ = s.inStore(ctx, func(tx db.TenantTx) error {
			_, err := tx.Exec(ctx, `UPDATE theme_git_connections SET status = 'error', last_error = $2 WHERE id = $1`, connID, msg)
			return err
		})
		return res, nil
	}
	return res, nil
}

func (s *Service) sync(ctx context.Context, c Connection, base map[string][2]string) (SyncResult, error) {
	var res SyncResult
	head, err := s.gh.Head(ctx, c.InstallationID, c.Repo, c.Branch)
	if errors.Is(err, github.ErrNotFound) {
		return res, errBranchMissing
	}
	if err != nil {
		return res, err
	}
	themeShas, t, err := s.themes.FileShas(ctx, c.ThemeID)
	if err != nil {
		return res, err
	}
	if head == c.LastSyncedSHA && t.Version == c.themeVersion && len(c.FailedFiles) == 0 && c.Status == "connected" {
		return res, nil // nothing new on either side
	}
	repo, ignore, err := s.repoState(ctx, c, head)
	if err != nil {
		return res, err
	}
	for p := range themeShas {
		if !themepkg.ValidPath(p) || themepkg.Ignored(ignore, p) {
			delete(themeShas, p)
		}
	}

	// Each file: which side changed since they last agreed?
	paths := map[string]bool{}
	for p := range repo {
		paths[p] = true
	}
	for p := range themeShas {
		paths[p] = true
	}
	for p := range base {
		paths[p] = true
	}
	var toTheme, toRepo, conflicts []string
	agreed := map[string][2]string{}
	var forget []string
	for p := range paths {
		b, inBase := base[p]
		h, inRepo := repo[p]
		th, inTheme := themeShas[p]
		repoChanged := inRepo != inBase || inRepo && h != b[0]
		themeChanged := inTheme != inBase || inTheme && th != b[1]
		switch {
		case !repoChanged && !themeChanged:
		case repoChanged && !themeChanged:
			toTheme = append(toTheme, p)
		case !repoChanged:
			toRepo = append(toRepo, p)
		case !inRepo && !inTheme:
			forget = append(forget, p) // deleted on both sides
		default:
			conflicts = append(conflicts, p) // resolved below: same content is no conflict
		}
	}

	// Theme contents needed: admin changes to commit, and conflicts.
	var themeFiles themepkg.Files
	if len(toRepo)+len(conflicts) > 0 {
		if themeFiles, err = s.themes.AllFiles(ctx, c.ThemeID); err != nil {
			return res, err
		}
	}
	realConflicts := conflicts[:0]
	for _, p := range conflicts {
		b, inTheme := themeFiles[p]
		if h, inRepo := repo[p]; inRepo && inTheme && github.BlobSHA(b) == h {
			agreed[p] = [2]string{h, themeShas[p]} // both made the same change
			continue
		}
		realConflicts = append(realConflicts, p)
	}
	conflicts = realConflicts

	// 1. Admin changes → a commit on the branch.
	if len(toRepo) > 0 {
		sort.Strings(toRepo)
		changes := make([]github.Change, 0, len(toRepo))
		for _, p := range toRepo {
			if b, ok := themeFiles[p]; ok {
				changes = append(changes, github.Change{Path: repoPath(c, p), Content: b})
			} else {
				changes = append(changes, github.Change{Path: repoPath(c, p), Delete: true})
			}
		}
		commit, err := s.gh.Commit(ctx, c.InstallationID, c.Repo, head, commitMessage("Update from Sooquna", toRepo), changes)
		if err != nil {
			return res, err
		}
		if err := s.gh.MoveBranch(ctx, c.InstallationID, c.Repo, c.Branch, commit); err != nil {
			return res, err
		}
		head = commit
		for _, p := range toRepo {
			if b, ok := themeFiles[p]; ok {
				agreed[p] = [2]string{github.BlobSHA(b), themeShas[p]}
			} else {
				forget = append(forget, p)
			}
		}
		res.ToRepo = len(toRepo)
	}

	// 2. Conflicts: the admin's versions on their own branch, with a pull
	// request; the theme takes the repository's.
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		changes := make([]github.Change, 0, len(conflicts))
		for _, p := range conflicts {
			if b, ok := themeFiles[p]; ok {
				changes = append(changes, github.Change{Path: repoPath(c, p), Content: b})
			} else {
				changes = append(changes, github.Change{Path: repoPath(c, p), Delete: true})
			}
		}
		branch := "sooquna/conflict-" + time.Now().UTC().Format("20060102-150405")
		commit, err := s.gh.Commit(ctx, c.InstallationID, c.Repo, head, commitMessage("Sooquna admin changes that conflicted", conflicts), changes)
		if err != nil {
			return res, err
		}
		if err := s.gh.CreateBranch(ctx, c.InstallationID, c.Repo, branch, commit); err != nil {
			return res, err
		}
		body := "These files were changed in the Sooquna admin and in `" + c.Branch + "` at the same time. The theme now has the versions from `" +
			c.Branch + "`; this pull request has the admin's, to merge or close.\n\n"
		for _, p := range conflicts {
			body += "- `" + repoPath(c, p) + "`\n"
		}
		pr, err := s.gh.PullRequest(ctx, c.InstallationID, c.Repo, branch, c.Branch, "Sooquna admin changes that conflicted with "+c.Branch, body)
		if err != nil {
			return res, err
		}
		res.PRURL, res.Conflicts = pr, len(conflicts)
		toTheme = append(toTheme, conflicts...)
	}

	// 3. Repository changes (and conflicts) → the theme.
	if len(toTheme) > 0 {
		want := map[string]string{}
		for _, p := range toTheme {
			if h, ok := repo[p]; ok {
				want[p] = h
			}
		}
		contents, err := s.fetch(ctx, c, head, want)
		if err != nil {
			return res, err
		}
		inConflict := map[string]bool{}
		for _, p := range conflicts {
			inConflict[p] = true
		}
		batch := make([]theme.BatchFile, 0, len(toTheme))
		for _, p := range toTheme {
			b, ok := contents[p]
			switch {
			case !ok:
				batch = append(batch, theme.BatchFile{Path: p, Delete: true})
			case themepkg.IsBinary(p):
				enc := base64.StdEncoding.EncodeToString(b)
				batch = append(batch, theme.BatchFile{Path: p, ContentBase64: &enc})
			default:
				text := string(b)
				batch = append(batch, theme.BatchFile{Path: p, Content: &text})
			}
		}
		sort.SliceStable(batch, func(i, j int) bool { return weight(batch[i].Path) < weight(batch[j].Path) })
		for start := 0; start < len(batch); start += theme.MaxBatchFiles {
			chunk := batch[start:min(start+theme.MaxBatchFiles, len(batch))]
			out, err := s.themes.WriteBatch(ctx, c.ThemeID, chunk)
			if err != nil {
				var e *errs.Error
				if !errors.As(err, &e) || e.Kind != errs.KindInvalid {
					return res, err
				}
				for _, f := range chunk {
					res.Failed = append(res.Failed, FailedFile{Path: f.Path, Message: e.Message})
				}
				continue
			}
			for _, r := range out {
				_, fromRepo := contents[r.Path]
				switch {
				case !fromRepo && (r.Status == "deleted" || r.Status == "unchanged"):
					forget = append(forget, r.Path)
					res.ToTheme++
				case r.Status == "saved" || r.Status == "unchanged":
					agreed[r.Path] = [2]string{repo[r.Path], themepkg.Sha(contents[r.Path])}
					res.ToTheme++
				case r.Status == "failed":
					msg := "has errors"
					if len(r.Errors) > 0 {
						msg = r.Errors[0].Message
						if r.Errors[0].Line > 0 {
							msg = fmt.Sprintf("line %d: %s", r.Errors[0].Line, msg)
						}
					}
					res.Failed = append(res.Failed, FailedFile{Path: r.Path, Message: msg})
					// The admin's version is safe in the pull request: agree on
					// this pair, so the next sync doesn't open another one.
					if th, ok := themeShas[r.Path]; ok && inConflict[r.Path] {
						agreed[r.Path] = [2]string{repo[r.Path], th}
					}
				}
			}
		}
	}

	// The theme's version as read at the start: edits made during this sync
	// (and this sync's own writes) make the next one compare files again.
	failed, _ := json.Marshal(res.Failed)
	if res.Failed == nil {
		failed = []byte("[]")
	}
	status, lastErr := "connected", ""
	if len(res.Failed) > 0 {
		status = "error"
		lastErr = fmt.Sprintf("%d files from GitHub have errors and weren't applied to the theme.", len(res.Failed))
	}
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		if err := saveBase(ctx, tx, c.ID, agreed, forget); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE theme_git_connections SET last_synced_sha = $2, last_synced_at = now(), theme_version = $3, status = $4,
			last_error = $5, failed_files = $6, conflict_pr_url = CASE WHEN $7 = '' THEN conflict_pr_url ELSE $7 END WHERE id = $1`,
			c.ID, head, t.Version, status, lastErr, failed, res.PRURL)
		if err != nil {
			return err
		}
		if res.ToTheme+res.ToRepo+res.Conflicts == 0 {
			return nil
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.github_synced", ResourceType: "theme", ResourceID: c.ThemeID.String(),
			Metadata: map[string]any{"commit": head, "to_theme": res.ToTheme, "to_repo": res.ToRepo, "conflicts": res.Conflicts, "failed": len(res.Failed)}})
	})
	return res, err
}

func commitMessage(title string, paths []string) string {
	msg := title + ": " + paths[0]
	if len(paths) > 1 {
		msg = fmt.Sprintf("%s: %d files", title, len(paths))
	}
	msg += "\n\n"
	for i, p := range paths {
		if i == 50 {
			msg += fmt.Sprintf("… and %d more\n", len(paths)-50)
			break
		}
		msg += "- " + p + "\n"
	}
	return msg
}

// weight: layouts, templates and settings reference the rest, so they go last.
func weight(p string) int {
	switch {
	case strings.HasPrefix(p, "config/"), strings.HasPrefix(p, "templates/"), strings.HasPrefix(p, "layout/"):
		return 2
	case strings.HasPrefix(p, "sections/"):
		return 1
	}
	return 0
}
