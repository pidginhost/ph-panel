package domainname

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// RecordName returns the full name a DNS record named name has in zone:
// absolute, canonical as LookupNames gives it, without the trailing dot.
// name can be relative, "@" or empty for the zone itself, or full: one that
// ends in the zone's name is a full name with or without the final dot.
func RecordName(name, zone string) string {
	zone = LookupNames([]string{zone})[0]
	name = strings.ToLower(unescapeName(OwnerName(name)))
	switch {
	case name == "" || name == "@":
		return zone
	case strings.HasSuffix(name, "."):
		return strings.TrimSuffix(name, ".")
	case Covers([]string{zone}, name):
		return name
	}
	return name + "." + zone
}

// OwnerName maps the labels of a record owner to the form DNS uses. Owner
// labels may contain underscores or wildcards, so each label is mapped on its
// own, without hosted-domain syntax for the whole name. IDNA separators are
// split first, so that service labels do not prevent the mapping and the root
// label still tells absolute from relative owners.
func OwnerName(name string) string {
	name = strings.NewReplacer("。", ".", "．", ".", "｡", ".").Replace(name)
	labels := strings.Split(name, ".")
	mapped := LookupNames(labels)
	for i, label := range labels {
		// LookupNames trims each label. A final escaped blank is data.
		if strings.HasSuffix(label, " ") && EndsWithEscape(label[:len(label)-1]) {
			mapped[i] = strings.ToLower(label)
		}
	}
	return strings.Join(mapped, ".")
}

// EndsWithEscape reports whether s ends in a backslash that escapes what
// follows it.
func EndsWithEscape(s string) bool {
	return (len(s)-len(strings.TrimRight(s, "\\")))%2 != 0
}

// ReadEscape reads the escape after a backslash: \DDD is the byte with that
// decimal value, any other character stands for itself. It returns the byte
// and how many characters of s it used.
func ReadEscape(s string) (byte, int, error) {
	if s == "" {
		return 0, 0, errors.New("backslash at the end of the value")
	}
	if s[0] < '0' || s[0] > '9' {
		if s[0] < 0x20 || s[0] == 0x7f {
			return 0, 0, fmt.Errorf("control character %#x in the value; write it as \\DDD", s[0])
		}
		return s[0], 1, nil
	}
	if len(s) < 3 || !allDigits(s[:3]) {
		return 0, 0, errors.New(`a \DDD escape needs three digits`)
	}
	n, err := strconv.ParseUint(s[:3], 10, 8)
	if err != nil {
		return 0, 0, fmt.Errorf(`escape \%s is above 255`, s[:3])
	}
	return byte(n), 3, nil
}

// unescapeName resolves the zone file escapes in name, since \110s1 is
// served as ns1. An escaped dot is part of a label and stays escaped.
func unescapeName(name string) string {
	var out strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] == '\\' {
			ch, n, err := ReadEscape(name[i+1:])
			if err == nil {
				i += n
				if ch == '.' {
					out.WriteByte('\\')
				}
				out.WriteByte(ch)
				continue
			}
		}
		out.WriteByte(name[i])
	}
	return out.String()
}
