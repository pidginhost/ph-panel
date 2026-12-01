-- node_events is an append-only log of runtime events reported by
-- agents via the ControlService.ReportEvents RPC. Each agent generates
-- stable event_ids from its local outbox sequence; the panel dedupes
-- by (node_id, event_id) so retries of an in-flight batch are safe.
--
-- The append-only model is intentional: the admin UI surfaces "active
-- problems" by querying for the most recent events of a given type,
-- not by mutating rows. That keeps this table's hot path pure-insert
-- and survives schema evolution cleanly.
CREATE TABLE node_events (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    node_id       UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    event_id      TEXT NOT NULL,
    event_type    TEXT NOT NULL,
    severity      VARCHAR(10) NOT NULL DEFAULT 'info',
    resource_type TEXT NOT NULL DEFAULT '',
    resource_id   TEXT NOT NULL DEFAULT '',
    message       TEXT NOT NULL DEFAULT '',
    metadata      JSONB NOT NULL DEFAULT '{}',
    occurred_at   TIMESTAMPTZ NOT NULL,
    received_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (node_id, event_id)
);

-- Admin UI "recent events per node" feed.
CREATE INDEX idx_node_events_node_received ON node_events(node_id, received_at DESC);

-- Cross-fleet "show me every cert_renewal_failed" drill-downs.
CREATE INDEX idx_node_events_type ON node_events(event_type, received_at DESC);

-- "events about a specific domain/mailbox" lookups.
CREATE INDEX idx_node_events_resource ON node_events(resource_type, resource_id, received_at DESC)
    WHERE resource_type <> '';
