ALTER TABLE backups DROP COLUMN retain_until;
ALTER TABLE cpanel_migrations DROP COLUMN active_node_id;
ALTER TABLE account_migrations
    DROP COLUMN active_source_node_id,
    DROP COLUMN active_dest_node_id;
