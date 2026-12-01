ALTER TABLE accounts
    DROP COLUMN IF EXISTS memory_used_mb,
    DROP COLUMN IF EXISTS memory_limit_mb;
