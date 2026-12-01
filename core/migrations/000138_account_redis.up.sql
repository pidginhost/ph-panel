ALTER TABLE accounts
    ADD COLUMN IF NOT EXISTS override_redis_max_memory_mb INTEGER,
    ADD COLUMN IF NOT EXISTS redis_used_mb                BIGINT NOT NULL DEFAULT 0;
