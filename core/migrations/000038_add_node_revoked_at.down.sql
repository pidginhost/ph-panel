DROP INDEX IF EXISTS idx_nodes_revoked;
ALTER TABLE nodes DROP COLUMN revoked_at;
