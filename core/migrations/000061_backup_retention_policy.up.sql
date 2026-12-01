ALTER TABLE backup_configs
    ADD COLUMN IF NOT EXISTS retention_daily_days INTEGER NOT NULL DEFAULT 7
        CHECK (retention_daily_days > 0),
    ADD COLUMN IF NOT EXISTS retention_weekly_days INTEGER NOT NULL DEFAULT 28
        CHECK (retention_weekly_days > 0),
    ADD COLUMN IF NOT EXISTS retention_monthly_days INTEGER NOT NULL DEFAULT 90
        CHECK (retention_monthly_days > 0);
