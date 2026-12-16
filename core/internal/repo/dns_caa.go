package repo

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Compare the actual inputs, including placement and heartbeat version.
// A save concurrent with a pass leaves its older snapshot out of date.
const caaInputs = `jsonb_build_object('enabled',d.caa_enabled,'issuers',s.value,'node',a.node_id,'version',h.agent_version)`
const caaSources = ` FROM dns_zones z
		JOIN domains d ON d.id=z.domain_id
		JOIN accounts a ON a.id=d.account_id
		LEFT JOIN node_health h ON h.node_id=a.node_id
		LEFT JOIN system_settings s ON s.key=$1
		WHERE d.status <> 'deleted'`

func (r *DnsZoneRepo) PendingCAA(ctx context.Context, key string, canPush bool) ([]uuid.UUID, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT z.id`+caaSources+`
		AND (($2 AND z.caa_push_pending IS NOT NULL) OR z.caa_applied IS DISTINCT FROM `+caaInputs+`) ORDER BY z.id`, key, canPush)
	if err != nil {
		return nil, fmt.Errorf("list pending CAA zones: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

type CAAState struct {
	Snapshot           string
	Extra              string
	Version            *string
	Placed             bool
	DestinationChanged bool
	IssuersChanged     bool
	Pending            *uuid.UUID
	Omitted            []string
}

// CAAState reads settings on the zone transaction's connection. Asking
// the pool for another connection while holding a zone lock can deadlock.
func (r *DnsRecordRepo) CAAState(ctx context.Context, key string) (CAAState, error) {
	var state CAAState
	err := r.query.QueryRowContext(ctx, `SELECT `+caaInputs+`, COALESCE(s.value,''), h.agent_version,
		a.node_id IS NOT NULL, z.caa_applied IS NOT NULL AND
		(z.caa_applied->>'node' IS DISTINCT FROM a.node_id::text OR z.caa_applied->>'version' IS DISTINCT FROM h.agent_version),
		z.caa_applied IS NOT NULL AND z.caa_applied->>'issuers' IS DISTINCT FROM s.value,
		z.caa_push_pending,z.caa_omitted`+caaSources+` AND z.id=$2`, key, r.lockedZone).Scan(
		&state.Snapshot, &state.Extra, &state.Version, &state.Placed, &state.DestinationChanged, &state.IssuersChanged, &state.Pending, pq.Array(&state.Omitted))
	return state, err
}

func (r *DnsRecordRepo) SaveCAAState(ctx context.Context, state CAAState) error {
	_, err := r.query.ExecContext(ctx, `UPDATE dns_zones SET caa_applied=$2, caa_push_pending=$3, caa_omitted=$4 WHERE id=$1`,
		r.lockedZone, state.Snapshot, state.Pending, pq.Array(state.Omitted))
	return err
}

// A late acknowledgement must never clear a newer publication.
func (r *DnsZoneRepo) ConfirmCAA(ctx context.Context, zone, publication uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `UPDATE dns_zones SET caa_push_pending=NULL WHERE id=$1 AND caa_push_pending=$2`, zone, publication)
	return err
}

func (r *DnsZoneRepo) NeedsCAASeed(ctx context.Context, id uuid.UUID) (bool, error) {
	var needed bool
	err := r.db.QueryRowContext(ctx, `SELECT caa_applied IS NULL FROM dns_zones WHERE id=$1`, id).Scan(&needed)
	return needed, err
}

// Only the row actually deleted under the lock can suppress an issuer.
func (r *DnsRecordRepo) OmitManagedCAA(ctx context.Context, id uuid.UUID) error {
	_, err := r.query.ExecContext(ctx, `UPDATE dns_zones z SET caa_omitted=array_append(z.caa_omitted,r.content)
		FROM dns_records r WHERE r.id=$1 AND r.zone_id=z.id AND z.id=$2 AND r.managed AND r.type='CAA'`, id, r.lockedZone)
	return err
}

// SetZoneCAAEnabled runs after LockDomain and shares the record transaction.
func (r *DnsRecordRepo) SetZoneCAAEnabled(ctx context.Context, domainID uuid.UUID, enabled bool) error {
	return NewDomainRepo(r.query).SetCAAEnabled(ctx, domainID, enabled)
}
