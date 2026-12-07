package repo

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// DbClusterRepo persists Patroni HA clusters, their node membership, and
// the per-account cluster pointer used for placement. Phase A is
// control-plane only: rows are registered by an operator after the
// cluster exists; no agent is contacted here.
type DbClusterRepo struct {
	db *sql.DB
}

func NewDbClusterRepo(db *sql.DB) *DbClusterRepo {
	return &DbClusterRepo{db: db}
}

const dbClusterColumns = `id, name, engine, endpoint_host, write_port, read_port,
	max_databases, sync_mode, etcd_topology, config, credentials_enc, status,
	created_at, updated_at`

func scanDbCluster(row interface {
	Scan(dest ...interface{}) error
}) (*models.DbCluster, error) {
	c := &models.DbCluster{}
	var config []byte
	err := row.Scan(
		&c.ID, &c.Name, &c.Engine, &c.EndpointHost, &c.WritePort, &c.ReadPort,
		&c.MaxDatabases, &c.SyncMode, &c.EtcdTopology, &config, &c.CredentialsEnc, &c.Status,
		&c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	c.Config = config
	return c, nil
}

// Create inserts a cluster. Defaults that mirror the schema are applied
// for zero-value fields so a minimal admin payload (name + engine +
// endpoint) still produces a usable row.
func (r *DbClusterRepo) Create(ctx context.Context, c *models.DbCluster) error {
	if c.WritePort == 0 {
		c.WritePort = 5000
	}
	if c.ReadPort == 0 {
		c.ReadPort = 5001
	}
	if c.SyncMode == "" {
		c.SyncMode = models.DbClusterSyncModeOn
	}
	if c.EtcdTopology == "" {
		c.EtcdTopology = models.DbClusterEtcdDedicated
	}
	if c.Status == "" {
		c.Status = models.DbClusterStatusActive
	}
	config := c.Config
	if len(config) == 0 {
		config = []byte("{}")
	}
	err := r.db.QueryRowContext(ctx,
		`INSERT INTO db_clusters
		 (name, engine, endpoint_host, write_port, read_port, max_databases,
		  sync_mode, etcd_topology, config, credentials_enc, status)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		 RETURNING id, config, created_at, updated_at`,
		c.Name, c.Engine, c.EndpointHost, c.WritePort, c.ReadPort, c.MaxDatabases,
		c.SyncMode, c.EtcdTopology, config, c.CredentialsEnc, c.Status,
	).Scan(&c.ID, &config, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return fmt.Errorf("create db_cluster: %w", err)
	}
	c.Config = config
	return nil
}

func (r *DbClusterRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.DbCluster, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM db_clusters WHERE id = $1`, dbClusterColumns), id)
	c, err := scanDbCluster(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return c, err
}

// List returns every registered cluster ordered by name. Admin inventory
// views need disabled rows too; placement code must use ListActive.
func (r *DbClusterRepo) List(ctx context.Context) ([]models.DbCluster, error) {
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM db_clusters ORDER BY name`, dbClusterColumns))
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var out []models.DbCluster
	for rows.Next() {
		c, err := scanDbCluster(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// ListActive returns active clusters ordered by name.
func (r *DbClusterRepo) ListActive(ctx context.Context) ([]models.DbCluster, error) {
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM db_clusters WHERE status = $1 ORDER BY name`, dbClusterColumns),
		models.DbClusterStatusActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var out []models.DbCluster
	for rows.Next() {
		c, err := scanDbCluster(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// AddMember binds a node to a cluster and stamps nodes.db_cluster_id in
// one transaction. The node pointer is the marker that makes the node a
// clustered Patroni member (db-only profile), additive on top of its
// matching database capability flag, so insert + stamp must not drift.
func (r *DbClusterRepo) AddMember(ctx context.Context, m *models.DbClusterMember) error {
	if m.Role == "" {
		m.Role = models.DbClusterMemberRoleReplica
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("add member begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	err = tx.QueryRowContext(ctx,
		`INSERT INTO db_cluster_members (cluster_id, node_id, patroni_name, rest_url, role)
		 VALUES ($1, $2, $3, $4, $5)
		 RETURNING created_at, updated_at`,
		m.ClusterID, m.NodeID, m.PatroniName, m.RestURL, m.Role,
	).Scan(&m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert db_cluster_member: %w", err)
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE nodes AS n
		 SET db_cluster_id = $1, updated_at = NOW()
		 FROM db_clusters AS c
		 WHERE n.id = $2
		   AND c.id = $1
		   AND (
		     (c.engine = 'postgresql' AND n.postgresql_enabled = true)
		     OR (c.engine = 'mariadb' AND n.mysql_enabled = true)
		   )`,
		m.ClusterID, m.NodeID,
	)
	if err != nil {
		return fmt.Errorf("stamp node cluster: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("stamp node cluster rows affected: %w", err)
	}
	if n == 0 {
		return sql.ErrNoRows
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("add member commit: %w", err)
	}
	return nil
}

const dbClusterMemberColumns = `cluster_id, node_id, patroni_name, rest_url, role,
	state, lag_bytes, last_seen_at, created_at, updated_at`

func scanDbClusterMember(row interface {
	Scan(dest ...interface{}) error
}) (*models.DbClusterMember, error) {
	m := &models.DbClusterMember{}
	var (
		state    sql.NullString
		lagBytes sql.NullInt64
		lastSeen sql.NullTime
	)
	err := row.Scan(&m.ClusterID, &m.NodeID, &m.PatroniName, &m.RestURL, &m.Role,
		&state, &lagBytes, &lastSeen, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return m, err
	}
	if state.Valid {
		m.State = &state.String
	}
	if lagBytes.Valid {
		m.LagBytes = &lagBytes.Int64
	}
	if lastSeen.Valid {
		m.LastSeenAt = &lastSeen.Time
	}
	return m, nil
}

// ListMembers returns a cluster's members ordered by patroni name.
func (r *DbClusterRepo) ListMembers(ctx context.Context, clusterID uuid.UUID) ([]models.DbClusterMember, error) {
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM db_cluster_members WHERE cluster_id = $1 ORDER BY patroni_name`, dbClusterMemberColumns),
		clusterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var out []models.DbClusterMember
	for rows.Next() {
		m, err := scanDbClusterMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// UpdateCredentialsEnc persists the sealed cluster-wide secret bundle (etcd
// CA + certs in F1, plus Patroni/PG secrets in later phases). The bootstrap
// flow mints the bundle once and reuses it on re-trigger, so this is the
// single writer of credentials_enc after Phase A. Returns sql.ErrNoRows when
// the cluster does not exist.
func (r *DbClusterRepo) UpdateCredentialsEnc(ctx context.Context, id uuid.UUID, credentialsEnc []byte) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE db_clusters SET credentials_enc = $2, updated_at = NOW() WHERE id = $1`,
		id, credentialsEnc)
	if err != nil {
		return fmt.Errorf("update db_cluster credentials: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update db_cluster credentials rows affected: %w", err)
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// UpdateCredentialsEncIfUnchanged persists a sealed cluster secret bundle only
// when credentials_enc still matches the caller's last read. The bootstrap
// flow uses this as an optimistic guard so concurrent triggers cannot replace
// each other's freshly minted PKI.
func (r *DbClusterRepo) UpdateCredentialsEncIfUnchanged(ctx context.Context, id uuid.UUID, previousEnc, credentialsEnc []byte) (bool, error) {
	var previous interface{}
	if len(previousEnc) > 0 {
		previous = previousEnc
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE db_clusters
		    SET credentials_enc = $2, updated_at = NOW()
		  WHERE id = $1
		    AND credentials_enc IS NOT DISTINCT FROM $3::bytea`,
		id, credentialsEnc, previous)
	if err != nil {
		return false, fmt.Errorf("update db_cluster credentials: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update db_cluster credentials rows affected: %w", err)
	}
	return n > 0, nil
}

// FindByNodeID returns the cluster a node belongs to, or nil if the node
// is not a cluster member.
func (r *DbClusterRepo) FindByNodeID(ctx context.Context, nodeID uuid.UUID) (*models.DbCluster, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM db_clusters c
		 JOIN db_cluster_members m ON m.cluster_id = c.id
		 WHERE m.node_id = $1`, prefixColumns("c", dbClusterColumns)), nodeID)
	c, err := scanDbCluster(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return c, err
}

// SetMemberRole updates the cached Patroni role of a member. Returns
// sql.ErrNoRows when the (cluster, node) pair is not a member.
func (r *DbClusterRepo) SetMemberRole(ctx context.Context, clusterID, nodeID uuid.UUID, role string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE db_cluster_members SET role = $3, updated_at = NOW()
		 WHERE cluster_id = $1 AND node_id = $2`,
		clusterID, nodeID, role)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("set member role rows affected: %w", err)
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// MemberHealth carries one member's polled Patroni status for the health
// reconciler to cache. Role is the folded leader/replica view; State is
// the raw Patroni state. LagBytes nil = unknown (leader reports 0).
type MemberHealth struct {
	Role     string
	State    string
	LagBytes *int64
	SeenAt   time.Time
}

// UpdateMemberHealth caches a member's polled Patroni role/state/lag and
// stamps last_seen_at. Empty State stores NULL. Returns sql.ErrNoRows
// when the (cluster, node) pair is not a member.
func (r *DbClusterRepo) UpdateMemberHealth(ctx context.Context, clusterID, nodeID uuid.UUID, h MemberHealth) error {
	if h.LagBytes != nil && *h.LagBytes < 0 {
		return fmt.Errorf("update member health: lag_bytes must be non-negative, got %d", *h.LagBytes)
	}
	var state interface{}
	if h.State != "" {
		state = h.State
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE db_cluster_members
		 SET role = $3, state = $4, lag_bytes = $5, last_seen_at = $6, updated_at = NOW()
		 WHERE cluster_id = $1 AND node_id = $2`,
		clusterID, nodeID, h.Role, state, h.LagBytes, h.SeenAt)
	if err != nil {
		return fmt.Errorf("update member health: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update member health rows affected: %w", err)
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// CountDatabases returns how many tenant databases are placed on the
// cluster, counted through the per-account pointer (accounts.db_cluster_id).
func (r *DbClusterRepo) CountDatabases(ctx context.Context, clusterID uuid.UUID) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(d.id) FROM databases d
		 JOIN accounts a ON a.id = d.account_id
		 JOIN db_clusters c ON c.id = a.db_cluster_id
		 WHERE a.db_cluster_id = $1
		   AND a.status != 'deleted'
		   AND (
		     d.engine = c.engine
		     OR (c.engine = 'mariadb' AND d.engine = 'mysql')
		   )`, clusterID).Scan(&n)
	return n, err
}

// PickWithCapacity returns the least-loaded active, member-backed cluster
// for the engine that still has room (max_databases = 0 means unlimited),
// or nil when no cluster has capacity. Capacity is measured by
// placed-database count via the per-account pointer.
func (r *DbClusterRepo) PickWithCapacity(ctx context.Context, engine string) (*models.DbCluster, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM db_clusters c
		 LEFT JOIN (
		   SELECT a.db_cluster_id AS cid, COUNT(d.id) AS cnt
		   FROM accounts a
		   JOIN db_clusters counted ON counted.id = a.db_cluster_id
		   JOIN databases d ON d.account_id = a.id
		   WHERE a.db_cluster_id IS NOT NULL
		     AND a.status != 'deleted'
		     AND (
		       d.engine = counted.engine
		       OR (counted.engine = 'mariadb' AND d.engine = 'mysql')
		     )
		   GROUP BY a.db_cluster_id
		 ) x ON x.cid = c.id
		 WHERE c.status = $1 AND c.engine = $2
		   AND EXISTS (
		     SELECT 1 FROM db_cluster_members m WHERE m.cluster_id = c.id
		   )
		   AND (c.max_databases = 0 OR COALESCE(x.cnt, 0) < c.max_databases)
		 ORDER BY COALESCE(x.cnt, 0) ASC, c.name ASC
		 LIMIT 1`, prefixColumns("c", dbClusterColumns)),
		models.DbClusterStatusActive, engine)
	c, err := scanDbCluster(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return c, err
}
