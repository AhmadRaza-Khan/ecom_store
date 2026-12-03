package github_test

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/github"
	"github.com/sooquna/sooquna/internal/platform/github/githubtest"
)

func TestNew(t *testing.T) {
	a, err := github.New(github.Config{}, nil)
	require.NoError(t, err)
	assert.Nil(t, a, "no App id: GitHub sync is off")

	_, err = github.New(github.Config{AppID: "1", PrivateKey: "nope"}, nil)
	require.Error(t, err)

	// PKCS#8 keys, and keys pasted with literal \n, work too.
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	pemKey := strings.ReplaceAll(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "\n", `\n`)
	a, err = github.New(github.Config{AppID: "1", Slug: "sooquna", ClientID: "cid", PrivateKey: pemKey}, nil)
	require.NoError(t, err)
	assert.Equal(t, "sooquna", a.Slug())
	assert.Equal(t, "https://github.com/apps/sooquna/installations/new?state=s+1", a.InstallURL("s 1"))
	assert.Equal(t, "https://github.com/login/oauth/authorize?client_id=cid&redirect_uri=https%3A%2F%2Fapi%2Fcb&state=st", a.AuthorizeURL("st", "https://api/cb"))
}

func TestApp(t *testing.T) {
	gh := githubtest.New(t)
	gh.Install(7, "acme")
	gh.User("code", 7)
	first := gh.Repo(7, "acme/theme", "main", map[string]string{"layout/theme.liquid": "<html>", "README.md": "hi"})
	a, err := github.New(gh.Config(), gh.Client())
	require.NoError(t, err)
	ctx := t.Context()

	in, err := a.Installation(ctx, 7)
	require.NoError(t, err)
	assert.Equal(t, "acme", in.Account.Login)
	_, err = a.Installation(ctx, 8)
	require.ErrorIs(t, err, github.ErrNotFound)

	list, err := a.UserInstallations(ctx, "code", "https://api/cb")
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, int64(7), list[0].ID)
	_, err = a.UserInstallations(ctx, "wrong", "")
	require.ErrorContains(t, err, "The code is incorrect")

	repos, err := a.Repos(ctx, 7)
	require.NoError(t, err)
	require.Len(t, repos, 1)
	assert.Equal(t, "acme/theme", repos[0].FullName)
	branches, err := a.Branches(ctx, 7, "acme/theme")
	require.NoError(t, err)
	assert.Equal(t, []string{"main"}, branches)

	head, err := a.Head(ctx, 7, "acme/theme", "main")
	require.NoError(t, err)
	assert.Equal(t, first, head)
	_, err = a.Head(ctx, 7, "acme/theme", "nope")
	require.ErrorIs(t, err, github.ErrNotFound)
	_, err = a.Head(ctx, 7, "acme/other", "main")
	require.ErrorIs(t, err, github.ErrNotFound, "a repository the installation wasn't given")

	files, err := a.Files(ctx, 7, "acme/theme", head)
	require.NoError(t, err)
	assert.Equal(t, github.BlobSHA([]byte("<html>")), files["layout/theme.liquid"])
	b, err := a.Blob(ctx, 7, "acme/theme", files["README.md"])
	require.NoError(t, err)
	assert.Equal(t, "hi", string(b))
	all, err := a.Archive(ctx, 7, "acme/theme", head)
	require.NoError(t, err)
	assert.Equal(t, map[string][]byte{"layout/theme.liquid": []byte("<html>"), "README.md": []byte("hi")}, all, "the archive's top folder is removed")
	_, err = a.Archive(ctx, 7, "acme/theme", "0000")
	require.ErrorIs(t, err, github.ErrNotFound)

	// A commit with text, a binary file and a deletion; then the branch.
	bin := []byte{0x89, 'P', 'N', 'G', 0, 1, 2}
	c, err := a.Commit(ctx, 7, "acme/theme", head, "Update", []github.Change{
		{Path: "layout/theme.liquid", Content: []byte("<html lang>")},
		{Path: "assets/logo.png", Content: bin},
		{Path: "README.md", Delete: true},
	})
	require.NoError(t, err)
	assert.Equal(t, first, gh.Head("acme/theme", "main"), "a commit doesn't move the branch")
	require.NoError(t, a.MoveBranch(ctx, 7, "acme/theme", "main", c))
	assert.Equal(t, []string{"assets/logo.png", "layout/theme.liquid"}, gh.Paths("acme/theme", "main"))
	got, _ := gh.File("acme/theme", "main", "assets/logo.png")
	assert.Equal(t, string(bin), got)
	assert.Equal(t, "Update", gh.Message(c))

	// Not a fast-forward: someone pushed meanwhile.
	stale, err := a.Commit(ctx, 7, "acme/theme", head, "Old", nil)
	require.NoError(t, err)
	require.ErrorIs(t, a.MoveBranch(ctx, 7, "acme/theme", "main", stale), github.ErrNotFastForward)

	require.NoError(t, a.CreateBranch(ctx, 7, "acme/theme", "sooquna/x", stale))
	assert.Equal(t, stale, gh.Head("acme/theme", "sooquna/x"))
	var ae *github.APIError
	require.ErrorAs(t, a.CreateBranch(ctx, 7, "acme/theme", "sooquna/x", stale), &ae)
	assert.Equal(t, http.StatusUnprocessableEntity, ae.Status)
	assert.Contains(t, ae.Error(), "Reference already exists")
	url, err := a.PullRequest(ctx, 7, "acme/theme", "sooquna/x", "main", "Title", "Body")
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/acme/theme/pull/1", url)
	assert.Equal(t, []githubtest.PR{{Head: "sooquna/x", Base: "main", Title: "Title", Body: "Body"}}, gh.PullRequests())

	// One installation token for all of it.
	n := gh.RequestCount()
	_, err = a.Head(ctx, 7, "acme/theme", "main")
	require.NoError(t, err)
	assert.Equal(t, n+1, gh.RequestCount())
}

func TestErrors(t *testing.T) {
	status, msg := 0, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/access_tokens") {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`))
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"message":"` + msg + `"}`))
	}))
	t.Cleanup(srv.Close)
	cfg := githubtest.New(t).Config()
	cfg.API = srv.URL
	a, err := github.New(cfg, srv.Client())
	require.NoError(t, err)

	status, msg = http.StatusForbidden, "Resource not accessible by integration"
	_, err = a.Repos(t.Context(), 1)
	require.ErrorIs(t, err, github.ErrNoAccess)
	status, msg = http.StatusForbidden, "API rate limit exceeded"
	_, err = a.Repos(t.Context(), 1)
	var ae *github.APIError
	require.ErrorAs(t, err, &ae, "rate limits aren't access problems")
	status, msg = http.StatusInternalServerError, "boom"
	_, err = a.Archive(t.Context(), 1, "a/b", "c")
	require.ErrorAs(t, err, &ae)
	assert.False(t, errors.Is(err, github.ErrNotFound))
}

func TestBlobSHAAndSignature(t *testing.T) {
	// git hash-object of "hello\n".
	assert.Equal(t, "ce013625030ba8dba906f756967f9e9ca394464a", github.BlobSHA([]byte("hello\n")))

	body := []byte(`{"zen":"hi"}`)
	m := hmac.New(sha256.New, []byte("s3cret"))
	m.Write(body)
	sig := "sha256=" + hex.EncodeToString(m.Sum(nil))
	assert.True(t, github.ValidSignature("s3cret", body, sig))
	assert.False(t, github.ValidSignature("other", body, sig))
	assert.False(t, github.ValidSignature("", body, sig), "no secret: nothing is trusted")
	assert.False(t, github.ValidSignature("s3cret", body, strings.TrimPrefix(sig, "sha256=")))
	assert.False(t, github.ValidSignature("s3cret", body, "sha256=zz"))
}
