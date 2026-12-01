// Package-local validators previously imported from
// `apps/webmail/internal/domain/calendar`. The domain package is
// removed in Phase 7-A2 once the agent's CalDAV daemon is the only
// CalDAV store; the agent backend still needs the slug + resource +
// body-size shape checks before forming the proxied request, so the
// helpers live here.

package caldav

import (
	"regexp"
)

// MaxRawICalBytes caps a single iCalendar resource body the agent's
// CalDAV store accepts. Mirrors the agent's
// `internal/dav/backend/import.go` cap so the panel rejects oversize
// bodies before round-tripping through the agent.
const MaxRawICalBytes = 1 << 20

var (
	validSlugRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	validResourceRE = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,200}\.ics$`)
)

// ValidSlug reports whether s matches the agent's CalDAV slug rule.
func ValidSlug(s string) bool {
	return validSlugRE.MatchString(s)
}

// ValidResourceName reports whether name matches the agent's
// per-resource shape (ASCII identifier ending in `.ics`).
func ValidResourceName(name string) bool {
	return validResourceRE.MatchString(name)
}
