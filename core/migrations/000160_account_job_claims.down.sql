DROP INDEX IF EXISTS idx_db_cluster_migrations_one_running;
ALTER TABLE db_cluster_migrations DROP COLUMN IF EXISTS heartbeat_at;

DROP TABLE IF EXISTS backup_restores;

DROP INDEX IF EXISTS idx_account_migrations_one_running;
ALTER TABLE account_migrations DROP COLUMN IF EXISTS heartbeat_at;
