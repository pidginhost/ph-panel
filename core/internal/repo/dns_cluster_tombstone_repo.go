package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
)

// ErrZoneDeletionPending refuses creating, moving or restoring a zone
// while an earlier deletion of it has not been confirmed by every node
// that held it.
var ErrZoneDeletionPending = errors.New("this DNS zone is still being removed from the nameservers; try again once the removal completes")

// ErrZoneHoldsNameservers refuses deleting a zone with a record at a fleet
// nameserver's name: every domain that uses the nameserver would stop resolving.
var ErrZoneHoldsNameservers = errors.New("this DNS zone holds the panel's nameservers; move the nameservers to other names first")

// primary_delete values of a tombstone.
const (
	TombstonePrimaryPending = "pending"
	TombstonePrimaryDeleted = "deleted"
	TombstoneSecondary      = "none"
)

// DNSClusterTombstone is one holder's part of a zone deletion.
type DNSClusterTombstone struct {
	DeletionID       uuid.UUID
	Zone             string
	NodeID           uuid.UUID
	AccountID        uuid.UUID
	Primary          bool
	TenantDeleted    bool
	PrimaryDelete    string
	TargetGeneration int64
	TargetDigest     []byte
	Attempts         int
}

// CheckNameserverZones returns ErrZoneHoldsNameservers when the zone of
// domainID, or a zone of accountID (pass uuid.Nil for the other), has a
// record at the name of a fleet nameserver. A zone that is only a parent of
// the name may go: anyone can add the parent before the panel hosts it.
// RecordZoneDeletions runs it for every deletion; a caller that tells the
// node, or queues work for it, before that must run it first.
func CheckNameserverZones(ctx context.Context, q DBTX, domainID, accountID uuid.UUID) error {
	names, err := fleetNameserverNames(ctx, q)
	if err != nil || len(names) == 0 {
		return err
	}
	// Names are compared in Go: legacy domain rows and records are not
	// stored in one canonical form.
	rows, err := q.QueryContext(ctx, `
		SELECT DISTINCT d.name, r.name FROM dns_records r
		JOIN dns_zones z ON z.id = r.zone_id JOIN domains d ON d.id = z.domain_id
		WHERE d.id = $1 OR d.account_id = $2`, domainID, accountID)
	if err != nil {
		return fmt.Errorf("check nameserver zones: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var zone, record string
		if err := rows.Scan(&zone, &record); err != nil {
			return fmt.Errorf("check nameserver zones: %w", err)
		}
		// A stored full name outside the zone is not served from it.
		name := domainname.RecordName(record, zone)
		if slices.Contains(names, name) && domainname.Covers(domainname.LookupNames([]string{zone}), name) {
			return ErrZoneHoldsNameservers
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("check nameserver zones: %w", err)
	}
	return nil
}

// fleetNameserverNames returns the canonical names in the fleet nameserver
// setting, which the service package owns; none while it is unset.
func fleetNameserverNames(ctx context.Context, q DBTX) ([]string, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = 'dns.nameservers'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && raw == "") {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load fleet nameservers: %w", err)
	}
	var doc struct {
		Entries []struct {
			Name string `json:"name"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, fmt.Errorf("decode fleet nameservers: %w", err)
	}
	names := make([]string, 0, len(doc.Entries))
	for _, e := range doc.Entries {
		names = append(names, e.Name)
	}
	return domainname.LookupNames(names), nil
}

// RecordZoneDeletions records a tombstone for every node that may hold
// the zones about to be deleted: the zone of domainID, or every zone of
// accountID (pass uuid.Nil for the other). Holders are the DNS-enabled
// primary, the confirmed primary, and the active fleet nameservers and
// candidates of a stage that is staging or still being canceled (a
// canceled stage finished only after its candidates applied their
// withdrawal) that were ever sent a snapshot: a node never enrolled cannot
// hold a copy. A fleet without cluster history records nothing; its
// deletion stays event driven. It refuses with ErrZoneHoldsNameservers,
// writing nothing, when one of the zones has a record at a fleet nameserver's name.
// Call it in the deleting transaction, before the rows go.
func RecordZoneDeletions(ctx context.Context, q DBTX, domainID, accountID uuid.UUID, tenantDeleted bool) error {
	if err := CheckNameserverZones(ctx, q, domainID, accountID); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `
		WITH history AS (
			SELECT 1 FROM dns_cluster_node_state WHERE desired_generation > 0
			UNION ALL SELECT 1 FROM node_dns_identity WHERE desired_generation > 0 OR applied_generation > 0
		), listed AS (
			SELECT (e->>'node_id')::uuid AS node_id FROM system_settings s,
				jsonb_array_elements(COALESCE(s.value::jsonb->'entries', '[]'::jsonb)) e
				WHERE s.key = 'dns.nameservers'
			UNION SELECT unnest(candidates) FROM dns_ns_stage_jobs WHERE phase IN ('staging', 'canceling')
		), holders AS (
			SELECT l.node_id FROM listed l
			WHERE EXISTS (SELECT 1 FROM dns_cluster_node_state s WHERE s.node_id = l.node_id AND s.desired_generation > 0)
			   OR EXISTS (SELECT 1 FROM node_dns_identity i WHERE i.node_id = l.node_id
			              AND (i.desired_generation > 0 OR i.applied_generation > 0))
		), gone AS MATERIALIZED (
			SELECT gen_random_uuid() AS deletion_id, lower(d.name) AS zone, a.id AS account_id,
			       CASE WHEN n.dns_enabled THEN a.node_id END AS primary_node,
			       z.primary_confirmed_node_id AS confirmed_node
			FROM dns_zones z JOIN domains d ON d.id = z.domain_id
			JOIN accounts a ON a.id = d.account_id
			LEFT JOIN nodes n ON n.id = a.node_id
			WHERE (d.id = $1 OR a.id = $2) AND EXISTS (SELECT 1 FROM history)
		), holder_rows AS (
			SELECT g.deletion_id, g.zone, g.account_id, x.node_id, bool_or(x.is_primary) AS is_primary
			FROM gone g CROSS JOIN LATERAL (
				SELECT g.primary_node AS node_id, true AS is_primary
				UNION ALL SELECT g.confirmed_node, true
				UNION ALL SELECT node_id, false FROM holders
			) x
			WHERE x.node_id IS NOT NULL
			GROUP BY g.deletion_id, g.zone, g.account_id, x.node_id
		)
		INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
		SELECT deletion_id, zone, node_id, account_id, is_primary, $3,
		       CASE WHEN is_primary THEN 'pending' ELSE 'none' END
		FROM holder_rows`, domainID, accountID, tenantDeleted)
	if err != nil {
		return fmt.Errorf("record DNS zone deletions: %w", err)
	}
	return nil
}

// ZoneDeletionPending reports whether a deletion can still affect zone.
// A tenant DELETE covers all its zones, so even an acknowledged zone must
// wait for the other tombstones from that tenant removal.
func ZoneDeletionPending(ctx context.Context, q DBTX, zone string) (bool, error) {
	var pending bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dns_cluster_tombstones t
		WHERE t.zone = lower($1) AND (t.acked_at IS NULL OR
			(t.tenant_deleted AND EXISTS (SELECT 1 FROM dns_cluster_tombstones sibling
				WHERE sibling.account_id = t.account_id AND sibling.tenant_deleted AND sibling.acked_at IS NULL))))`, zone).Scan(&pending); err != nil {
		return false, fmt.Errorf("check pending DNS zone deletion: %w", err)
	}
	return pending, nil
}

// AccountZoneDeletionPending reports whether any zone deletion of
// accountID is unconfirmed.
func AccountZoneDeletionPending(ctx context.Context, q DBTX, accountID uuid.UUID) (bool, error) {
	var pending bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dns_cluster_tombstones
		WHERE account_id = $1 AND acked_at IS NULL)`, accountID).Scan(&pending); err != nil {
		return false, fmt.Errorf("check pending DNS zone deletions: %w", err)
	}
	return pending, nil
}

// AccountPrimaryDeletionPending reports whether a primary has not
// confirmed removing one of accountID's zones. A restore puts zones back
// on their primary only, so it waits for these and not for secondaries.
func AccountPrimaryDeletionPending(ctx context.Context, q DBTX, accountID uuid.UUID) (bool, error) {
	var pending bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dns_cluster_tombstones
		WHERE account_id = $1 AND is_primary AND acked_at IS NULL)`, accountID).Scan(&pending); err != nil {
		return false, fmt.Errorf("check pending DNS zone deletions: %w", err)
	}
	return pending, nil
}

// PendingZoneDeletions counts the deletions nodeID has not confirmed.
func PendingZoneDeletions(ctx context.Context, q DBTX, nodeID uuid.UUID) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM dns_cluster_tombstones
		WHERE node_id = $1 AND acked_at IS NULL`, nodeID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count pending DNS zone deletions: %w", err)
	}
	return n, nil
}

// DNSClusterTombstoneRepo drives pending deletions.
type DNSClusterTombstoneRepo struct{ db DBTX }

func NewDNSClusterTombstoneRepo(db DBTX) *DNSClusterTombstoneRepo {
	return &DNSClusterTombstoneRepo{db: db}
}

// ClaimDue returns up to limit due pending tombstones and moves their
// next attempt lease ahead, so other workers skip them meanwhile.
func (r *DNSClusterTombstoneRepo) ClaimDue(ctx context.Context, lease time.Duration, limit int) ([]DNSClusterTombstone, error) {
	rows, err := r.db.QueryContext(ctx, `
		UPDATE dns_cluster_tombstones t SET retry_at = NOW() + make_interval(secs => $1)
		FROM (SELECT deletion_id, node_id FROM dns_cluster_tombstones
		      WHERE acked_at IS NULL AND retry_at <= NOW()
		      ORDER BY retry_at LIMIT $2 FOR UPDATE SKIP LOCKED) due
		WHERE t.deletion_id = due.deletion_id AND t.node_id = due.node_id
		RETURNING t.deletion_id, t.zone, t.node_id, t.account_id, t.is_primary, t.tenant_deleted,
		          t.primary_delete, COALESCE(t.target_generation, 0), t.target_digest, t.attempts`,
		lease.Seconds(), limit)
	if err != nil {
		return nil, fmt.Errorf("claim DNS zone deletions: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []DNSClusterTombstone
	for rows.Next() {
		var t DNSClusterTombstone
		if err := rows.Scan(&t.DeletionID, &t.Zone, &t.NodeID, &t.AccountID, &t.Primary, &t.TenantDeleted,
			&t.PrimaryDelete, &t.TargetGeneration, &t.TargetDigest, &t.Attempts); err != nil {
			return nil, fmt.Errorf("claim DNS zone deletions: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// LockPending reloads the delete outcome and holds the tombstone through
// dispatch, verification and acknowledgement. Call it in a transaction:
// a due-time lease alone cannot exclude a worker whose lease expired.
func (r *DNSClusterTombstoneRepo) LockPending(ctx context.Context, t *DNSClusterTombstone) (bool, error) {
	var pending bool
	err := r.db.QueryRowContext(ctx, `SELECT acked_at IS NULL, primary_delete FROM dns_cluster_tombstones
		WHERE deletion_id = $1 AND node_id = $2 FOR UPDATE`, t.DeletionID, t.NodeID).Scan(&pending, &t.PrimaryDelete)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read DNS zone deletion: %w", err)
	}
	return pending, nil
}

// MarkPrimaryDeleted records that the primary applied the delete.
func (r *DNSClusterTombstoneRepo) MarkPrimaryDeleted(ctx context.Context, t *DNSClusterTombstone) error {
	return r.update(ctx, t, `UPDATE dns_cluster_tombstones SET primary_delete = 'deleted', last_error = ''
		WHERE deletion_id = $1 AND node_id = $2 AND acked_at IS NULL`)
}

// Target records the removal snapshot a secondary must apply.
func (r *DNSClusterTombstoneRepo) Target(ctx context.Context, t *DNSClusterTombstone, generation int64, digest []byte) error {
	return r.update(ctx, t, `UPDATE dns_cluster_tombstones SET target_generation = $3, target_digest = $4
		WHERE deletion_id = $1 AND node_id = $2 AND acked_at IS NULL`, generation, digest)
}

// Ack confirms the holder no longer has the zone.
func (r *DNSClusterTombstoneRepo) Ack(ctx context.Context, t *DNSClusterTombstone) error {
	return r.update(ctx, t, `UPDATE dns_cluster_tombstones SET acked_at = NOW(), last_error = ''
		WHERE deletion_id = $1 AND node_id = $2 AND acked_at IS NULL`)
}

// Fail records why t is still pending and when to look again.
func (r *DNSClusterTombstoneRepo) Fail(ctx context.Context, t *DNSClusterTombstone, reason string, retry time.Duration) error {
	return r.update(ctx, t, `UPDATE dns_cluster_tombstones
		SET attempts = attempts + 1, last_error = $3, retry_at = NOW() + make_interval(secs => $4)
		WHERE deletion_id = $1 AND node_id = $2 AND acked_at IS NULL`, reason, retry.Seconds())
}

// update runs one of the statements above for t's pending row.
func (r *DNSClusterTombstoneRepo) update(ctx context.Context, t *DNSClusterTombstone, query string, args ...any) error {
	if _, err := r.db.ExecContext(ctx, query, append([]any{t.DeletionID, t.NodeID}, args...)...); err != nil {
		return fmt.Errorf("update DNS zone deletion %s on node %s: %w", t.Zone, t.NodeID, err)
	}
	return nil
}
