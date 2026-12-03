// Package githubtest is an in-memory GitHub for tests: the App and OAuth
// endpoints, repositories with branches, the Git Data API, zip archives and
// pull requests, with helpers to push as a developer would.
package githubtest

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // git object ids
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sooquna/sooquna/internal/platform/github"
)

type commit struct {
	tree    string
	parents []string
	message string
}

// PR is an opened pull request.
type PR struct {
	Head, Base, Title, Body string
}

// Server is the fake GitHub.
type Server struct {
	*httptest.Server
	Key string // the App's private key (PEM)

	mu      sync.Mutex
	blobs   map[string][]byte
	trees   map[string]map[string]string // tree → path → blob
	commits map[string]commit
	refs    map[string]map[string]string // repo → branch → commit
	n       int
	// Users: an OAuth code → the installation ids that GitHub user can see.
	Users map[string][]int64
	// Installations: id → account login, and the repositories it was given.
	Installations map[int64]string
	Repos         map[int64][]string
	PRs           []PR
	Requests      int
}

// New starts a fake GitHub.
func New(t *testing.T) *Server {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{blobs: map[string][]byte{}, trees: map[string]map[string]string{}, commits: map[string]commit{},
		refs: map[string]map[string]string{}, Users: map[string][]int64{}, Installations: map[int64]string{}, Repos: map[int64][]string{},
		Key: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// Config is an App config pointing at the fake.
func (s *Server) Config() github.Config {
	return github.Config{AppID: "1", Slug: "sooquna-test", ClientID: "cid", ClientSecret: "csecret", PrivateKey: s.Key, API: s.URL, Web: s.URL}
}

func (s *Server) id(parts ...string) string {
	s.n++
	h := sha1.New() //nolint:gosec // ids
	fmt.Fprint(h, s.n)
	for _, p := range parts {
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Server) putBlob(b []byte) string {
	sha := github.BlobSHA(b)
	s.blobs[sha] = b
	return sha
}

func (s *Server) putTree(files map[string]string) string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "\x00" + files[k] + "\n")
	}
	sum := sha1.Sum([]byte(b.String())) //nolint:gosec // ids
	sha := hex.EncodeToString(sum[:])
	s.trees[sha] = files
	return sha
}

// Install adds an installation of the App on an account.
func (s *Server) Install(id int64, login string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Installations[id] = login
}

// User makes an OAuth code for a GitHub user who can see installations.
func (s *Server) User(code string, installations ...int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Users[code] = installations
}

// PullRequests opened so far.
func (s *Server) PullRequests() []PR {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]PR(nil), s.PRs...)
}

// RequestCount is the number of API calls so far.
func (s *Server) RequestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Requests
}

// Repo creates a repository on an installation with a first commit.
func (s *Server) Repo(inst int64, repo, branch string, files map[string]string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Repos[inst] = append(s.Repos[inst], repo)
	tree := map[string]string{}
	for p, c := range files {
		tree[p] = s.putBlob([]byte(c))
	}
	sha := s.id("init")
	s.commits[sha] = commit{tree: s.putTree(tree), message: "init"}
	if s.refs[repo] == nil {
		s.refs[repo] = map[string]string{}
	}
	s.refs[repo][branch] = sha
	return sha
}

// Push commits changes to a branch as a developer would (nil deletes).
func (s *Server) Push(repo, branch string, changes map[string]*string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	head := s.refs[repo][branch]
	tree := map[string]string{}
	for p, b := range s.trees[s.commits[head].tree] {
		tree[p] = b
	}
	for p, c := range changes {
		if c == nil {
			delete(tree, p)
		} else {
			tree[p] = s.putBlob([]byte(*c))
		}
	}
	sha := s.id("push", head)
	s.commits[sha] = commit{tree: s.putTree(tree), parents: []string{head}, message: "push"}
	s.refs[repo][branch] = sha
	return sha
}

// DeleteBranch removes a branch.
func (s *Server) DeleteBranch(repo, branch string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.refs[repo], branch)
}

// File reads a file on a branch ("", false when missing).
func (s *Server) File(repo, branch, path string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	head, ok := s.refs[repo][branch]
	if !ok {
		return "", false
	}
	sha, ok := s.trees[s.commits[head].tree][path]
	return string(s.blobs[sha]), ok
}

// Head is a branch's commit.
func (s *Server) Head(repo, branch string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refs[repo][branch]
}

// Message is a commit's message.
func (s *Server) Message(sha string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commits[sha].message
}

// Paths lists a branch's files.
func (s *Server) Paths(repo, branch string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	tree := s.trees[s.commits[s.refs[repo][branch]].tree]
	out := make([]string, 0, len(tree))
	for p := range tree {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func notFound(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Requests++
	p := r.URL.Path
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case p == "/login/oauth/access_token":
		code := r.URL.Query().Get("code")
		if _, ok := s.Users[code]; !ok || r.URL.Query().Get("client_secret") != "csecret" {
			writeJSON(w, 200, map[string]string{"error": "bad_verification_code", "error_description": "The code is incorrect."})
			return
		}
		writeJSON(w, 200, map[string]string{"access_token": "user-" + code})
		return
	case p == "/user/installations":
		ids := s.Users[strings.TrimPrefix(auth, "user-")]
		var list []map[string]any
		for _, id := range ids {
			list = append(list, map[string]any{"id": id, "account": map[string]string{"login": s.Installations[id], "type": "Organization"}})
		}
		writeJSON(w, 200, map[string]any{"installations": list})
		return
	case strings.HasPrefix(p, "/app/installations/"):
		if strings.Count(auth, ".") != 2 { // an app JWT
			writeJSON(w, 401, map[string]string{"message": "app JWT required"})
			return
		}
		rest := strings.TrimPrefix(p, "/app/installations/")
		idStr, tail, _ := strings.Cut(rest, "/")
		id, _ := strconv.ParseInt(idStr, 10, 64)
		if _, ok := s.Installations[id]; !ok {
			notFound(w)
			return
		}
		if tail == "access_tokens" {
			writeJSON(w, 201, map[string]any{"token": "inst-" + idStr, "expires_at": "2099-01-01T00:00:00Z"})
			return
		}
		writeJSON(w, 200, map[string]any{"id": id, "account": map[string]string{"login": s.Installations[id], "type": "Organization"}})
		return
	}
	inst, err := strconv.ParseInt(strings.TrimPrefix(auth, "inst-"), 10, 64)
	if err != nil || !strings.HasPrefix(auth, "inst-") {
		writeJSON(w, 401, map[string]string{"message": "Bad credentials"})
		return
	}
	if p == "/installation/repositories" {
		var list []map[string]any
		for _, r := range s.Repos[inst] {
			list = append(list, map[string]any{"full_name": r, "private": true, "default_branch": "main"})
		}
		writeJSON(w, 200, map[string]any{"repositories": list})
		return
	}
	rest, ok := strings.CutPrefix(p, "/repos/")
	if !ok {
		notFound(w)
		return
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 3 {
		notFound(w)
		return
	}
	repo, op := parts[0]+"/"+parts[1], parts[2]
	allowed := false
	for _, r := range s.Repos[inst] {
		allowed = allowed || r == repo
	}
	if !allowed {
		notFound(w)
		return
	}
	var in map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	switch {
	case op == "branches":
		var list []map[string]string
		for b := range s.refs[repo] {
			list = append(list, map[string]string{"name": b})
		}
		writeJSON(w, 200, list)
	case strings.HasPrefix(op, "git/ref/heads/"):
		sha, ok := s.refs[repo][strings.TrimPrefix(op, "git/ref/heads/")]
		if !ok {
			notFound(w)
			return
		}
		writeJSON(w, 200, map[string]any{"object": map[string]string{"sha": sha}})
	case strings.HasPrefix(op, "git/commits/") && r.Method == http.MethodGet:
		c, ok := s.commits[strings.TrimPrefix(op, "git/commits/")]
		if !ok {
			notFound(w)
			return
		}
		writeJSON(w, 200, map[string]any{"tree": map[string]string{"sha": c.tree}})
	case strings.HasPrefix(op, "git/trees/") && r.Method == http.MethodGet:
		files, ok := s.trees[strings.TrimPrefix(op, "git/trees/")]
		if !ok {
			notFound(w)
			return
		}
		var list []map[string]any
		for path, sha := range files {
			list = append(list, map[string]any{"path": path, "type": "blob", "mode": "100644", "sha": sha})
		}
		writeJSON(w, 200, map[string]any{"tree": list, "truncated": false})
	case strings.HasPrefix(op, "git/blobs/"):
		b, ok := s.blobs[strings.TrimPrefix(op, "git/blobs/")]
		if !ok {
			notFound(w)
			return
		}
		writeJSON(w, 200, map[string]string{"content": base64.StdEncoding.EncodeToString(b), "encoding": "base64"})
	case op == "git/blobs":
		b, _ := base64.StdEncoding.DecodeString(fmt.Sprint(in["content"]))
		writeJSON(w, 201, map[string]string{"sha": s.putBlob(b)})
	case op == "git/trees":
		files := map[string]string{}
		for k, v := range s.trees[fmt.Sprint(in["base_tree"])] {
			files[k] = v
		}
		entries, _ := in["tree"].([]any)
		for _, e := range entries {
			m := e.(map[string]any)
			path := fmt.Sprint(m["path"])
			switch {
			case m["content"] != nil:
				files[path] = s.putBlob([]byte(fmt.Sprint(m["content"])))
			case m["sha"] == nil:
				delete(files, path)
			default:
				files[path] = fmt.Sprint(m["sha"])
			}
		}
		writeJSON(w, 201, map[string]string{"sha": s.putTree(files)})
	case op == "git/commits":
		var parents []string
		for _, p := range in["parents"].([]any) {
			parents = append(parents, fmt.Sprint(p))
		}
		sha := s.id(fmt.Sprint(in["tree"]))
		s.commits[sha] = commit{tree: fmt.Sprint(in["tree"]), parents: parents, message: fmt.Sprint(in["message"])}
		writeJSON(w, 201, map[string]string{"sha": sha})
	case strings.HasPrefix(op, "git/refs/heads/") && r.Method == http.MethodPatch:
		branch := strings.TrimPrefix(op, "git/refs/heads/")
		sha := fmt.Sprint(in["sha"])
		cur := s.refs[repo][branch]
		if c := s.commits[sha]; len(c.parents) == 0 || c.parents[0] != cur {
			writeJSON(w, 422, map[string]string{"message": "Update is not a fast forward"})
			return
		}
		s.refs[repo][branch] = sha
		writeJSON(w, 200, map[string]any{"object": map[string]string{"sha": sha}})
	case op == "git/refs":
		branch := strings.TrimPrefix(fmt.Sprint(in["ref"]), "refs/heads/")
		if _, exists := s.refs[repo][branch]; exists {
			writeJSON(w, 422, map[string]string{"message": "Reference already exists"})
			return
		}
		s.refs[repo][branch] = fmt.Sprint(in["sha"])
		writeJSON(w, 201, map[string]any{"ref": in["ref"]})
	case op == "pulls":
		s.PRs = append(s.PRs, PR{Head: fmt.Sprint(in["head"]), Base: fmt.Sprint(in["base"]), Title: fmt.Sprint(in["title"]), Body: fmt.Sprint(in["body"])})
		writeJSON(w, 201, map[string]string{"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, len(s.PRs))})
	case strings.HasPrefix(op, "zipball/"):
		c, ok := s.commits[strings.TrimPrefix(op, "zipball/")]
		if !ok {
			notFound(w)
			return
		}
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		top := strings.ReplaceAll(repo, "/", "-") + "-abc123/"
		for path, sha := range s.trees[c.tree] {
			f, _ := zw.Create(top + path)
			_, _ = f.Write(s.blobs[sha])
		}
		_ = zw.Close()
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(buf.Bytes())
	default:
		notFound(w)
	}
}
