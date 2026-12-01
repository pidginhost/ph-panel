-- node_health is the panel's liveness view of each agent. Exactly one row
-- per node (PK on node_id). Every agent Heartbeat RPC UPSERTs here; the
-- received_at column is the authoritative "is this node reachable?"
-- signal that the write-gate middleware consults before accepting
-- user-initiated changes targeted at the node.
--
-- agent_sent_at is the agent's own wall-clock reading at send time,
-- stored for clock-drift analysis only. Liveness decisions are made on
-- the panel's own received_at.
CREATE TABLE node_health (
    node_id         UUID PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    received_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    agent_sent_at   TIMESTAMPTZ,
    agent_version   TEXT NOT NULL DEFAULT '',
    build_hash      TEXT NOT NULL DEFAULT '',
    uptime_seconds  BIGINT NOT NULL DEFAULT 0,
    tenant_count    INTEGER NOT NULL DEFAULT 0,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- received_at is scanned by the write-gate middleware on every
-- resource-mutating request, so it needs an index sized for
-- node-by-node lookups. A partial index is not warranted: every
-- node row has exactly one health row once the agent has checked in.
CREATE INDEX idx_node_health_received ON node_health(received_at DESC);
