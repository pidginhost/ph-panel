package service

import (
	"context"
	"errors"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// NameserverRecordSkipped is why an import leaves out a record at a fleet
// nameserver's name.
const NameserverRecordSkipped = "nameserver address managed by the panel"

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
	parent := domainname.LookupNames([]string{zone})
	names := make([]string, 0, len(fleet.Entries))
	for _, e := range fleet.Entries {
		names = append(names, e.Name)
	}
	owners := map[string]bool{}
	for _, name := range domainname.LookupNames(names) {
		if domainname.Covers(parent, name) {
			owners[name] = true
		}
	}
	return owners, nil
}

// IsNameserverRecord reports whether a record named name in zone is at one of
// owners, as FleetNameserverOwners returns them.
func IsNameserverRecord(owners map[string]bool, name, zone string) bool {
	return len(owners) > 0 && owners[domainname.RecordName(name, zone)]
}
