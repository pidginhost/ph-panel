-- PostgreSQL HA clusters (Patroni). A db_cluster is a Patroni group
-- behind one endpoint (VIP); tenants are placed on a cluster
-- (per-account in v1), separate from their web/all_in_one node. The
-- agent owns deploy + config of Patroni/etcd (no Ansible), so the
-- cluster row carries agent-deployable desired-state (config JSONB)
-- and cluster-wide secrets (credentials_enc), filled by later
-- agent-bootstrap phases. Phase A is additive and backward-compatible:
-- every new column on existing tables is nullable / defaulted, so
-- legacy node-local placement (accounts.node_id) is unchanged.

CREATE TABLE db_clusters (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name            TEXT NOT NULL UNIQUE,
    engine          TEXT NOT NULL CHECK (engine IN ('postgresql', 'mariadb')),
    -- VIP / DNS name that tenant apps connect to. Apps never reach a
    -- node-local Postgres; they go through the cluster endpoint
    -- (PgBouncer -> HAProxy -> leader).
    endpoint_host   TEXT NOT NULL,
    write_port      INT  NOT NULL DEFAULT 5000 CHECK (write_port BETWEEN 1 AND 65535),  -- HAProxy /leader frontend
    read_port       INT  NOT NULL DEFAULT 5001 CHECK (read_port BETWEEN 1 AND 65535),  -- HAProxy /replica frontend
    -- Capacity cap (blast radius). 0 = unlimited; shard by adding
    -- clusters. Enforced by the placer's PickWithCapacity.
    max_databases   INT  NOT NULL DEFAULT 0 CHECK (max_databases >= 0),
    -- Patroni synchronous_mode tradeoff, per-cluster: 'off' (async,
    -- availability), 'on' (sync, RPO=0, non-strict - default), 'strict'
    -- (sync, refuses writes if no sync standby).
    sync_mode       TEXT NOT NULL DEFAULT 'on'
                    CHECK (sync_mode IN ('off', 'on', 'strict')),
    -- Where etcd runs when the agent deploys it. 'dedicated' (own
    -- nodes/disk - safest, avoids fsync-contention false failovers)
    -- vs 'colocated' (etcd on the DB nodes). Configurable per cluster.
    etcd_topology   TEXT NOT NULL DEFAULT 'dedicated'
                    CHECK (etcd_topology IN ('dedicated', 'colocated')),
    -- Agent-deployable desired-state: Patroni params (ttl/loop_wait/
    -- retry_timeout/watchdog/failsafe), HAProxy/keepalived (VIP, VRID,
    -- interface), PgBouncer knobs. Filled by the agent-bootstrap phase;
    -- empty in Phase A. Kept separate from credentials so an audit log
    -- can render it without leaking secrets (mirrors providers.config).
    config          JSONB NOT NULL DEFAULT '{}'::jsonb,
    -- AES-256-GCM ciphertext of cluster-wide secrets (replication +
    -- superuser credentials) the agent needs to bootstrap members.
    -- Nullable: Phase A registers clusters without secrets. Mirrors
    -- providers.credentials_enc.
    credentials_enc BYTEA,
    status          TEXT NOT NULL DEFAULT 'active'
                    CHECK (status IN ('active', 'disabled')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE db_cluster_members (
    cluster_id   UUID NOT NULL REFERENCES db_clusters(id) ON DELETE CASCADE,
    node_id      UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    -- Patroni member name (spec.name in patroni.yml).
    patroni_name TEXT NOT NULL,
    -- Patroni REST base URL (http://ip:8008) for /cluster health polls
    -- and the leader-guard.
    rest_url     TEXT NOT NULL,
    -- Cached last-known Patroni role; the health reconciler (Phase E)
    -- keeps it current. Routing never trusts this for correctness - the
    -- agent's local leader-guard decides who runs DDL - it is for the
    -- admin UI and operator visibility.
    role         TEXT NOT NULL DEFAULT 'replica'
                 CHECK (role IN ('leader', 'replica')),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (cluster_id, node_id)
);

CREATE UNIQUE INDEX idx_db_cluster_members_node ON db_cluster_members(node_id);
CREATE UNIQUE INDEX idx_db_cluster_members_patroni_name
    ON db_cluster_members(cluster_id, patroni_name);

-- nodes.db_cluster_id marks a node as a clustered Patroni member. It is
-- additive on top of the matching database capability flag, so a node
-- can be DB-only or DB + web (apps_enabled) at once. NULL = not a
-- cluster member (legacy / standalone).
ALTER TABLE nodes    ADD COLUMN db_cluster_id UUID REFERENCES db_clusters(id);
-- accounts.db_cluster_id NULL = legacy node-local placement (fall back
-- to accounts.node_id). Per-account pointer for v1: databases inherit
-- account placement, matching today's node_id model.
ALTER TABLE accounts ADD COLUMN db_cluster_id UUID REFERENCES db_clusters(id);

CREATE INDEX idx_nodes_db_cluster    ON nodes(db_cluster_id)    WHERE db_cluster_id IS NOT NULL;
CREATE INDEX idx_accounts_db_cluster ON accounts(db_cluster_id) WHERE db_cluster_id IS NOT NULL;
