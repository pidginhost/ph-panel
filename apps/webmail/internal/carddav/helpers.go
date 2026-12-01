// Package-local validators previously imported from
// `apps/webmail/internal/domain/contact`. The domain package is
// removed in Phase 7-A2 once the agent's CardDAV daemon is the only
// CardDAV store; the agent backend still needs the slug + resource
// shape checks before forming the proxied request, so the helpers
// live here.

package carddav

import (
	"regexp"
)

// MaxRawVCardBytes caps a single vCard resource body. Mirrors the
// agent's `internal/dav/backend/import.go` cap so the panel rejects
// oversize bodies before round-tripping through the agent.
const MaxRawVCardBytes = 1 << 18

var (
	validSlugRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	validResourceRE = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,200}\.vcf$`)
)

// ValidSlug reports whether s matches the agent's CardDAV slug rule.
func ValidSlug(s string) bool {
	return validSlugRE.MatchString(s)
}

// ValidResourceName reports whether name matches the agent's
// per-resource shape (ASCII identifier ending in `.vcf`).
func ValidResourceName(name string) bool {
	return validResourceRE.MatchString(name)
}
