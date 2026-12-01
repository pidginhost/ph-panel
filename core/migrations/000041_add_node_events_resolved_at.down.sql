DROP INDEX IF EXISTS idx_node_events_unresolved;
ALTER TABLE node_events
    DROP COLUMN IF EXISTS resolved_at;
