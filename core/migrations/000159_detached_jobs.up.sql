-- Long-running backup, restore, and migration work runs off the HTTP request
-- that started it. Each running row carries a heartbeat the run refreshes, so
-- a row left behind by a panel that died mid-run can be told apart from live
-- work and failed instead of blocking the tenant forever.
ALTER TABLE backups
    ADD COLUMN IF NOT EXISTS heartbeat_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

CREATE INDEX IF NOT EXISTS idx_backups_running_heartbeat
    ON backups(heartbeat_at)
    WHERE status IN ('pending', 'running');
