ALTER TABLE accounts
    DROP COLUMN IF EXISTS override_redis_max_memory_mb,
    DROP COLUMN IF EXISTS redis_used_mb;
