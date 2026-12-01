package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

const (
	DbClusterEnginePostgreSQL = "postgresql"
	DbClusterEngineMariaDB    = "mariadb"

	DbClusterStatusActive   = "active"
	DbClusterStatusDisabled = "disabled"

	// Patroni synchronous_mode tradeoff. Off = async (availability);
	// On = sync, RPO=0 but tolerates losing the sync standby; Strict =
	// refuses writes when no sync standby is available (durability over
	// availability).
	DbClusterSyncModeOff    = "off"
	DbClusterSyncModeOn     = "on"
	DbClusterSyncModeStrict = "strict"

	// Where etcd runs when the agent deploys it.
	DbClusterEtcdDedicated = "dedicated"
	DbClusterEtcdColocated = "colocated"

	DbClusterMemberRoleLeader  = "leader"
	DbClusterMemberRoleReplica = "replica"
)

// DbCluster is a Patroni group behind one endpoint (VIP). Tenant apps
// connect to EndpointHost:WritePort (through PgBouncer/HAProxy), never a
// node-local Postgres. The agent owns Patroni/etcd deploy + config, so
// Config carries agent-deployable desired-state and CredentialsEnc the
// cluster-wide secrets; both are empty in Phase A (control-plane only).
type DbCluster struct {
	ID           uuid.UUID `json:"id"`
	Name         string    `json:"name"`
	Engine       string    `json:"engine"`
	EndpointHost string    `json:"endpoint_host"`
	WritePort    int       `json:"write_port"`
	ReadPort     int       `json:"read_port"`
	MaxDatabases int       `json:"max_databases"`
	SyncMode     string    `json:"sync_mode"`
	EtcdTopology string    `json:"etcd_topology"`
	// Config is agent-deployable desired-state (Patroni/HAProxy/etcd
	// params). Raw JSON so the panel stays agnostic to the agent's
	// schema; defaults to {}.
	Config json.RawMessage `json:"config"`
	// CredentialsEnc is AES-256-GCM ciphertext of cluster-wide secrets.
	// Never serialized to API clients.
	CredentialsEnc []byte    `json:"-"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// DbClusterMember binds a node to a cluster as a Patroni member. Role is
// a cached view for the admin UI; DDL routing relies on the agent's
// local leader-guard, not this field.
type DbClusterMember struct {
	ClusterID   uuid.UUID `json:"cluster_id"`
	NodeID      uuid.UUID `json:"node_id"`
	PatroniName string    `json:"patroni_name"`
	RestURL     string    `json:"rest_url"`
	Role        string    `json:"role"`
	// Health fields cached by the Phase E reconciler from Patroni REST
	// /cluster. All nullable: a never-polled or poll-failed member keeps
	// them nil, which the admin UI renders as "unknown". Observability
	// only; DDL routing relies on the agent's local leader-guard.
	State      *string    `json:"state,omitempty"`
	LagBytes   *int64     `json:"lag_bytes,omitempty"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}
