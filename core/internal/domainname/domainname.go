// Package domainname validates and canonicalises the hostnames tenants
// host on the panel: domains, parked domains, subdomain FQDNs.
package domainname

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/net/idna"
)

var (
	// ErrInvalid means the input is not a hostname a domain can have.
	ErrInvalid = errors.New("invalid domain name")
	// ErrReserved means the name sits under a top-level domain that never
	// resolves on the public internet.
	ErrReserved = errors.New("reserved domain name")
	// ErrTooLong means the name is valid but too long to be served as a
	// DNS zone (MaxZoneNameLength).
	ErrTooLong      = errors.New("domain_name_too_long")
	ErrTaken        = errors.New("domain_already_exists")
	ErrForeignOwner = errors.New("domain_owned_by_another_account")
)

// maxNameLength is the longest presentation-format name without the
// trailing dot: 255 octets on the wire (RFC 1035 3.1) less the length
// octets and the root label.
const maxNameLength = 253

// longestGeneratedOwnerPrefix is the longest owner the panel or the agent
// writes in front of a zone's name: the DKIM key "phpanel._domainkey.",
// from the agent's fixed selector. The service test
// TestMaxZoneNameLengthFitsGeneratedNames checks it against every
// generated record.
const longestGeneratedOwnerPrefix = "phpanel._domainkey."

// MaxZoneNameLength is the longest domain the panel hosts as a DNS zone,
// 234 characters: one more and the zone's DKIM owner name would pass
// maxNameLength, so its record could never be served.
const MaxZoneNameLength = maxNameLength - len(longestGeneratedOwnerPrefix)

// reservedTLDs are special-use or local-only top-level domains. A name
// under one of them never resolves publicly, cannot get a public
// certificate, and on the node could shadow a local service.
var reservedTLDs = map[string]string{
	"localhost":   "RFC 6761 loopback name",
	"localdomain": "loopback alias in /etc/hosts on most distributions",
	"local":       "RFC 6762 multicast DNS",
	"internal":    "private-use TLD reserved by ICANN",
	"invalid":     "RFC 6761 invalid name",
	"onion":       "RFC 7686 Tor onion service",
	"alt":         "RFC 9476 non-DNS namespace",
	"arpa":        "infrastructure domain, including home.arpa (RFC 8375)",
}

// Normalize returns the canonical form of a hostname: IDNA A-labels
// (UTS 46 lookup mapping, the same conversion net/http and the netguard
// package apply), lower case, no trailing dot. It rejects anything that
// is not a DNS hostname of at least two labels: letters, digits and
// hyphens only (RFC 1123 2.1), labels of 1-63 octets, 253 octets in
// total, and a top-level label that is not all digits, so an IPv4
// address is never taken for a name. Names under a special-use or
// local-only TLD return ErrReserved.
func Normalize(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("%w: empty name", ErrInvalid)
	}
	ascii, err := idna.Lookup.ToASCII(name)
	if err != nil {
		return "", fmt.Errorf("%w: %q: %v", ErrInvalid, raw, err)
	}
	ascii = strings.TrimSuffix(ascii, ".")
	if len(ascii) > maxNameLength {
		return "", fmt.Errorf("%w: %q is longer than %d characters", ErrInvalid, raw, maxNameLength)
	}
	labels := strings.Split(ascii, ".")
	for _, label := range labels {
		if !validLabel(label) {
			return "", fmt.Errorf("%w: %q has an invalid label %q", ErrInvalid, raw, label)
		}
	}
	tld := labels[len(labels)-1]
	if why, ok := reservedTLDs[tld]; ok {
		return "", fmt.Errorf("%w: .%s is a %s", ErrReserved, tld, why)
	}
	if len(labels) < 2 {
		return "", fmt.Errorf("%w: %q is a single-label name", ErrInvalid, raw)
	}
	if allDigits(tld) {
		return "", fmt.Errorf("%w: %q ends in a numeric label", ErrInvalid, raw)
	}
	return ascii, nil
}

// CheckZoneName refuses a name whose DNS representation is too long for a zone.
// Subdomains live in their parent's zone and are not limited by it.
func CheckZoneName(name string) error {
	// Operator and adoption callers can supply absolute or IDNA names.
	name = LookupNames([]string{name})[0]
	if len(name) > MaxZoneNameLength {
		return fmt.Errorf("%w: %d characters, at most %d", ErrTooLong, len(name), MaxZoneNameLength)
	}
	return nil
}

// Covers reports whether name equals one of hosts or sits under one.
// Both sides must already be canonical.
func Covers(hosts []string, name string) bool {
	for _, host := range hosts {
		if host == "" {
			continue
		}
		if name == host || strings.HasSuffix(name, "."+host) {
			return true
		}
	}
	return false
}

// Ancestors returns the proper parent names of name that still have at
// least two labels, nearest first: "a.b.example.com" gives
// "b.example.com" and "example.com".
func Ancestors(name string) []string {
	labels := strings.Split(name, ".")
	var out []string
	for i := 1; i+2 <= len(labels); i++ {
		out = append(out, strings.Join(labels[i:], "."))
	}
	return out
}

// LookupNames canonicalises lookup keys without rejecting legacy special-use
// names. Admission validation belongs at the API and import boundaries.
func LookupNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.ToLower(strings.TrimSpace(name))
		if ascii, err := idna.Lookup.ToASCII(name); err == nil {
			name = ascii
		}
		out = append(out, strings.TrimSuffix(name, "."))
	}
	return out
}

func validLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for i := 0; i < len(label); i++ {
		c := label[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

func allDigits(label string) bool {
	for i := 0; i < len(label); i++ {
		if label[i] < '0' || label[i] > '9' {
			return false
		}
	}
	return label != ""
}
