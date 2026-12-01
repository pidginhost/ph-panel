ALTER TABLE connection_logs
    DROP CONSTRAINT IF EXISTS connection_logs_node_id_fkey;

ALTER TABLE connection_logs
    ADD CONSTRAINT connection_logs_node_id_fkey
    FOREIGN KEY (node_id) REFERENCES nodes(id);
