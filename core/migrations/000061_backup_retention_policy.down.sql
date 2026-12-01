ALTER TABLE backup_configs
    DROP COLUMN IF EXISTS retention_monthly_days,
    DROP COLUMN IF EXISTS retention_weekly_days,
    DROP COLUMN IF EXISTS retention_daily_days;
