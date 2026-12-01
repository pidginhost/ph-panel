ALTER TABLE cron_jobs
    ADD COLUMN IF NOT EXISTS installed_app_id UUID REFERENCES installed_apps(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_cron_jobs_installed_app ON cron_jobs (installed_app_id);
