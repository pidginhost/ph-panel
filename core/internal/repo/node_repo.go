package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type NodeRepo struct {
	db DBTX
}

func NewNodeRepo(db DBTX) *NodeRepo {
	return &NodeRepo{db: db}
}

// IPPool returns the dedicated address pool repository on the same
// connection.
func (r *NodeRepo) IPPool() *NodeIPRepo { return NewNodeIPRepo(r.db) }

// PlanKind resolves placement for accounts with or without a plan.
// A missing plan must not silently place the account on a hosting node.
func (r *NodeRepo) PlanKind(ctx context.Context, planID *uuid.UUID) (string, error) {
	if planID == nil {
		return models.KindHosting, nil
	}
	var kind string
	err := r.db.QueryRowContext(ctx, `SELECT kind FROM plans WHERE id=$1`, planID).Scan(&kind)
	return kind, err
}

const nodeColumns = `id, name, hostname, ip_address, mode, status, max_accounts, notes, agent_url, agent_token,
	dns_enabled, mail_enabled, apps_enabled, redis_enabled, postgresql_enabled, mysql_enabled,
	agent_cert_fingerprint, agent_cert_not_after, agent_cert_issued_at, bootstrapped_at, revoked_at,
	agent_cert_prev_fingerprint, agent_cert_prev_valid_until,
	provider_id, provider_vm_id, provision_state, provision_error, provision_spec,
	labels,
	db_cluster_id,
	node_type, ipv6_address,
	created_at, updated_at`

func scanNode(row interface {
	Scan(dest ...interface{}) error
}) (*models.Node, error) {
	n := &models.Node{}
	var labels pq.StringArray
	err := row.Scan(&n.ID, &n.Name, &n.Hostname, &n.IPAddress, &n.Mode, &n.Status, &n.MaxAccounts, &n.Notes, &n.AgentURL, &n.AgentToken,
		&n.DNSEnabled, &n.MailEnabled, &n.AppsEnabled, &n.RedisEnabled, &n.PostgresqlEnabled, &n.MysqlEnabled,
		&n.AgentCertFP, &n.AgentCertNotAfter, &n.AgentCertIssuedAt, &n.BootstrappedAt, &n.RevokedAt,
		&n.AgentCertPrevFP, &n.AgentCertPrevValidUntil,
		&n.ProviderID, &n.ProviderVMID, &n.ProvisionState, &n.ProvisionError, &n.ProvisionSpec,
		&labels,
		&n.DbClusterID,
		&n.NodeType, &n.IPv6Address,
		&n.CreatedAt, &n.UpdatedAt)
	n.Labels = []string(labels)
	return n, err
}

func (r *NodeRepo) List(ctx context.Context, limit, offset int) ([]models.Node, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes`).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM nodes ORDER BY name LIMIT $1 OFFSET $2`, nodeColumns),
		limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck

	var nodes []models.Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, 0, err
		}
		nodes = append(nodes, *n)
	}
	return nodes, total, rows.Err()
}

func (r *NodeRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Node, error) {
	return FindNodeByIDTx(ctx, r.db, id)
}

// FindNodeByIDTx is NodeRepo.FindByID through q.
func FindNodeByIDTx(ctx context.Context, q DBTX, id uuid.UUID) (*models.Node, error) {
	row := q.QueryRowContext(ctx, fmt.Sprintf(`SELECT %s FROM nodes WHERE id = $1`, nodeColumns), id)
	n, err := scanNode(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return n, err
}

// ListAll reads one snapshot of the entire fleet. Egress policy cannot use a
// capped page or offset pagination that might omit nodes during an update.
func (r *NodeRepo) ListAll(ctx context.Context) ([]models.Node, error) {
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`SELECT %s FROM nodes`, nodeColumns))
	if err != nil {
		return nil, fmt.Errorf("list all nodes: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var nodes []models.Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, fmt.Errorf("scan fleet node: %w", err)
		}
		nodes = append(nodes, *n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read fleet nodes: %w", err)
	}
	return nodes, nil
}

func (r *NodeRepo) Create(ctx context.Context, n *models.Node) error {
	provisionState := n.ProvisionState
	if provisionState == "" {
		provisionState = models.ProvisionStateReady
	}
	spec := n.ProvisionSpec
	if len(spec) == 0 {
		spec = []byte("{}")
	}
	if n.NodeType == "" {
		n.NodeType = models.NodeTypeHosting
	}
	return withNodeAddresses(ctx, r.db, n.IPAddress, n.IPv6Address, func(db DBTX) error {
		return db.QueryRowContext(ctx,
			`INSERT INTO nodes (name, hostname, ip_address, mode, status, max_accounts, notes, agent_url, agent_token,
		 dns_enabled, mail_enabled, apps_enabled, redis_enabled, postgresql_enabled, mysql_enabled,
		 provider_id, provider_vm_id, provision_state, provision_spec, node_type, ipv6_address)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)
		 RETURNING id, created_at, updated_at`,
			n.Name, n.Hostname, n.IPAddress, n.Mode, n.Status, n.MaxAccounts, n.Notes, n.AgentURL, n.AgentToken,
			n.DNSEnabled, n.MailEnabled, n.AppsEnabled, n.RedisEnabled, n.PostgresqlEnabled, n.MysqlEnabled,
			n.ProviderID, n.ProviderVMID, provisionState, spec, n.NodeType, n.IPv6Address,
		).Scan(&n.ID, &n.CreatedAt, &n.UpdatedAt)
	})
}

// SetProvisionState transitions a node through the auto-provisioning
// state machine. Persisted separately from the broader Update path
// so transitions don't accidentally clobber unrelated columns when
// the provisioner only knows the new state + error message.
func (r *NodeRepo) SetProvisionState(ctx context.Context, id uuid.UUID, state, errMsg string) error {
	var errPtr *string
	if errMsg != "" {
		errPtr = &errMsg
	}
	_, err := r.db.ExecContext(ctx,
		`UPDATE nodes SET provision_state=$2, provision_error=$3, updated_at=NOW() WHERE id=$1`,
		id, state, errPtr,
	)
	return err
}

// ClaimProvisionRetry moves a node whose provisioning run has ended back into
// the state machine and reports whether it did, so of several retries only one
// starts a run. A run ends in the error state. One that could not record its
// end, after a crash or a database outage, is taken over once the row has not
// changed for staleAfter, including time to record a failure.
//
// A node that has a VM resumes at creating: that stage only polls the VM, while
// pending would create another one.
func (r *NodeRepo) ClaimProvisionRetry(ctx context.Context, id uuid.UUID, staleAfter time.Duration) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE nodes SET provision_state = CASE WHEN COALESCE(provider_vm_id, '') = '' THEN $2 ELSE $3 END,
		 provision_error = NULL, updated_at = clock_timestamp()
		 WHERE id = $1 AND (provision_state = $4
		   OR (provision_state IN ('pending','creating','cloud_init','registering') AND updated_at < NOW() - $5 * INTERVAL '1 second'))`,
		id, models.ProvisionStatePending, models.ProvisionStateCreating, models.ProvisionStateError,
		staleAfter.Seconds(),
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// FailStaleProvisions checks age and state in the same write as the
// transition, so a concurrent retry or successful bootstrap wins.
func (r *NodeRepo) FailStaleProvisions(ctx context.Context, staleAfter time.Duration) error {
	_, err := r.db.ExecContext(ctx, `UPDATE nodes
		SET provision_state = 'error',
		    provision_error = 'Provisioning interrupted. Click Retry to issue a fresh install command.',
		    updated_at = clock_timestamp()
		WHERE provision_state IN ('pending','creating','cloud_init','registering')
		  AND updated_at < NOW() - $1 * INTERVAL '1 second'`, staleAfter.Seconds())
	return err
}

// SetProviderVMID records the provider-side VM identifier and
// updates ip/agent_url once the VM has booted enough that we know
// where to dial it.
func (r *NodeRepo) SetProviderVMID(ctx context.Context, id uuid.UUID, vmID, ipAddress, agentURL string) error {
	return withNodeAddresses(ctx, r.db, ipAddress, "", func(db DBTX) error {
		_, err := db.ExecContext(ctx,
			`UPDATE nodes SET provider_vm_id=$2, ip_address=COALESCE(NULLIF($3, ''), ip_address),
		 agent_url=COALESCE(NULLIF($4, ''), agent_url), updated_at=NOW() WHERE id=$1`,
			id, vmID, ipAddress, agentURL,
		)
		return err
	})
}

// Reasons a node cannot change type. The texts are the admin API's
// 409 errors.
var (
	ErrNodeHasAccounts  = errors.New("node has accounts")
	ErrNodeInAllowList  = errors.New("node is in a reseller allow-list")
	ErrNodeHasMigration = errors.New("node has an in-flight migration")
)

var nodeTypeTriggerErrors = map[string]error{
	"nodes_type_accounts":       ErrNodeHasAccounts,
	"nodes_type_migration":      ErrNodeHasMigration,
	"nodes_dns_only_accounts":   ErrNodeHasAccounts,
	"nodes_dns_only_allow_list": ErrNodeInAllowList,
	"nodes_dns_only_migration":  ErrNodeHasMigration,
}

// DNSOnlyConflict reports why the node cannot become dns_only, or nil.
// Run it under WithLocked so no new work is admitted before the update.
func (r *NodeRepo) DNSOnlyConflict(ctx context.Context, id uuid.UUID) error {
	var accounts, allowList, migrating bool
	if err := r.db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM accounts WHERE node_id = $1 AND status <> 'deleted'),
		EXISTS (SELECT 1 FROM users WHERE $1 = ANY(allowed_node_ids)),
		EXISTS (SELECT 1 FROM account_migrations WHERE status = 'running' AND (source_node_id = $1 OR dest_node_id = $1))
		OR EXISTS (SELECT 1 FROM cpanel_migrations WHERE status IN ('pending', 'running') AND node_id = $1)`,
		id).Scan(&accounts, &allowList, &migrating); err != nil {
		return fmt.Errorf("check node references: %w", err)
	}
	switch {
	case accounts:
		return ErrNodeHasAccounts
	case allowList:
		return ErrNodeInAllowList
	case migrating:
		return ErrNodeHasMigration
	}
	return nil
}

func (r *NodeRepo) Update(ctx context.Context, n *models.Node) error {
	return withNodeAddresses(ctx, r.db, n.IPAddress, n.IPv6Address, func(db DBTX) error {
		_, err := db.ExecContext(ctx,
			`UPDATE nodes SET name=$2, hostname=$3, ip_address=$4, mode=$5, status=$6, max_accounts=$7, notes=$8, agent_url=$9, agent_token=$10,
		 dns_enabled=$11, mail_enabled=$12, apps_enabled=$13, redis_enabled=$14, postgresql_enabled=$15, mysql_enabled=$16,
		 node_type=$17, ipv6_address=$18, updated_at=NOW()
		 WHERE id=$1`,
			n.ID, n.Name, n.Hostname, n.IPAddress, n.Mode, n.Status, n.MaxAccounts, n.Notes, n.AgentURL, n.AgentToken,
			n.DNSEnabled, n.MailEnabled, n.AppsEnabled, n.RedisEnabled, n.PostgresqlEnabled, n.MysqlEnabled,
			n.NodeType, n.IPv6Address,
		)
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23514" {
			if reason, ok := nodeTypeTriggerErrors[pqErr.Constraint]; ok {
				return reason
			}
		}
		return err
	})
}

func (r *NodeRepo) Delete(ctx context.Context, id uuid.UUID) error {
	return r.DeleteWith(ctx, id, nil)
}

var (
	ErrNodeInUse                     = errors.New("node_in_use")
	ErrNodeMigrationInProgress       = errors.New("node_migration_in_progress")
	ErrNodeCpanelMigrationInProgress = errors.New("node_cpanel_migration_in_progress")
	// ErrClusterNodeInUse refuses a change to a node the DNS cluster still
	// depends on until address replacement and retirement exist.
	ErrClusterNodeInUse = errors.New("this DNS node change requires the later address and retirement features")
	// ErrNodeZoneDeletionPending refuses a change to a node whose only tie
	// to the DNS cluster is a zone removal it has not confirmed yet.
	ErrNodeZoneDeletionPending = errors.New("this node has not confirmed the removal of deleted DNS zones yet; try again once the removal completes")
)

// WithLocked holds the node against deletion and new FK-backed work until
// fn commits. Its reads run after admission transactions already in flight.
func (r *NodeRepo) WithLocked(ctx context.Context, id uuid.UUID, fn func(DBTX, *models.Node) error) error {
	return inTx(ctx, r.db, func(db DBTX) error {
		node, err := scanNode(db.QueryRowContext(ctx, `SELECT `+nodeColumns+` FROM nodes WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return fmt.Errorf("lock node: %w", err)
		}
		return fn(db, node)
	})
}

// DeleteWith checks active users under the node lock before invoking any
// external destruction or moving snapshots. A callback error rolls back all
// panel-side changes. Active-job FKs keep new admissions behind this lock.
func (r *NodeRepo) DeleteWith(ctx context.Context, id uuid.UUID, before func(DBTX, *models.Node) error) error {
	return r.WithLocked(ctx, id, func(db DBTX, node *models.Node) error {
		var accounts, migrating, importing bool
		if err := db.QueryRowContext(ctx, `SELECT
			EXISTS (SELECT 1 FROM accounts WHERE node_id = $1 AND status <> 'deleted'),
			EXISTS (SELECT 1 FROM account_migrations WHERE status = 'running' AND (source_node_id = $1 OR dest_node_id = $1)),
			EXISTS (SELECT 1 FROM cpanel_migrations WHERE status IN ('pending', 'running') AND node_id = $1)`, id).Scan(&accounts, &migrating, &importing); err != nil {
			return fmt.Errorf("check node users: %w", err)
		}
		switch {
		case accounts:
			return ErrNodeInUse
		case migrating:
			return ErrNodeMigrationInProgress
		case importing:
			return ErrNodeCpanelMigrationInProgress
		}
		if err := checkNodeDNSClusterUse(ctx, db, id); err != nil {
			return err
		}
		if before != nil {
			if err := before(db, node); err != nil {
				return err
			}
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM nodes WHERE id = $1`, id); err != nil {
			return fmt.Errorf("delete node: %w", err)
		}
		return nil
	})
}

// checkNodeDNSClusterUse refuses deleting a node the DNS cluster still
// names or holds keys for: a fleet nameserver, a staging or canceling
// candidate, a node that was ever a primary (its transfer keys are
// kept) or one that has not confirmed a zone deletion yet. It runs under the node lock and takes the fleet lock after it,
// before anything destructive.
func checkNodeDNSClusterUse(ctx context.Context, db DBTX, id uuid.UUID) error {
	if err := LockDNSFleetActivation(ctx, db); err != nil {
		return err
	}
	var used, pending bool
	if err := db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM system_settings s,
			jsonb_array_elements(COALESCE(s.value::jsonb->'entries', '[]'::jsonb)) e
			WHERE s.key = 'dns.nameservers' AND e->>'node_id' = $1::uuid::text) OR
		EXISTS (SELECT 1 FROM dns_ns_stage_jobs WHERE phase IN ('staging', 'canceling') AND $1::uuid = ANY(candidates)) OR
		EXISTS (SELECT 1 FROM dns_cluster_tsig_keys WHERE primary_node_id = $1),
		EXISTS (SELECT 1 FROM dns_cluster_tombstones WHERE node_id = $1 AND acked_at IS NULL)`, id).Scan(&used, &pending); err != nil {
		return fmt.Errorf("check DNS cluster use of node %s: %w", id, err)
	}
	switch {
	case used:
		return ErrClusterNodeInUse
	case pending:
		return ErrNodeZoneDeletionPending
	}
	return nil
}

// HostnameIn reports whether any node's hostname is one of names
// (lower-case, no trailing dot), compared case-insensitively.
func (r *NodeRepo) HostnameIn(ctx context.Context, names []string) (bool, error) {
	return canonicalHostnameIn(ctx, r.db, `SELECT hostname FROM nodes`, names)
}

// HostnameCoveredBy reports whether a node hostname equals name or sits
// under it.
func (r *NodeRepo) HostnameCoveredBy(ctx context.Context, name string) (bool, error) {
	return canonicalHostnameCoveredBy(ctx, r.db, `SELECT hostname FROM nodes`, name)
}

// ListDNSEnabled returns all active nodes with dns_enabled=true.
func (r *NodeRepo) ListDNSEnabled(ctx context.Context) ([]models.Node, error) {
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM nodes WHERE dns_enabled=true AND status='active' ORDER BY name`, nodeColumns))
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var nodes []models.Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, *n)
	}
	return nodes, rows.Err()
}

func (r *NodeRepo) AccountCount(ctx context.Context, nodeID uuid.UUID) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM accounts WHERE node_id = $1 AND status != 'deleted'`, nodeID,
	).Scan(&count)
	return count, err
}

// Revoke marks a node's mTLS cert as revoked. Subsequent inbound
// connections whose client-cert CN matches this node id will be
// rejected by the VerifyPeerCertificate hook in grpcsrv. Idempotent:
// revoking an already-revoked node updates the timestamp (so operators
// can see the most recent revoke event in audit) but does not error.
// A non-existent id returns an explicit error so the operator CLI
// can surface "node not found" rather than silently succeeding.
func (r *NodeRepo) Revoke(ctx context.Context, id uuid.UUID, at time.Time) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE nodes SET revoked_at = $2, updated_at = NOW() WHERE id = $1`,
		id, at,
	)
	if err != nil {
		return fmt.Errorf("revoke node: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("revoke rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("node %s: no such row", id)
	}
	return nil
}

// Unrevoke clears the revoked_at timestamp, letting the node's agent
// reconnect. Primarily exists for the case where revocation was a
// mistake or recovery completed; the agent's cert and CN do not need
// to change for unrevocation to take effect.
func (r *NodeRepo) Unrevoke(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE nodes SET revoked_at = NULL, updated_at = NOW() WHERE id = $1`, id,
	)
	if err != nil {
		return fmt.Errorf("unrevoke node: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("unrevoke rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("node %s: no such row", id)
	}
	return nil
}

// AgentCertTrust returns what the mTLS handshake accepts from the
// node's agent: its revocation, the recorded leaf, and the previous
// leaf with its overlap bound. A node that does not exist (deleted)
// returns nil: its agent's leaf still chains to the CA and still
// carries a well-formed node id, so the caller must refuse it.
func (r *NodeRepo) AgentCertTrust(ctx context.Context, id uuid.UUID) (*models.AgentCertTrust, error) {
	var t models.AgentCertTrust
	err := r.db.QueryRowContext(ctx,
		`SELECT revoked_at, agent_cert_fingerprint, agent_cert_prev_fingerprint, agent_cert_prev_valid_until
		   FROM nodes WHERE id = $1`, id,
	).Scan(&t.RevokedAt, &t.Fingerprint, &t.PrevFingerprint, &t.PrevValidUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load agent cert trust: %w", err)
	}
	return &t, nil
}

// UpdateLabels overwrites the node's label set. Empty slice clears.
// Returns sql.ErrNoRows for unknown ids so the admin handler can
// translate to 404.
func (r *NodeRepo) UpdateLabels(ctx context.Context, id uuid.UUID, labels []string) error {
	if labels == nil {
		// pq sends a nil slice as NULL, which the NOT NULL column rejects.
		labels = []string{}
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE nodes SET labels=$2, updated_at=NOW() WHERE id=$1`,
		id, pq.StringArray(labels),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ListDistinctLabels returns every distinct label that appears on
// any node. Used by the admin SPA's runtime-scope multi-select to
// populate the picker.
func (r *NodeRepo) ListDistinctLabels(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT unnest(labels) FROM nodes WHERE labels IS NOT NULL ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		if s != "" {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}

// UpdateAgentCert records a renewal — updates the cert fingerprint,
// not-after, and issued-at, and keeps the leaf that authenticated the
// renewal accepted until rot.PrevValidUntil. It leaves
// `bootstrapped_at` alone so the node row preserves the original
// bootstrap timestamp for audit. The conditional write serializes
// renewals against each other, re-bootstrap, and revocation. A stale
// authorization or a deleted node returns ErrAgentCertChanged.
func (r *NodeRepo) UpdateAgentCert(ctx context.Context, id uuid.UUID, rot models.AgentCertRotation) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE nodes
		 SET agent_cert_fingerprint      = $2,
		     agent_cert_not_after        = $3,
		     agent_cert_issued_at        = $4,
		     agent_cert_prev_fingerprint = $5,
		     agent_cert_prev_valid_until = CASE WHEN agent_cert_prev_fingerprint = $5
		          THEN LEAST(agent_cert_prev_valid_until, $6) ELSE $6 END,
		     updated_at                  = NOW()
		 WHERE id = $1 AND revoked_at IS NULL
		   AND agent_cert_fingerprint IS NOT DISTINCT FROM $7
		   AND (agent_cert_fingerprint = $5 OR
		        (agent_cert_prev_fingerprint = $5 AND agent_cert_prev_valid_until > clock_timestamp()))`,
		id, rot.Fingerprint, rot.NotAfter, rot.IssuedAt, rot.PrevFingerprint, rot.PrevValidUntil, rot.ExpectedFingerprint,
	)
	if err != nil {
		return fmt.Errorf("update agent cert: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update agent cert rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("node %s: %w", id, models.ErrAgentCertChanged)
	}
	return nil
}

// MarkBootstrapped records the result of a successful Finalize call:
// the SHA-256 fingerprint of the signed agent cert, its not-after, and
// the wall-clock time at which bootstrap completed. Called from the
// bootstrap client once Finalize succeeds. The issued-at column is
// set to the bootstrap time so the rate-limit check on RenewCert has
// a sound timestamp from day one.
//
// Bootstrap trusts only the leaf it just issued: the previous-leaf
// overlap a renewal opens is closed, so a re-bootstrap after a
// suspected compromise cuts off every earlier leaf at once.
//
// Status transitions to 'active' on first bootstrap: a node sits in
// 'provisioning' from CreateNode until its mTLS cert is provisioned,
// at which point the alerts evaluator and orphan scanner (both gated
// on Status='active') start considering it. Re-bootstrapping a
// 'disabled' node leaves status alone — disabling is an explicit
// operator action that bootstrap should not silently override.
func (r *NodeRepo) MarkBootstrapped(ctx context.Context, id uuid.UUID, fingerprint string, notAfter, bootstrappedAt time.Time) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE nodes
		 SET agent_cert_fingerprint      = $2,
		     agent_cert_not_after        = $3,
		     agent_cert_issued_at        = $4,
		     bootstrapped_at             = $4,
		     agent_cert_prev_fingerprint = NULL,
		     agent_cert_prev_valid_until = NULL,
		     status                      = CASE WHEN status = 'provisioning' THEN 'active' ELSE status END,
		     updated_at                  = NOW()
		 WHERE id = $1`,
		id, fingerprint, notAfter, bootstrappedAt,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("node %s: no such row", id)
	}
	return nil
}
