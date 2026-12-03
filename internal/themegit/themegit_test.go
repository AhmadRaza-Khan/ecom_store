package themegit

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/github"
)

func TestValidate(t *testing.T) {
	in := ConnectInput{Repo: " acme/theme ", Branch: "feature/x", Path: "/themes/main/"}
	assert.NoError(t, in.validate())
	assert.Equal(t, "acme/theme", in.Repo)
	assert.Equal(t, "themes/main", in.Path)
	for _, bad := range []ConnectInput{
		{Repo: "acme", Branch: "main"},
		{Repo: "acme/theme", Branch: "a..b"},
		{Repo: "acme/theme", Branch: "main", Path: "../up"},
		{Repo: "acme/theme", Branch: "main", Path: "a//b"},
		{Repo: "acme/theme", Branch: ""},
	} {
		assert.Error(t, bad.validate(), "%+v", bad)
	}
}

func TestCommitMessage(t *testing.T) {
	assert.Equal(t, "Update: a\n\n- a\n", commitMessage("Update", []string{"a"}))
	paths := make([]string, 60)
	for i := range paths {
		paths[i] = fmt.Sprintf("f%d", i)
	}
	msg := commitMessage("Update", paths)
	assert.True(t, strings.HasPrefix(msg, "Update: 60 files\n"))
	assert.Contains(t, msg, "… and 10 more")
	assert.Less(t, weight("snippets/a.liquid"), weight("sections/a.liquid"))
	assert.Less(t, weight("sections/a.liquid"), weight("templates/index.json"))
}

func TestGitHubErrors(t *testing.T) {
	assert.NoError(t, githubErr(nil))
	var e *errs.Error
	assert.ErrorAs(t, githubErr(fmt.Errorf("%w: x", github.ErrNotFound)), &e)
	assert.Equal(t, "github_not_found", e.Code)
	assert.ErrorAs(t, githubErr(github.ErrNoAccess), &e)
	assert.Equal(t, "github_no_access", e.Code)
	other := errors.New("boom")
	assert.Equal(t, other, githubErr(other))
	assert.Equal(t, "boom", errMessage(other))
	assert.Equal(t, ErrNotAvailable.Message, errMessage(ErrNotAvailable))
	assert.Equal(t, "b", firstNonEmpty("", "b"))
	assert.Empty(t, firstNonEmpty())
}
