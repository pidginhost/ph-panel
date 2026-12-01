-- Per-tenant memory usage columns, populated by the agent's memory
-- reporter via the tenant_usage control event (memory_used_mb /
-- memory_limit_mb). memory_limit_mb 0 means "no cgroup ceiling".
ALTER TABLE accounts
    ADD COLUMN IF NOT EXISTS memory_used_mb  BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS memory_limit_mb BIGINT NOT NULL DEFAULT 0;
