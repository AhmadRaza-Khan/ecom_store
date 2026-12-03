// Package github talks to GitHub as the Sooquna GitHub App (specs-v2/47):
// app JWTs and installation tokens, checking which installations a GitHub
// user can see, repositories and branches, reading trees and blobs, and
// writing commits, branches and pull requests through the Git Data API.
// Webhook signatures are checked here too.
package github

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // git's object ids are SHA-1
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Config is the App's registration (GitHub › Settings › Developer settings
// › GitHub Apps).
type Config struct {
	AppID        string
	Slug         string // github.com/apps/<slug>
	ClientID     string
	ClientSecret string
	PrivateKey   string // PEM (PKCS#1 or PKCS#8)
	API          string // https://api.github.com
	Web          string // https://github.com
}

// App is the Sooquna GitHub App.
type App struct {
	cfg Config
	key *rsa.PrivateKey
	hc  *http.Client

	mu     sync.Mutex
	tokens map[int64]token
}

type token struct {
	value   string
	expires time.Time
}

var (
	ErrNotFound       = errors.New("github: not found")
	ErrNotFastForward = errors.New("github: the branch moved")
	ErrNoAccess       = errors.New("github: the app can't access this")
)

// APIError is a GitHub error answer.
type APIError struct {
	Status  int
	Message string `json:"message"`
}

func (e *APIError) Error() string { return fmt.Sprintf("github: %d %s", e.Status, e.Message) }

// New parses the App's key. A zero Config (no AppID) is "not set up": nil.
func New(cfg Config, hc *http.Client) (*App, error) {
	if cfg.AppID == "" {
		return nil, nil //nolint:nilnil // GitHub sync is optional
	}
	if cfg.API == "" {
		cfg.API = "https://api.github.com"
	}
	if cfg.Web == "" {
		cfg.Web = "https://github.com"
	}
	cfg.API, cfg.Web = strings.TrimRight(cfg.API, "/"), strings.TrimRight(cfg.Web, "/")
	block, _ := pem.Decode([]byte(strings.ReplaceAll(cfg.PrivateKey, `\n`, "\n")))
	if block == nil {
		return nil, errors.New("github: GITHUB_APP_PRIVATE_KEY isn't a PEM key")
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		key = k
	} else if k8, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rk, ok := k8.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("github: the App key must be RSA")
		}
		key = rk
	} else {
		return nil, fmt.Errorf("github: App key: %w", err)
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &App{cfg: cfg, key: key, hc: hc, tokens: map[int64]token{}}, nil
}

// Slug is the App's name in its URLs.
func (a *App) Slug() string { return a.cfg.Slug }

// InstallURL starts installing the App on an account; GitHub comes back to
// the App's callback with state.
func (a *App) InstallURL(state string) string {
	return a.cfg.Web + "/apps/" + url.PathEscape(a.cfg.Slug) + "/installations/new?state=" + url.QueryEscape(state)
}

// AuthorizeURL asks the GitHub user to identify themselves to the App (to
// link installations they already have).
func (a *App) AuthorizeURL(state, redirect string) string {
	return a.cfg.Web + "/login/oauth/authorize?" + url.Values{"client_id": {a.cfg.ClientID}, "state": {state}, "redirect_uri": {redirect}}.Encode()
}

func (a *App) appJWT() (string, error) {
	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: a.key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", err
	}
	now := time.Now()
	return jwt.Signed(sig).Claims(jwt.Claims{Issuer: a.cfg.AppID, IssuedAt: jwt.NewNumericDate(now.Add(-time.Minute)),
		Expiry: jwt.NewNumericDate(now.Add(9 * time.Minute))}).Serialize()
}

// do calls the API; out gets the JSON answer.
func (a *App) do(ctx context.Context, auth, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	u := path
	if !strings.HasPrefix(path, "http") {
		u = a.cfg.API + path
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if strings.Contains(u, "/login/oauth/") {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "Sooquna")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.hc.Do(req)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 120<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		e := &APIError{Status: resp.StatusCode}
		_ = json.Unmarshal(raw, e)
		switch {
		case resp.StatusCode == http.StatusNotFound:
			return fmt.Errorf("%w: %s", ErrNotFound, e.Message)
		case resp.StatusCode == http.StatusForbidden && !strings.Contains(strings.ToLower(e.Message), "rate limit"):
			return fmt.Errorf("%w: %s", ErrNoAccess, e.Message)
		}
		return e
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (a *App) asApp(ctx context.Context, method, path string, body, out any) error {
	t, err := a.appJWT()
	if err != nil {
		return err
	}
	return a.do(ctx, "Bearer "+t, method, path, body, out)
}

// installationToken mints (or reuses) a token for an installation.
func (a *App) installationToken(ctx context.Context, id int64) (string, error) {
	a.mu.Lock()
	t, ok := a.tokens[id]
	a.mu.Unlock()
	if ok && time.Until(t.expires) > 5*time.Minute {
		return t.value, nil
	}
	var r struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := a.asApp(ctx, http.MethodPost, "/app/installations/"+strconv.FormatInt(id, 10)+"/access_tokens", nil, &r); err != nil {
		return "", err
	}
	a.mu.Lock()
	a.tokens[id] = token{r.Token, r.ExpiresAt}
	a.mu.Unlock()
	return r.Token, nil
}

func (a *App) asInstallation(ctx context.Context, inst int64, method, path string, body, out any) error {
	t, err := a.installationToken(ctx, inst)
	if err != nil {
		return err
	}
	return a.do(ctx, "Bearer "+t, method, path, body, out)
}

// Account is the user or organization an installation is on.
type Account struct {
	Login string `json:"login"`
	Type  string `json:"type"` // User | Organization
}

type Installation struct {
	ID          int64      `json:"id"`
	Account     Account    `json:"account"`
	SuspendedAt *time.Time `json:"suspended_at"`
}

// Installation reads one of the App's installations.
func (a *App) Installation(ctx context.Context, id int64) (Installation, error) {
	var in Installation
	err := a.asApp(ctx, http.MethodGet, "/app/installations/"+strconv.FormatInt(id, 10), nil, &in)
	return in, err
}

// UserInstallations: the App's installations a GitHub user can access,
// after they authorized the App (code from the callback).
func (a *App) UserInstallations(ctx context.Context, code, redirect string) ([]Installation, error) {
	var t struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error_description"`
	}
	form := url.Values{"client_id": {a.cfg.ClientID}, "client_secret": {a.cfg.ClientSecret}, "code": {code}}
	if redirect != "" {
		form.Set("redirect_uri", redirect)
	}
	if err := a.do(ctx, "", http.MethodPost, a.cfg.Web+"/login/oauth/access_token?"+form.Encode(), nil, &t); err != nil {
		return nil, err
	}
	if t.AccessToken == "" {
		return nil, fmt.Errorf("github: authorization failed: %s", t.Error)
	}
	var out []Installation
	for page := 1; page <= 10; page++ {
		var r struct {
			Installations []Installation `json:"installations"`
		}
		if err := a.do(ctx, "Bearer "+t.AccessToken, http.MethodGet, fmt.Sprintf("/user/installations?per_page=100&page=%d", page), nil, &r); err != nil {
			return nil, err
		}
		out = append(out, r.Installations...)
		if len(r.Installations) < 100 {
			break
		}
	}
	return out, nil
}

type Repo struct {
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
	HTMLURL       string `json:"html_url"`
}

// Repos the installation was given.
func (a *App) Repos(ctx context.Context, inst int64) ([]Repo, error) {
	var out []Repo
	for page := 1; page <= 20; page++ {
		var r struct {
			Repositories []Repo `json:"repositories"`
		}
		if err := a.asInstallation(ctx, inst, http.MethodGet, fmt.Sprintf("/installation/repositories?per_page=100&page=%d", page), nil, &r); err != nil {
			return nil, err
		}
		out = append(out, r.Repositories...)
		if len(r.Repositories) < 100 {
			break
		}
	}
	return out, nil
}

// Branches of a repository (up to 1,000).
func (a *App) Branches(ctx context.Context, inst int64, repo string) ([]string, error) {
	var out []string
	for page := 1; page <= 10; page++ {
		var r []struct {
			Name string `json:"name"`
		}
		if err := a.asInstallation(ctx, inst, http.MethodGet, fmt.Sprintf("/repos/%s/branches?per_page=100&page=%d", repo, page), nil, &r); err != nil {
			return nil, err
		}
		for _, b := range r {
			out = append(out, b.Name)
		}
		if len(r) < 100 {
			break
		}
	}
	return out, nil
}

// Head is a branch's latest commit (ErrNotFound: no such branch).
func (a *App) Head(ctx context.Context, inst int64, repo, branch string) (string, error) {
	var r struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	err := a.asInstallation(ctx, inst, http.MethodGet, "/repos/"+repo+"/git/ref/heads/"+branchPath(branch), nil, &r)
	return r.Object.SHA, err
}

func branchPath(b string) string {
	parts := strings.Split(b, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// Entry is a file in a tree.
type Entry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"` // blob | tree | commit
	SHA  string `json:"sha"`
	Size int    `json:"size"`
}

// Files lists every file (blob) of a commit: path → blob sha.
func (a *App) Files(ctx context.Context, inst int64, repo, commit string) (map[string]string, error) {
	var c struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := a.asInstallation(ctx, inst, http.MethodGet, "/repos/"+repo+"/git/commits/"+commit, nil, &c); err != nil {
		return nil, err
	}
	var t struct {
		Tree      []Entry `json:"tree"`
		Truncated bool    `json:"truncated"`
	}
	if err := a.asInstallation(ctx, inst, http.MethodGet, "/repos/"+repo+"/git/trees/"+c.Tree.SHA+"?recursive=1", nil, &t); err != nil {
		return nil, err
	}
	if t.Truncated {
		return nil, errors.New("this repository is too large to read in one go: connect a smaller repository or folder")
	}
	out := make(map[string]string, len(t.Tree))
	for _, e := range t.Tree {
		if e.Type == "blob" {
			out[e.Path] = e.SHA
		}
	}
	return out, nil
}

// Blob reads a file's content.
func (a *App) Blob(ctx context.Context, inst int64, repo, sha string) ([]byte, error) {
	var b struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := a.asInstallation(ctx, inst, http.MethodGet, "/repos/"+repo+"/git/blobs/"+sha, nil, &b); err != nil {
		return nil, err
	}
	if b.Encoding != "base64" {
		return []byte(b.Content), nil
	}
	return base64.StdEncoding.DecodeString(strings.ReplaceAll(b.Content, "\n", ""))
}

// Archive reads every file of a commit in one download (a zip of the
// repository, its top folder removed): path → content.
func (a *App) Archive(ctx context.Context, inst int64, repo, commit string) (map[string][]byte, error) {
	t, err := a.installationToken(ctx, inst)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.API+"/repos/"+repo+"/zipball/"+commit, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+t)
	req.Header.Set("User-Agent", "Sooquna")
	resp, err := a.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &APIError{Status: resp.StatusCode, Message: "archive download failed"}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 500<<20))
	if err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("github: archive: %w", err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		_, rel, ok := strings.Cut(f.Name, "/")
		if !ok || rel == "" {
			continue
		}
		if f.UncompressedSize64 > 50<<20 {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(rc, 50<<20))
		rc.Close()
		if err != nil {
			return nil, err
		}
		out[rel] = b
	}
	return out, nil
}

// Change is one file of a commit: content, or deleted.
type Change struct {
	Path    string
	Content []byte
	Delete  bool
}

// Commit writes changes on top of parent as one commit and returns it (the
// branch isn't moved: see MoveBranch, CreateBranch).
func (a *App) Commit(ctx context.Context, inst int64, repo, parent, message string, changes []Change) (string, error) {
	var base struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := a.asInstallation(ctx, inst, http.MethodGet, "/repos/"+repo+"/git/commits/"+parent, nil, &base); err != nil {
		return "", err
	}
	type treeEntry struct {
		Path    string  `json:"path"`
		Mode    string  `json:"mode"`
		Type    string  `json:"type"`
		SHA     *string `json:"sha,omitempty"` // with Content empty and Delete: null deletes
		Content *string `json:"content,omitempty"`
	}
	entries := make([]json.RawMessage, 0, len(changes))
	add := func(e treeEntry, del bool) {
		b, _ := json.Marshal(e)
		if del {
			b = append(b[:len(b)-1], []byte(`,"sha":null}`)...)
		}
		entries = append(entries, b)
	}
	for _, c := range changes {
		if c.Delete {
			add(treeEntry{Path: c.Path, Mode: "100644", Type: "blob"}, true)
			continue
		}
		// Text goes inline (one request for the whole tree); other files
		// as blobs.
		if utf8.Valid(c.Content) && !bytes.ContainsRune(c.Content, 0) {
			text := string(c.Content)
			add(treeEntry{Path: c.Path, Mode: "100644", Type: "blob", Content: &text}, false)
			continue
		}
		var blob struct {
			SHA string `json:"sha"`
		}
		if err := a.asInstallation(ctx, inst, http.MethodPost, "/repos/"+repo+"/git/blobs",
			map[string]string{"content": base64.StdEncoding.EncodeToString(c.Content), "encoding": "base64"}, &blob); err != nil {
			return "", err
		}
		add(treeEntry{Path: c.Path, Mode: "100644", Type: "blob", SHA: &blob.SHA}, false)
	}
	var tree struct {
		SHA string `json:"sha"`
	}
	if err := a.asInstallation(ctx, inst, http.MethodPost, "/repos/"+repo+"/git/trees",
		map[string]any{"base_tree": base.Tree.SHA, "tree": entries}, &tree); err != nil {
		return "", err
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	err := a.asInstallation(ctx, inst, http.MethodPost, "/repos/"+repo+"/git/commits",
		map[string]any{"message": message, "tree": tree.SHA, "parents": []string{parent}}, &commit)
	return commit.SHA, err
}

// MoveBranch fast-forwards a branch (ErrNotFastForward: it moved meanwhile).
func (a *App) MoveBranch(ctx context.Context, inst int64, repo, branch, sha string) error {
	err := a.asInstallation(ctx, inst, http.MethodPatch, "/repos/"+repo+"/git/refs/heads/"+branchPath(branch),
		map[string]any{"sha": sha, "force": false}, nil)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusUnprocessableEntity {
		return ErrNotFastForward
	}
	return err
}

// CreateBranch makes a branch at a commit.
func (a *App) CreateBranch(ctx context.Context, inst int64, repo, branch, sha string) error {
	return a.asInstallation(ctx, inst, http.MethodPost, "/repos/"+repo+"/git/refs",
		map[string]string{"ref": "refs/heads/" + branch, "sha": sha}, nil)
}

// PullRequest opens one and returns its address.
func (a *App) PullRequest(ctx context.Context, inst int64, repo, head, base, title, body string) (string, error) {
	var pr struct {
		HTMLURL string `json:"html_url"`
	}
	err := a.asInstallation(ctx, inst, http.MethodPost, "/repos/"+repo+"/pulls",
		map[string]string{"title": title, "head": head, "base": base, "body": body}, &pr)
	return pr.HTMLURL, err
}

// BlobSHA is git's id for content ("blob <len>\0<content>", SHA-1).
func BlobSHA(content []byte) string {
	h := sha1.New() //nolint:gosec // git's object ids
	fmt.Fprintf(h, "blob %d\x00", len(content))
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

// ValidSignature checks a webhook's X-Hub-Signature-256.
func ValidSignature(secret string, body []byte, header string) bool {
	if secret == "" {
		return false
	}
	got, ok := strings.CutPrefix(header, "sha256=")
	if !ok {
		return false
	}
	want, err := hex.DecodeString(got)
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hmac.Equal(m.Sum(nil), want)
}
