package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// ZoneCreator is the one path that creates a domain's DNS zone. A new
// zone publishes the fleet nameservers as its NS set and apex NS records.
type ZoneCreator struct {
	db        *sql.DB
	zones     *repo.DnsZoneRepo
	snapshots *ClusterSnapshotBuilder
}

func NewZoneCreator(db *sql.DB) *ZoneCreator {
	return &ZoneCreator{db: db, zones: repo.NewDnsZoneRepo(db), snapshots: NewClusterSnapshotBuilder(nil)}
}

// ErrDomainRemoved refuses a zone for a domain that was removed meanwhile.
var ErrDomainRemoved = errors.New("the domain was removed")

// EnsureZone returns the domain's zone, creating it when there is none.
// An existing zone is returned unchanged. Without configured fleet
// nameservers it returns ErrFleetNameserversUnset and creates nothing.
// A new zone must fit in every DNS cluster snapshot; otherwise it returns
// ErrDNSClusterCapacity and creates nothing. A removed domain gets no zone
// (ErrDomainRemoved).
func (c *ZoneCreator) EnsureZone(ctx context.Context, domain *models.Domain) (*models.DnsZone, error) {
	zone, err := c.zones.FindByDomainID(ctx, domain.ID)
	if err != nil {
		return nil, fmt.Errorf("find DNS zone for %s: %w", domain.Name, err)
	}
	if zone != nil {
		// Older installations can still have a zone for a removed domain.
		current, err := repo.NewDomainRepo(c.db).FindByID(ctx, domain.ID)
		if err != nil {
			return nil, fmt.Errorf("read the zone's domain: %w", err)
		}
		if current == nil || current.Status == models.DomainStatusDeleted {
			return nil, ErrDomainRemoved
		}
		return zone, nil
	}
	// The capacity check and the insert share one transaction under the
	// fleet lock, so two creations cannot both reserve the last space.
	err = repo.WithDNSFleetActivationLock(ctx, c.db, func(tx *sql.Tx) error {
		zone, err = c.ensureZoneTx(ctx, tx, domain)
		return err
	})
	if errors.Is(err, ErrFleetNameserversUnset) || errors.Is(err, ErrDNSClusterCapacity) ||
		errors.Is(err, ErrZoneDeletionPending) || errors.Is(err, ErrDomainRemoved) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("create DNS zone for %s: %w", domain.Name, err)
	}
	return zone, nil
}

// ensureZoneTx shares the caller's domain transaction. The caller must
// hold the fleet lock so capacity is reserved by the inserted zone.
func (c *ZoneCreator) ensureZoneTx(ctx context.Context, tx *sql.Tx, domain *models.Domain) (*models.DnsZone, error) {
	// The caller may have read the domain before its removal committed. The
	// row lock holds off a removal until this transaction ends.
	current, err := repo.NewDomainRepo(tx).FindByIDForUpdate(ctx, domain.ID)
	if err != nil {
		return nil, fmt.Errorf("read the zone's domain: %w", err)
	}
	if current == nil || current.Status == models.DomainStatusDeleted {
		return nil, ErrDomainRemoved
	}
	zone, err := c.zones.FindByDomainIDTx(ctx, tx, domain.ID)
	if err != nil || zone != nil {
		return zone, err
	}
	var dedicated bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM accounts WHERE id=$1 AND kind='static')", current.AccountID).Scan(&dedicated); err != nil {
		return nil, fmt.Errorf("read DNS eligibility: %w", err)
	}
	if dedicated {
		return nil, nil
	}
	return c.createZoneTx(ctx, tx, domain)
}

// createZoneTx creates the zone of a domain that has none. The caller holds
// the fleet lock and the domain's row lock in tx, and has decided that the
// domain may have a zone.
func (c *ZoneCreator) createZoneTx(ctx context.Context, tx *sql.Tx, domain *models.Domain) (*models.DnsZone, error) {
	canonical := *domain
	canonical.Name = domainname.LookupNames([]string{domain.Name})[0]
	domain = &canonical
	if err := domainname.CheckZoneName(domain.Name); err != nil {
		return nil, err
	}
	// Until zones carry ownership generations, an old removal still in
	// flight could land on the new zone.
	pending, err := repo.ZoneDeletionPending(ctx, tx, domain.Name)
	if err != nil {
		return nil, err
	}
	if pending {
		return nil, ErrZoneDeletionPending
	}
	fleet, err := loadFleetNameserversTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err := checkZoneCapacity(ctx, tx, c.snapshots, domain); err != nil {
		return nil, err
	}
	ns := fleet.AbsoluteNames()
	return c.zones.CreateWithApexNSTx(ctx, tx, &models.DnsZone{
		DomainID:    domain.ID,
		Status:      models.DnsZoneStatusActive,
		Nameservers: ns,
		AdminEmail:  "admin." + domain.Name + ".",
		Serial:      1,
		Refresh:     3600,
		Retry:       900,
		Expire:      1209600,
		MinimumTTL:  300,
	}, ns)
}

// checkZoneCapacity refuses a zone for domain that would not fit in every
// DNS cluster snapshot, staged candidates included. Call it under the DNS
// fleet lock in the transaction that creates the zone or its domain.
func checkZoneCapacity(ctx context.Context, tx *sql.Tx, snapshots *ClusterSnapshotBuilder, domain *models.Domain) error {
	primary, err := dnsPrimaryOf(ctx, tx, domain.ID)
	if err != nil || primary == uuid.Nil {
		return err
	}
	membership, err := LoadClusterMembership(ctx, tx)
	if err != nil {
		return err
	}
	return snapshots.CheckCapacity(ctx, tx, membership, domain.Name, primary)
}

// dnsPrimaryOf returns the DNS-enabled node that will serve the domain's
// zone as primary, or uuid.Nil when its account has no such node.
func dnsPrimaryOf(ctx context.Context, tx *sql.Tx, domainID uuid.UUID) (uuid.UUID, error) {
	var node uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT a.node_id FROM domains d
		JOIN accounts a ON a.id = d.account_id
		JOIN nodes n ON n.id = a.node_id AND n.dns_enabled
		WHERE d.id = $1`, domainID).Scan(&node)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, nil
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("find DNS primary: %w", err)
	}
	return node, nil
}
