package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
)

const staticZoneAddressTTL = 3600

// EnableStaticZone gives the static site domainID its own DNS zone, with
// address records for the site, its aliases inside the zone and the fleet
// nameservers inside the zone. It is the only path that gives a static
// account a zone. A site that has one keeps it unchanged; created tells the
// two apart. The caller adds the CAA records and publishes the domain.
func (c *ZoneCreator) EnableStaticZone(ctx context.Context, domainID uuid.UUID) (zone *models.DnsZone, created bool, err error) {
	err = repo.WithDNSFleetActivationLock(ctx, c.db, func(tx *sql.Tx) error {
		domain, err := repo.NewDomainRepo(tx).FindByIDForUpdate(ctx, domainID)
		if err != nil {
			return fmt.Errorf("read the zone's domain: %w", err)
		}
		if domain == nil || domain.Status == models.DomainStatusDeleted {
			return ErrDomainRemoved
		}
		node, err := staticZoneNode(ctx, tx, domain)
		if err != nil {
			return err
		}
		if zone, err = c.zones.FindByDomainIDTx(ctx, tx, domain.ID); err != nil {
			return fmt.Errorf("find DNS zone: %w", err)
		}
		if zone != nil {
			return nil
		}
		if zone, err = c.createZoneTx(ctx, tx, domain); err != nil {
			return err
		}
		created = true
		return addStaticZoneAddresses(ctx, tx, zone, domain, node)
	})
	if err != nil {
		return nil, false, fmt.Errorf("turn on DNS for domain %s: %w", domainID, err)
	}
	return zone, created, nil
}

// staticZoneNode returns the node that serves the domain's site and will
// serve its zone, or why the domain cannot have one.
func staticZoneNode(ctx context.Context, tx *sql.Tx, domain *models.Domain) (*models.Node, error) {
	account, err := repo.NewAccountRepo(tx).FindByID(ctx, domain.AccountID)
	if err != nil {
		return nil, fmt.Errorf("read the domain's account: %w", err)
	}
	if account == nil || account.Kind != models.KindStatic {
		return nil, ErrNotStaticAccount
	}
	if domain.Type == models.DomainTypeParked {
		return nil, ErrDomainIsAlias
	}
	name := domainname.LookupNames([]string{domain.Name})[0]
	if registrable, err := publicsuffix.EffectiveTLDPlusOne(name); err != nil || registrable != name {
		return nil, ErrDomainNotRegistrable
	}
	if account.NodeID == nil {
		return nil, ErrNodeDNSDisabled
	}
	node, err := repo.FindNodeByIDTx(ctx, tx, *account.NodeID)
	if err != nil {
		return nil, fmt.Errorf("read the account's node: %w", err)
	}
	if node == nil || !node.DNSEnabled {
		return nil, ErrNodeDNSDisabled
	}
	return node, nil
}

func addStaticZoneAddresses(ctx context.Context, tx *sql.Tx, zone *models.DnsZone, domain *models.Domain, node *models.Node) error {
	origin := domainname.LookupNames([]string{domain.Name})[0]
	site, err := lookupAccountAddresses(ctx, repo.NewNodeRepo(tx), domain.AccountID, node.ID)
	if err != nil {
		return fmt.Errorf("look up the site's addresses: %w", err)
	}
	if site.v4 == node.IPAddress && site.v6 == "" {
		site.v6 = node.IPv6Address
	}
	aliases, err := repo.NewDomainRepo(tx).ListParkedOn(ctx, domain.ID)
	if err != nil {
		return err
	}
	addrs := map[string]siteAddresses{origin: site}
	for _, alias := range aliases {
		name := domainname.LookupNames([]string{alias.Name})[0]
		if domainname.Covers([]string{origin}, name) {
			addrs[name] = site
		}
	}
	// Last, so that a nameserver's name always answers with its own node.
	if err := addNameserverAddresses(ctx, tx, origin, addrs); err != nil {
		return err
	}
	records := repo.NewDnsRecordRepoTx(tx, zone.ID)
	for name, a := range addrs {
		// Nodes from before address checks can hold a value that is not one.
		if a.v4, err = models.ValidateNodeIPv4(a.v4); err != nil {
			return fmt.Errorf("%w: %s: %w", ErrNodeAddressMissing, name, err)
		}
		if a.v6, err = models.ValidateNodeIPv6(a.v6); err != nil {
			return fmt.Errorf("%w: %s: %w", ErrNodeAddressMissing, name, err)
		}
		if a.v4 == "" && a.v6 == "" {
			return fmt.Errorf("%w: %s", ErrNodeAddressMissing, name)
		}
		owner := "@"
		if name != origin {
			owner = strings.TrimSuffix(name, "."+origin)
		}
		for rtype, content := range map[string]string{"A": a.v4, "AAAA": a.v6} {
			if content == "" {
				continue
			}
			rec := &models.DnsRecord{ZoneID: zone.ID, Type: rtype, Name: owner, Content: content, TTL: staticZoneAddressTTL}
			if err := records.Create(ctx, rec); err != nil {
				return fmt.Errorf("create %s record of %s: %w", rtype, name, err)
			}
		}
	}
	return nil
}

// addNameserverAddresses sets in addrs the current node addresses of every
// fleet nameserver inside the zone origin.
func addNameserverAddresses(ctx context.Context, tx *sql.Tx, origin string, addrs map[string]siteAddresses) error {
	owners, err := FleetNameserverOwners(ctx, tx, origin)
	if err != nil {
		return err
	}
	fleet, err := loadFleetNameserversTx(ctx, tx)
	if err != nil {
		return err
	}
	for _, e := range fleet.Entries {
		name := domainname.LookupNames([]string{e.Name})[0]
		if !owners[name] {
			continue
		}
		node, err := repo.FindNodeByIDTx(ctx, tx, e.NodeID)
		if err != nil {
			return fmt.Errorf("read the node of nameserver %s: %w", name, err)
		}
		if node == nil {
			return fmt.Errorf("%w: %s", ErrNodeAddressMissing, name)
		}
		addrs[name] = siteAddresses{v4: node.IPAddress, v6: node.IPv6Address}
	}
	return nil
}
