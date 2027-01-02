package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/net/publicsuffix"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Refusals to turn on a zone for a static site.
var (
	ErrNotStaticAccount     = errors.New("the domain does not belong to a static account")
	ErrDomainIsAlias        = errors.New("the domain is another name of a site; turn DNS on for the site's own domain")
	ErrDomainNotRegistrable = errors.New("only a registrable domain can have its own zone here, not a name below one")
	ErrNodeDNSDisabled      = errors.New("DNS is off on the account's node")
	// ErrNodeAddressMissing refuses a zone that would lack the address of
	// the site or of a fleet nameserver.
	ErrNodeAddressMissing = errors.New("no node address for a name in the zone")
	// ErrNameserverRecordConflict refuses to go on while a CNAME takes the
	// name of a fleet nameserver: no address may stand next to it (RFC 1034
	// 3.6.2).
	ErrNameserverRecordConflict = errors.New("a CNAME record is at the name of a panel nameserver; delete it in the account's DNS tab, then complete the zone")
)

// StaticZoneChange is what EnableStaticZone changed.
type StaticZoneChange struct {
	Created bool
	// AddedNameservers are the fleet nameservers that got an address an
	// existing zone lacked.
	AddedNameservers []string
}

const staticZoneAddressTTL = 3600

// EnableStaticZone gives the static site domainID its own DNS zone, with
// address records for the site, its aliases inside the zone and the fleet
// nameservers inside the zone. It is the only path that gives a static
// account a zone. A zone that exists only gets the nameserver addresses it
// lacks, such as those of one that joined the fleet since. The caller adds
// the CAA records and publishes the domain.
func (c *ZoneCreator) EnableStaticZone(ctx context.Context, domainID uuid.UUID) (zone *models.DnsZone, change StaticZoneChange, err error) {
	err = repo.WithDNSFleetActivationLock(ctx, c.db, func(tx *sql.Tx) error {
		domain, node, err := lockStaticZoneSite(ctx, tx, domainID)
		if err != nil {
			return err
		}
		if zone, err = c.zones.LockByDomainIDTx(ctx, tx, domain.ID); err != nil {
			return fmt.Errorf("find DNS zone: %w", err)
		}
		if zone == nil {
			if zone, err = c.createZoneTx(ctx, tx, domain); err != nil {
				return err
			}
			change.Created = true
			return addStaticZoneAddresses(ctx, tx, zone, domain, node)
		}
		records := repo.NewDnsRecordRepoTx(tx, zone.ID)
		change.AddedNameservers, err = addMissingNameservers(ctx, records, zone, domain)
		if err != nil || len(change.AddedNameservers) == 0 {
			return err
		}
		if err := records.IncrementZoneSerial(ctx); err != nil {
			return fmt.Errorf("raise the zone's serial: %w", err)
		}
		if zone, err = c.zones.FindByDomainIDTx(ctx, tx, domain.ID); err != nil {
			return fmt.Errorf("read the changed DNS zone: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, StaticZoneChange{}, fmt.Errorf("turn on DNS for domain %s: %w", domainID, err)
	}
	return zone, change, nil
}

// lockStaticZoneSite returns the domain and the node that serves its site and
// will serve its zone, or why the domain cannot have one. The account is
// locked before the domain, as other site changes do, so its addresses and
// node stay as read until tx ends. Both locks are shared because the DNS
// passes take the same two in the other order while they hold the zone, which
// the caller locks next. CAAService.SetEnabled also updates the domain while
// it holds the zone, which could deadlock with this, but its route serves only
// hosting accounts.
func lockStaticZoneSite(ctx context.Context, tx *sql.Tx, domainID uuid.UUID) (*models.Domain, *models.Node, error) {
	domains := repo.NewDomainRepo(tx)
	domain, err := domains.FindByID(ctx, domainID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the zone's domain: %w", err)
	}
	if domain == nil {
		return nil, nil, ErrDomainRemoved
	}
	account, err := repo.NewAccountRepo(tx).FindByIDForShare(ctx, domain.AccountID)
	if err != nil {
		return nil, nil, fmt.Errorf("lock the domain's account: %w", err)
	}
	domain, err = domains.FindForDelivery(ctx, domainID)
	if err != nil {
		return nil, nil, fmt.Errorf("lock the zone's domain: %w", err)
	}
	if domain == nil || domain.Status == models.DomainStatusDeleted {
		return nil, nil, ErrDomainRemoved
	}
	if account == nil || account.Kind != models.KindStatic {
		return nil, nil, ErrNotStaticAccount
	}
	if domain.Type == models.DomainTypeParked {
		return nil, nil, ErrDomainIsAlias
	}
	name := domainname.LookupNames([]string{domain.Name})[0]
	if registrable, err := publicsuffix.EffectiveTLDPlusOne(name); err != nil || registrable != name {
		return nil, nil, ErrDomainNotRegistrable
	}
	if account.NodeID == nil {
		return nil, nil, ErrNodeDNSDisabled
	}
	node, err := repo.FindNodeByIDTx(ctx, tx, *account.NodeID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the account's node: %w", err)
	}
	if node == nil || !node.DNSEnabled {
		return nil, nil, ErrNodeDNSDisabled
	}
	return domain, node, nil
}

func addStaticZoneAddresses(ctx context.Context, tx *sql.Tx, zone *models.DnsZone, domain *models.Domain, node *models.Node) error {
	origin := domainname.LookupNames([]string{domain.Name})[0]
	site, err := lookupAccountAddresses(ctx, repo.NewNodeRepo(tx), domain.AccountID, node.ID)
	if err != nil {
		return fmt.Errorf("look up the site's addresses: %w", err)
	}
	aliases, err := aliasesInZone(ctx, tx, domain)
	if err != nil {
		return err
	}
	addrs := map[string]siteAddresses{origin: site}
	for _, name := range aliases {
		addrs[name] = site
	}
	nameservers, err := nameserversInZone(ctx, tx, origin)
	if err != nil {
		return err
	}
	// Last, so that a nameserver's name always answers with its own node.
	for name, nodeID := range nameservers {
		if addrs[name], err = nameserverAddresses(ctx, tx, name, nodeID); err != nil {
			return err
		}
	}
	records := repo.NewDnsRecordRepoTx(tx, zone.ID)
	for name, a := range addrs {
		if err := createZoneAddresses(ctx, records, zone.ID, origin, name, a); err != nil {
			return err
		}
	}
	return nil
}

// addMissingNameservers adds the addresses that the current fleet nameservers
// lack in the zone and returns the names it changed. Nobody may write those
// records by hand once the nameserver is in the fleet. An address that is
// there stays.
func addMissingNameservers(ctx context.Context, records *repo.DnsRecordRepo, zone *models.DnsZone, domain *models.Domain) ([]string, error) {
	origin := domainname.LookupNames([]string{domain.Name})[0]
	nameservers, err := nameserversInZone(ctx, records.Query(), origin)
	if err != nil || len(nameservers) == 0 {
		return nil, err
	}
	current, err := records.ListByZone(ctx, zone.ID)
	if err != nil {
		return nil, fmt.Errorf("list the zone's records: %w", err)
	}
	have := map[string]*struct{ v4, v6 []string }{}
	for name := range nameservers {
		have[name] = &struct{ v4, v6 []string }{}
	}
	for _, rec := range current {
		name := domainname.RecordName(rec.Name, origin)
		at := have[name]
		if at == nil {
			continue
		}
		switch dnsRecordType(rec.Type) {
		case "A":
			at.v4 = append(at.v4, rec.Content)
		case "AAAA":
			at.v6 = append(at.v6, rec.Content)
		case "CNAME":
			return nil, fmt.Errorf("%w: %s", ErrNameserverRecordConflict, name)
		}
	}
	var changed []string
	for _, name := range slices.Sorted(maps.Keys(nameservers)) {
		at := have[name]
		var add siteAddresses
		switch {
		case len(at.v4) == 0 && len(at.v6) == 0:
			add, err = nameserverAddresses(ctx, records.Query(), name, nameservers[name])
		case len(at.v4) == 0 || len(at.v6) == 0:
			add, err = otherNodeAddress(ctx, records.Query(), nameservers[name], at.v4, at.v6)
			if err == nil && add == (siteAddresses{}) {
				continue
			}
		default:
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := createZoneAddresses(ctx, records, zone.ID, origin, name, add); err != nil {
			return nil, err
		}
		changed = append(changed, name)
	}
	return changed, nil
}

// otherNodeAddress returns the node's address of the family a nameserver has
// no record of. It is empty when the node has none, or when the records of
// the other family are not exactly the node's address: then someone chose
// where the name points.
func otherNodeAddress(ctx context.Context, q repo.DBTX, nodeID uuid.UUID, v4, v6 []string) (siteAddresses, error) {
	node, err := repo.FindNodeByIDTx(ctx, q, nodeID)
	if err != nil {
		return siteAddresses{}, fmt.Errorf("read a nameserver's node: %w", err)
	}
	if node == nil {
		return siteAddresses{}, nil
	}
	other := func(address string) func(string) bool {
		return func(content string) bool { return !sameAddress(content, address) }
	}
	if node.IPAddress == "" || node.IPv6Address == "" ||
		slices.ContainsFunc(v4, other(node.IPAddress)) || slices.ContainsFunc(v6, other(node.IPv6Address)) {
		return siteAddresses{}, nil
	}
	if len(v4) == 0 {
		return siteAddresses{v4: node.IPAddress}, nil
	}
	return siteAddresses{v6: node.IPv6Address}, nil
}

// sameAddress reports whether a and b are one address, however it is spelled.
func sameAddress(a, b string) bool {
	x, errX := netip.ParseAddr(a)
	y, errY := netip.ParseAddr(b)
	return errX == nil && errY == nil && x == y
}

// createZoneAddresses adds the A and AAAA records of name, a full name in the
// zone origin.
func createZoneAddresses(ctx context.Context, records *repo.DnsRecordRepo, zoneID uuid.UUID, origin, name string, a siteAddresses) error {
	// Nodes from before address checks can hold a value that is not one.
	v4, err := models.ValidateNodeIPv4(a.v4)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrNodeAddressMissing, name, err)
	}
	v6, err := models.ValidateNodeIPv6(a.v6)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrNodeAddressMissing, name, err)
	}
	if v4 == "" && v6 == "" {
		return fmt.Errorf("%w: %s", ErrNodeAddressMissing, name)
	}
	owner := "@"
	if name != origin {
		owner = strings.TrimSuffix(name, "."+origin)
	}
	for rtype, content := range map[string]string{"A": v4, "AAAA": v6} {
		if content == "" {
			continue
		}
		rec := &models.DnsRecord{ZoneID: zoneID, Type: rtype, Name: owner, Content: content, TTL: staticZoneAddressTTL}
		if err := records.Create(ctx, rec); err != nil {
			return fmt.Errorf("create %s record of %s: %w", rtype, name, err)
		}
	}
	return nil
}

// aliasesInZone returns the full names of the site's aliases below its domain.
func aliasesInZone(ctx context.Context, q repo.DBTX, site *models.Domain) ([]string, error) {
	aliases, err := repo.NewDomainRepo(q).ListParkedOn(ctx, site.ID)
	if err != nil {
		return nil, err
	}
	origin := domainname.LookupNames([]string{site.Name})
	var names []string
	for _, alias := range aliases {
		if name := domainname.LookupNames([]string{alias.Name})[0]; domainname.Covers(origin, name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// nameserversInZone maps the full names of the current fleet nameservers
// inside the zone origin to their nodes. It is empty while the fleet is unset.
func nameserversInZone(ctx context.Context, q repo.DBTX, origin string) (map[string]uuid.UUID, error) {
	fleet, err := loadFleetNameserversTx(ctx, q)
	if err != nil && !errors.Is(err, ErrFleetNameserversUnset) {
		return nil, err
	}
	nodes := map[string]uuid.UUID{}
	for _, e := range fleet.Entries {
		if name := domainname.LookupNames([]string{e.Name})[0]; domainname.Covers([]string{origin}, name) {
			nodes[name] = e.NodeID
		}
	}
	return nodes, nil
}

// nameserverAddresses returns the current addresses of a nameserver's node,
// its IPv6 address too: the DNS server answers on all of them.
func nameserverAddresses(ctx context.Context, q repo.DBTX, name string, nodeID uuid.UUID) (siteAddresses, error) {
	node, err := repo.FindNodeByIDTx(ctx, q, nodeID)
	if err != nil {
		return siteAddresses{}, fmt.Errorf("read the node of nameserver %s: %w", name, err)
	}
	if node == nil {
		return siteAddresses{}, fmt.Errorf("%w: %s", ErrNodeAddressMissing, name)
	}
	return siteAddresses{v4: node.IPAddress, v6: node.IPv6Address}, nil
}
