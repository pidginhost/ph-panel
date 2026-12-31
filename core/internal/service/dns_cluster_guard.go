package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

var (
	// ErrClusterMoveUnavailable refuses changing an account's node while
	// the DNS cluster is active, except for a static account without a
	// zone, or once any of its zones was published, until account moves
	// get transfer barriers.
	ErrClusterMoveUnavailable = errors.New("moving this account to another node requires the later DNS account move feature")
	// ErrClusterNodeInUse refuses deleting a node the cluster depends on,
	// or changing its addresses, DNS setting or type.
	ErrClusterNodeInUse = repo.ErrClusterNodeInUse
	// ErrZoneDeletionPending refuses recreating, moving or restoring zones
	// whose earlier deletion some holder has not confirmed yet.
	ErrZoneDeletionPending = repo.ErrZoneDeletionPending
	// ErrNodeZoneDeletionPending refuses changing or deleting a node whose
	// only tie to the cluster is a zone removal it has not confirmed.
	ErrNodeZoneDeletionPending = repo.ErrNodeZoneDeletionPending
	// ErrSignedZoneMove refuses moving DNSSEC-signed zones to another
	// primary, clustered or not: their keys stay on the current primary.
	ErrSignedZoneMove = errors.New("moving an account with DNSSEC-signed zones to another node requires the later DNSSEC key migration feature")
	// ErrDNSSECStatusUnreadable refuses moving an account off a node whose
	// zones' DNSSEC state cannot be read, so signing cannot be ruled out.
	ErrDNSSECStatusUnreadable = errors.New("cannot read DNSSEC status from the source node; bring it back or turn DNS off on it first")
)

// DNSClusterGuard refuses the ownership and node changes that the DNS
// cluster cannot follow yet. The cluster is active while two or more
// distinct nodes publish or are being staged or cleaned up as publishers;
// that membership and job state is the only switch.
type DNSClusterGuard struct{}

// Active reports whether the cluster is active as of tx. Callers that
// act on the answer hold the fleet lock in tx, so activation cannot race
// them. A read failure is an error, never "inactive".
func (g *DNSClusterGuard) Active(ctx context.Context, tx *sql.Tx) (bool, error) {
	ids, err := clusterPublishers(ctx, tx)
	if err != nil {
		return false, err
	}
	return len(ids) >= 2, nil
}

// clusterPublishers lists active publishers, staging candidates and the
// candidates a canceling stage is still cleaning up.
func clusterPublishers(ctx context.Context, tx *sql.Tx) ([]uuid.UUID, error) {
	m, err := LoadClusterMembership(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("check DNS cluster membership: %w", err)
	}
	job, err := repo.UnfinishedNSStageJob(ctx, tx, false)
	if err != nil {
		return nil, fmt.Errorf("check DNS cluster stage: %w", err)
	}
	ids := m.publishers()
	if job != nil {
		ids = append(ids, job.Candidates...)
	}
	return sortedNodeIDs(ids), nil
}

// CheckAccountMove takes the fleet lock in tx and refuses changing
// accountID's node while the cluster is active (a static account without
// a zone excepted), while any of its zones was ever confirmed on its
// primary (publishers may hold it, and the confirmation cannot follow a
// move before 2C), or while a deletion of one of its zones is
// unconfirmed. Call it before locking the account
// row: activation takes the fleet lock before reading accounts.
func (g *DNSClusterGuard) CheckAccountMove(ctx context.Context, tx *sql.Tx, accountID uuid.UUID) error {
	if err := repo.LockDNSFleetActivation(ctx, tx); err != nil {
		return err
	}
	active, err := g.Active(ctx, tx)
	if err != nil {
		return err
	}
	if active {
		// Every zone is created under the fleet lock, also the one an owner
		// turns on for a static site, so the answer holds until tx ends.
		exempt, err := staticWithoutZones(ctx, tx, accountID)
		if err != nil {
			return err
		}
		if !exempt {
			return ErrClusterMoveUnavailable
		}
	}
	var confirmed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dns_zones z JOIN domains d ON d.id = z.domain_id
		WHERE d.account_id = $1 AND d.status <> 'deleted' AND z.primary_confirmed_node_id IS NOT NULL)`, accountID).Scan(&confirmed); err != nil {
		return fmt.Errorf("check published zones of account %s: %w", accountID, err)
	}
	if confirmed {
		return ErrClusterMoveUnavailable
	}
	pending, err := repo.AccountZoneDeletionPending(ctx, tx, accountID)
	if err != nil {
		return err
	}
	if pending {
		return ErrZoneDeletionPending
	}
	return nil
}

// staticWithoutZones reports whether accountID is a static account with no
// zone on any of its domains, removed domains included: publishers may
// still hold those.
func staticWithoutZones(ctx context.Context, tx *sql.Tx, accountID uuid.UUID) (bool, error) {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts a WHERE a.id = $1 AND a.kind = 'static'
		AND NOT EXISTS (SELECT 1 FROM dns_zones z JOIN domains d ON d.id = z.domain_id WHERE d.account_id = a.id))`,
		accountID).Scan(&ok); err != nil {
		return false, fmt.Errorf("check DNS zones of static account %s: %w", accountID, err)
	}
	return ok, nil
}

// CheckNodeChange refuses changing the addresses, DNS setting or type of
// a node the cluster depends on: a publisher (active, staging or
// canceling) or a DNS-enabled primary with zones while the cluster is
// active, and a primary of confirmed zones or a pending deletion holder at
// any time. Turning DNS on alone, and other edits, pass. The caller holds
// the node row lock; the fleet lock is taken after it.
func (g *DNSClusterGuard) CheckNodeChange(ctx context.Context, tx *sql.Tx, before, after *models.Node) error {
	same := before.IPAddress == after.IPAddress && before.IPv6Address == after.IPv6Address && before.NodeType == after.NodeType
	// Turning DNS on alone adds zones to the inventory; the capacity check
	// after the update decides it.
	if same && (before.DNSEnabled == after.DNSEnabled || after.DNSEnabled) {
		return nil
	}
	if err := repo.LockDNSFleetActivation(ctx, tx); err != nil {
		return err
	}
	ids, err := clusterPublishers(ctx, tx)
	if err != nil {
		return err
	}
	active := len(ids) >= 2
	var primary, confirmed, pending bool
	if err := tx.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM dns_zones z JOIN domains d ON d.id = z.domain_id
			JOIN accounts a ON a.id = d.account_id WHERE a.node_id = $1 AND d.status <> 'deleted'),
		EXISTS (SELECT 1 FROM dns_zones z JOIN domains d ON d.id = z.domain_id
			WHERE z.primary_confirmed_node_id = $1 AND d.status <> 'deleted'),
		EXISTS (SELECT 1 FROM dns_cluster_tombstones WHERE node_id = $1 AND acked_at IS NULL)`, before.ID).Scan(&primary, &confirmed, &pending); err != nil {
		return fmt.Errorf("check DNS cluster roles of node %s: %w", before.ID, err)
	}
	// Only a node serving DNS is the primary of its accounts' zones.
	primary = primary && (before.DNSEnabled || after.DNSEnabled)
	switch {
	case confirmed || (active && (primary || slices.Contains(ids, before.ID))):
		return ErrClusterNodeInUse
	case pending:
		return ErrNodeZoneDeletionPending
	}
	return nil
}

// DNSSECStatusReader reads a zone's DNSSEC state from a node's agent.
type DNSSECStatusReader interface {
	DNSSECStatus(ctx context.Context, nodeID uuid.UUID, req *agentv1.DNSSECStatusRequest) (*agentv1.DNSSECStatusResponse, error)
}

// CheckSignedZones refuses moving accountID off nodeID when any of its
// zones is DNSSEC-signed there. Only a DNS-enabled node can sign; an
// unreadable status refuses with ErrDNSSECStatusUnreadable.
func CheckSignedZones(ctx context.Context, db repo.DBTX, reader DNSSECStatusReader, accountID, nodeID uuid.UUID) error {
	rows, err := db.QueryContext(ctx, `SELECT d.name FROM dns_zones z JOIN domains d ON d.id = z.domain_id
		JOIN nodes n ON n.id = $2 AND n.dns_enabled
		WHERE d.account_id = $1 AND d.status <> 'deleted' ORDER BY d.name`, accountID, nodeID)
	if err != nil {
		return fmt.Errorf("list zones to move: %w", err)
	}
	var zones []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return fmt.Errorf("list zones to move: %w", err)
		}
		zones = append(zones, name)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fmt.Errorf("list zones to move: %w", err)
	}
	for _, zone := range zones {
		if reader == nil {
			return fmt.Errorf("%w (%s)", ErrDNSSECStatusUnreadable, zone)
		}
		resp, err := reader.DNSSECStatus(ctx, nodeID, &agentv1.DNSSECStatusRequest{Zone: zone})
		switch {
		case err != nil:
			return fmt.Errorf("%w (%s: %w)", ErrDNSSECStatusUnreadable, zone, err)
		case !resp.GetSuccess():
			return fmt.Errorf("%w (%s: %s)", ErrDNSSECStatusUnreadable, zone, resp.GetMessage())
		case resp.GetStatus().GetEnabled():
			return fmt.Errorf("%w: %s is signed", ErrSignedZoneMove, zone)
		}
	}
	return nil
}
