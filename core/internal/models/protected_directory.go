package models

import (
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

type ProtectedDirectory struct {
	ID        uuid.UUID                `json:"id"`
	AccountID uuid.UUID                `json:"account_id"`
	DomainID  uuid.UUID                `json:"domain_id"`
	Path      string                   `json:"path"`
	Realm     string                   `json:"realm"`
	Users     []ProtectedDirectoryUser `json:"users,omitempty"`
	CreatedAt time.Time                `json:"created_at"`
	UpdatedAt time.Time                `json:"updated_at"`
	// NotApplied is set in listings for a stored folder the node cannot
	// protect (see ValidProtectedPath), so it is open to visitors.
	NotApplied bool `json:"not_applied,omitempty"`
}

// ValidProtectedPath reports whether the node accepts a cleaned folder path.
// It refuses the whole account's web configuration over one it does not.
func ValidProtectedPath(p string) bool {
	return !strings.Contains(p, "..") && !strings.ContainsAny(p, `?#;${}'"\`) && !ReservedSitePath(p) &&
		strings.IndexFunc(p, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

// DefaultProtectedRealm is the sign-in message of a folder without its own.
const DefaultProtectedRealm = "Protected Area"

// ValidProtectedRealm reports whether the node accepts a trimmed sign-in
// message. nginx reads "off" as no password and $ as a variable.
func ValidProtectedRealm(realm string) bool {
	return realm != "off" && !strings.Contains(realm, "$") && strings.IndexFunc(realm, unicode.IsControl) < 0
}

// RedirectOnProtectedPath reports whether the node would render a redirect
// and a protected folder as one nginx location, which it refuses. Whole-site
// protection has no location, and rule redirects run before locations.
func RedirectOnProtectedPath(redirect DomainRedirect, protectedPath string) bool {
	if protectedPath == "/" || IsRuleRedirect(redirect.SourcePath, redirect.TargetURL) {
		return false
	}
	if redirect.PreservePath {
		return redirect.SourcePath == protectedPath+"/"
	}
	return redirect.SourcePath == protectedPath
}

type ProtectedDirectoryUser struct {
	ID                   uuid.UUID `json:"id"`
	ProtectedDirectoryID uuid.UUID `json:"protected_directory_id"`
	Username             string    `json:"username"`
	PasswordHash         string    `json:"-"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}
