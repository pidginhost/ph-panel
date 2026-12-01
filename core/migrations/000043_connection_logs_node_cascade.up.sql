-- connection_logs.node_id was originally declared as a plain
-- FK with the default NO ACTION rule, so deleting a node with
-- log rows surfaced as a constraint violation in the admin
-- DeleteNode handler instead of cascading. The other FKs to
-- nodes(id) (node_health, node_events, bootstrap_tokens, alerts)
-- already cascade; this brings connection_logs in line. Logs
-- about a removed node have no audit value once the node row
-- is gone, so cascade-delete is the right semantic.
ALTER TABLE connection_logs
    DROP CONSTRAINT IF EXISTS connection_logs_node_id_fkey;

ALTER TABLE connection_logs
    ADD CONSTRAINT connection_logs_node_id_fkey
    FOREIGN KEY (node_id) REFERENCES nodes(id) ON DELETE CASCADE;
