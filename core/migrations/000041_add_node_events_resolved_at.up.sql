-- resolved_at flags an orphan event the operator has acted on (adopted
-- the agent's resource into the panel, or pushed a DELETE to clean it
-- up). The drift-and-orphans UI filters resolved rows out so the feed
-- shows only outstanding work; the row itself is preserved for audit
-- and for cross-referencing with audit_logs / node_events history.
--
-- Nullable by design: pre-existing rows and non-orphan event types
-- never carry a resolution timestamp. Partial index keeps the unresolved
-- subset cheap to scan since outstanding orphans are typically a tiny
-- fraction of the full event log.
ALTER TABLE node_events
    ADD COLUMN resolved_at TIMESTAMPTZ;

CREATE INDEX idx_node_events_unresolved
    ON node_events(event_type, received_at DESC)
    WHERE resolved_at IS NULL
      AND event_type IN ('orphan_detected', 'resource_missing');
