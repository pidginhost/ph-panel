package models

import (
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// GitRepository is a tenant-owned Git repository. The panel stores the
// metadata; the agent's GitService performs clone/pull/deploy as the
// tenant. RepoPath and DeployPath are relative to the tenant home.
type GitRepository struct {
	ID                uuid.UUID  `json:"id"`
	AccountID         uuid.UUID  `json:"account_id"`
	Name              string     `json:"name"`
	RepoPath          string     `json:"repo_path"`
	CloneURL          string     `json:"clone_url"`
	DeployPath        string     `json:"deploy_path"`
	DefaultBranch     string     `json:"default_branch"`
	LastCommit        string     `json:"last_commit"`
	LastCommitMessage string     `json:"last_commit_message"`
	LastCommitAt      *time.Time `json:"last_commit_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

const (
	GitRepoNameMaxLen = 100
	GitRepoPathMaxLen = 512
	GitMaxPerAccount  = 100
)

// ValidGitRepoName accepts a short identifier (letters, digits, dash,
// underscore, dot) — not a path.
func ValidGitRepoName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > GitRepoNameMaxLen {
		return false
	}
	for _, r := range name {
		isLetter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if !isLetter && !isDigit && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}

// ValidGitRelativePath accepts a clean, relative, home-contained path
// (no leading slash, no "." or ".." segments, no NUL/backslash). The
// agent re-validates containment before any filesystem access.
func ValidGitRelativePath(p string) bool {
	if p == "" || len(p) > GitRepoPathMaxLen {
		return false
	}
	if p != strings.TrimSpace(p) {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") {
		return false
	}
	if strings.ContainsAny(p, "\x00\\") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// ValidGitCloneURL mirrors the agent's ValidateCloneURL: empty (init) or
// an https:// URL with a host and no shell/transport injection.
func ValidGitCloneURL(raw string) bool {
	if raw == "" {
		return true
	}
	if raw != strings.TrimSpace(raw) {
		return false
	}
	if len(raw) > 2048 {
		return false
	}
	if hasASCIIControl(raw) {
		return false
	}
	if strings.ContainsAny(raw, " ;|&$`<>()'\"\\") {
		return false
	}
	if strings.Contains(raw, "::") {
		return false
	}
	lower := strings.ToLower(raw)
	if !strings.HasPrefix(lower, "https://") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Opaque != "" {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	if u.User != nil {
		return false
	}
	return u.Host != "" && u.Hostname() != ""
}

// GitCloneURLUsesGitProtocol reports whether raw uses the plaintext git://
// transport, which the agent no longer clones or pulls from.
func GitCloneURLUsesGitProtocol(raw string) bool {
	return strings.HasPrefix(strings.ToLower(raw), "git://")
}

// ValidGitBranch mirrors the agent's ValidateBranch: empty or a ref that
// cannot be parsed as an option or break the ref grammar.
func ValidGitBranch(branch string) bool {
	if branch == "" {
		return true
	}
	if branch != strings.TrimSpace(branch) {
		return false
	}
	if len(branch) > 255 {
		return false
	}
	if strings.HasPrefix(branch, "-") || branch == "@" {
		return false
	}
	if hasASCIIControl(branch) {
		return false
	}
	if strings.ContainsAny(branch, " ~^:?*[\\") {
		return false
	}
	if strings.Contains(branch, "..") || strings.Contains(branch, "@{") || strings.Contains(branch, "//") {
		return false
	}
	if strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") {
		return false
	}
	for _, component := range strings.Split(branch, "/") {
		if component == "" || strings.HasPrefix(component, ".") || strings.HasSuffix(component, ".lock") {
			return false
		}
	}
	return true
}

func hasASCIIControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
