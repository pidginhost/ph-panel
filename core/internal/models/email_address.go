package models

import "strings"

// Size limits from RFC 5321 section 4.5.3.1.
const (
	MaxEmailLocalPartLength = 64
	MaxEmailAddressLength   = 254
)

// ValidEmailLocalPart accepts the dot-atom subset of RFC 5321 local parts
// the mail node supports: dot-separated atoms of ASCII letters, digits,
// "_", "-", "+" and "=". The node renders addresses into Postfix maps, the
// Dovecot passwd-file, a mailbox path, and rspamd's UCL config, and every
// other atext character is syntax in one of those ("%" and "!" route mail
// in Postfix, "#" starts a map comment, "/" splits the path, "$", "{" and
// "}" start variables, "'" and "|" quote or pipe). The agent enforces the
// same rule and refuses a tenant's whole mail config on a mismatch, so the
// two must stay identical.
func ValidEmailLocalPart(local string) bool {
	if local == "" || len(local) > MaxEmailLocalPartLength {
		return false
	}
	for _, atom := range strings.Split(local, ".") {
		if atom == "" {
			return false
		}
		for i := 0; i < len(atom); i++ {
			if !emailLocalPartByte(atom[i]) {
				return false
			}
		}
	}
	return true
}

func emailLocalPartByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	default:
		return c == '_' || c == '-' || c == '+' || c == '='
	}
}

// ValidEmailDomain accepts a lower-case host name of at least two labels.
// A single-label name such as "localhost" would reach the node's own
// local delivery instead of a hosted domain.
func ValidEmailDomain(domain string) bool {
	return validDNSHostname(domain) && strings.Contains(domain, ".")
}

// ParseEmailAddress splits addr into its local part and lower-case domain
// and reports whether both are supported. Nothing is trimmed: callers
// normalise user input before parsing, so any whitespace left is an error.
func ParseEmailAddress(addr string) (local, domain string, ok bool) {
	if len(addr) > MaxEmailAddressLength || strings.Count(addr, "@") != 1 {
		return "", "", false
	}
	local, domain, _ = strings.Cut(addr, "@")
	domain = strings.ToLower(domain)
	if !ValidEmailLocalPart(local) || !ValidEmailDomain(domain) {
		return "", "", false
	}
	return local, domain, true
}
