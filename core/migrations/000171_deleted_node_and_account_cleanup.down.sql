-- NOT VALID: history rows may name nodes deleted since the up migration.
ALTER TABLE account_migrations
    ADD CONSTRAINT account_migrations_source_node_id_fkey
        FOREIGN KEY (source_node_id) REFERENCES nodes(id) ON DELETE RESTRICT NOT VALID,
    ADD CONSTRAINT account_migrations_dest_node_id_fkey
        FOREIGN KEY (dest_node_id) REFERENCES nodes(id) ON DELETE RESTRICT NOT VALID;

ALTER TABLE cpanel_migrations
    ADD CONSTRAINT cpanel_migrations_node_id_fkey
        FOREIGN KEY (node_id) REFERENCES nodes(id) ON DELETE RESTRICT NOT VALID;

DROP TABLE IF EXISTS backup_pending_forgets;
