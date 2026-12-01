DROP INDEX IF EXISTS idx_backups_running_heartbeat;
ALTER TABLE backups DROP COLUMN IF EXISTS heartbeat_at;
