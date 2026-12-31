package service

import (
	"context"
	"errors"
	"strings"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// FleetNameserverOwners returns the names of the current fleet nameservers
// inside zone, absolute, in lower case and without the trailing dot. It is
// empty while the fleet is unset. Every domain on the panel resolves through
// these names, so only the operator may decide what they point at.
func FleetNameserverOwners(ctx context.Context, q repo.DBTX, zone string) (map[string]bool, error) {
	fleet, err := loadFleetNameserversTx(ctx, q)
	if errors.Is(err, ErrFleetNameserversUnset) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	zone = lowerWithoutDot(zone)
	owners := map[string]bool{}
	for _, e := range fleet.Entries {
		name := lowerWithoutDot(e.Name)
		if name == zone || strings.HasSuffix(name, "."+zone) {
			owners[name] = true
		}
	}
	return owners, nil
}

// IsNameserverRecord reports whether a record named name in zone is at one of
// owners, as FleetNameserverOwners returns them. The name is read as
// NormalizeDNSRecordName reads it: one that ends in the zone's name is a full
// name, with or without the final dot.
func IsNameserverRecord(owners map[string]bool, name, zone string) bool {
	if len(owners) == 0 {
		return false
	}
	zone = lowerWithoutDot(zone)
	name = strings.ToLower(unescapeDNSName(DNSOwnerName(name)))
	switch {
	case name == "" || name == "@":
		name = zone
	case strings.HasSuffix(name, "."):
		name = strings.TrimSuffix(name, ".")
	case name != zone && !strings.HasSuffix(name, "."+zone):
		name += "." + zone
	}
	return owners[name]
}

func lowerWithoutDot(name string) string {
	return strings.TrimSuffix(strings.ToLower(name), ".")
}

// unescapeDNSName resolves the zone file escapes in name, since \110s1 is
// served as ns1. An escaped dot is part of a label and stays escaped.
func unescapeDNSName(name string) string {
	var out strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] == '\\' {
			ch, n, err := readDNSEscape(name[i+1:])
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
