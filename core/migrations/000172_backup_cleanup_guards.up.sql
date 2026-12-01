-- History keeps node IDs, but active jobs must still reference live nodes.
-- Foreign keys serialize admission with deletion, including concurrent writes.
ALTER TABLE account_migrations
    ADD COLUMN active_source_node_id uuid GENERATED ALWAYS AS
        (CASE WHEN status = 'running' THEN source_node_id END) STORED
        REFERENCES nodes(id) ON DELETE RESTRICT,
    ADD COLUMN active_dest_node_id uuid GENERATED ALWAYS AS
        (CASE WHEN status = 'running' THEN dest_node_id END) STORED
        REFERENCES nodes(id) ON DELETE RESTRICT;

ALTER TABLE cpanel_migrations
    ADD COLUMN active_node_id uuid GENERATED ALWAYS AS
        (CASE WHEN status IN ('pending', 'running') THEN node_id END) STORED
        REFERENCES nodes(id) ON DELETE RESTRICT;

ALTER TABLE backups ADD COLUMN retain_until timestamptz;
