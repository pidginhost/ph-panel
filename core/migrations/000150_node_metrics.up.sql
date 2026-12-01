-- node_metrics holds the periodic host samples the agent reports as
-- events: Postfix queue depth, rspamd action counters, and one row per
-- queued message. They arrive on the same ControlService.ReportEvents
-- channel as operator-relevant events, but they are telemetry, not
-- events: a single node with a single tenant produced roughly 120 rows
-- an hour in node_events, which drowned the admin Events feed and grows
-- without bound at fleet scale.
--
-- Splitting them out keeps node_events a log of things an operator
-- should look at, and lets telemetry carry a much shorter retention.
CREATE TABLE node_metrics (
    id          BIGSERIAL PRIMARY KEY,
    node_id     UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    -- The agent's outbox id for the sample. It is what makes a retry
    -- idempotent; the agent timestamp is not a safe substitute because
    -- two distinct queue samples can carry the same one.
    event_id    TEXT NOT NULL,
    metric_type TEXT NOT NULL,
    -- Empty for host-level samples. For per-object samples it is the
    -- object's stable id (a Postfix queue id), so "the current queue"
    -- is one DISTINCT ON away instead of a scan of repeated samples.
    metric_key  TEXT NOT NULL DEFAULT '',
    -- sampled_at is the agent's clock; received_at is the panel's.
    -- Retention and ordering use the panel's, so a skewed agent cannot
    -- keep rows forever or make a fresh row look stale on arrival.
    sampled_at  TIMESTAMPTZ NOT NULL,
    received_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    metadata    JSONB NOT NULL DEFAULT '{}',
    UNIQUE (node_id, event_id)
);

-- "latest sample per node (and per queue id)" for the admin mail-ops
-- view. Ordered by id, not a timestamp: two inserts can share
-- received_at and a wall-clock correction can move it backwards.
CREATE INDEX idx_node_metrics_latest
    ON node_metrics (metric_type, node_id, metric_key, id DESC);

-- Retention prune scans by age across every type.
CREATE INDEX idx_node_metrics_received_at ON node_metrics (received_at);

-- Both report generation and the events prune scan node_events by
-- receive window across every node. The existing indexes lead with
-- node_id or event_type and cannot bound those scans.
CREATE INDEX idx_node_events_received_at ON node_events (received_at);
