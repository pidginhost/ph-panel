ALTER TABLE accounts
    DROP COLUMN IF EXISTS cpu_pct_5min,
    DROP COLUMN IF EXISTS concurrent_procs,
    DROP COLUMN IF EXISTS error_count_5min;
