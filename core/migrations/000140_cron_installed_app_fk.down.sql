DROP INDEX IF EXISTS idx_cron_jobs_installed_app;
ALTER TABLE cron_jobs DROP COLUMN IF EXISTS installed_app_id;
