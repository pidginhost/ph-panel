package account

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestOverlapsProtectedDirectory(t *testing.T) {
	pd := func(paths ...string) []models.ProtectedDirectory {
		out := make([]models.ProtectedDirectory, 0, len(paths))
		for _, p := range paths {
			out = append(out, models.ProtectedDirectory{Path: p})
		}
		return out
	}

	cases := []struct {
		name      string
		rulePath  string
		protected []models.ProtectedDirectory
		want      bool
	}{
		{"no protected dirs", "/downloads", nil, false},
		{"unrelated dir", "/downloads", pd("/private"), false},
		{"same as protected", "/private", pd("/private"), true},
		{"child of protected", "/private/sub", pd("/private"), true},
		{"protected stored with trailing slash", "/private/sub", pd("/private/"), true},
		// A rule that is a PARENT of a protected dir is safe: the protected
		// dir keeps its longer ^~ prefix and its auth still wins for its
		// own subtree, so the rule must NOT be rejected.
		{"parent of protected", "/private", pd("/private/sub"), false},
		// Sibling sharing a name prefix must not be treated as nested.
		{"sibling name prefix", "/privatestuff", pd("/private"), false},
		// Whole-site (root) protection covers every path.
		{"root protected", "/downloads", pd("/"), true},
		{"matches one of several", "/a/secret", pd("/x", "/a", "/y"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, overlapsProtectedDirectory(tc.rulePath, tc.protected))
		})
	}
}

func TestDirectoryIndexRulesOverlapProtectedPath(t *testing.T) {
	rules := func(paths ...string) []models.DomainDirectoryIndexRule {
		out := make([]models.DomainDirectoryIndexRule, 0, len(paths))
		for _, p := range paths {
			out = append(out, models.DomainDirectoryIndexRule{Path: p})
		}
		return out
	}

	cases := []struct {
		name          string
		protectedPath string
		rules         []models.DomainDirectoryIndexRule
		want          bool
	}{
		{"no rules", "/private", nil, false},
		{"same path", "/private", rules("/private"), true},
		{"rule nested under protected", "/private", rules("/private/downloads"), true},
		{"protected root covers all rules", "/", rules("/downloads"), true},
		{"rule parent of protected is safe", "/private/downloads", rules("/private"), false},
		{"sibling prefix is safe", "/private", rules("/privatestuff"), false},
		{"matches one of several", "/private", rules("/public", "/private/files"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, directoryIndexRulesOverlapProtectedPath(tc.protectedPath, tc.rules))
		})
	}
}
