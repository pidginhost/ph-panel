-- Per-tenant runtime metrics fed by the agent's `tenant_usage`
-- event stream (`internal/usage.CPUReporter` and the planned
-- `error_log` collector). These join `disk_used_mb` and
-- `bandwidth_used_mb` already on the table; only the latest
-- snapshot is held — historical series live in the node_events
-- log for ad-hoc analysis.
--
-- cpu_pct_5min is a percentage with one decimal of precision;
-- 100 == one full core, a tenant on a multi-core plan can
-- legitimately exceed 100. Stored as DOUBLE PRECISION because
-- NUMERIC has higher overhead and we never sum these values.
--
-- concurrent_procs counts PIDs in the tenant's cgroup at sample
-- time — typically php-fpm workers; an idle tenant reads 0.
--
-- error_count_5min is the per-minute-rolling count of nginx +
-- runtime error_log lines, multiplied by 5 (so the column reads
-- "errors in the last 5 minutes"). Roughly comparable across
-- tenants because tick cadence is fixed.
ALTER TABLE accounts
    ADD COLUMN cpu_pct_5min DOUBLE PRECISION NOT NULL DEFAULT 0,
    ADD COLUMN concurrent_procs INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN error_count_5min INTEGER NOT NULL DEFAULT 0;
