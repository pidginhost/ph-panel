package models_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestValidGitRepoName(t *testing.T) {
	for _, n := range []string{"site", "my-repo", "repo_1", "v1.2", "App"} {
		assert.True(t, models.ValidGitRepoName(n), n)
	}
	for _, n := range []string{"", "a/b", "a b", "a;b", "../x", "a$b"} {
		assert.False(t, models.ValidGitRepoName(n), n)
	}
}

func TestValidGitRelativePath(t *testing.T) {
	for _, p := range []string{"repositories/site", "public_html", "a/b/c", "repo"} {
		assert.True(t, models.ValidGitRelativePath(p), p)
	}
	for _, p := range []string{
		"", "/abs/path", "~/x", "../escape", "a/../../etc", "a/./b", "a//b", "a\\b",
		" repo", "repo ", "x\x00y",
	} {
		assert.False(t, models.ValidGitRelativePath(p), p)
	}
}

func TestValidGitCloneURL(t *testing.T) {
	for _, u := range []string{
		"",
		"https://github.com/o/r.git",
		"HTTPS://github.com/o/r.git",
		"https://gitlab.com/g/p",
	} {
		assert.True(t, models.ValidGitCloneURL(u), u)
	}
	for _, u := range []string{
		"git://x.com/r", "GIT://x.com/r", // plaintext and unauthenticated; the agent refuses it
		"ssh://git@x/r", "git@x:r.git", "file:///etc/passwd", "ext::sh -c id",
		"https://x.com/r; rm -rf /", "https://x.com/r\nrm", "http://x.com/r",
		"https://", "https://:443/r.git", "https://user@github.com/o/r.git",
		"https://token:secret@github.com/o/r.git", " https://github.com/o/r.git",
		"https://github.com/o/r.git ", "https://github.com/o/r.git\x00",
		"https://[::1]/repo.git", "nonsense",
	} {
		assert.False(t, models.ValidGitCloneURL(u), u)
	}
}

func TestGitCloneURLUsesGitProtocol(t *testing.T) {
	for _, u := range []string{"git://x.com/r", "GIT://x.com/r"} {
		assert.True(t, models.GitCloneURLUsesGitProtocol(u), u)
	}
	for _, u := range []string{"", "https://x.com/r", "ssh://git@x/r", "https://x.com/git://r"} {
		assert.False(t, models.GitCloneURLUsesGitProtocol(u), u)
	}
}

func TestValidGitBranch(t *testing.T) {
	for _, b := range []string{"", "main", "release/1.2", "feature-x", "v1.0.0"} {
		assert.True(t, models.ValidGitBranch(b), b)
	}
	for _, b := range []string{
		"-x",
		"--upload-pack=evil",
		" main",
		"main ",
		"a b",
		"a~b",
		"a^b",
		"a:b",
		"a..b",
		"a?b",
		"a*b",
		"a[b",
		"a\\b",
		"@",
		"a@{b",
		"a//b",
		"a/",
		"a.",
		".a",
		"a/.b",
		"a.lock",
		"a/b.lock",
		"a\x00b",
		"a\x1fb",
	} {
		assert.False(t, models.ValidGitBranch(b), b)
	}
}
