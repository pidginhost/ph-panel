-- Phase E (health reconciler). The panel polls each Patroni member's
-- REST /cluster endpoint on a cadence and caches the result here for the
-- admin UI and operator visibility. Routing never trusts these columns
-- for correctness -- the agent's local leader-guard decides who runs DDL
-- -- they are observability only. All nullable: a member that has never
-- been polled (or whose poll failed) stays NULL, which the UI renders as
-- "unknown" rather than a misleading zero, mirroring node_health's
-- nullable load fields.
ALTER TABLE db_cluster_members
    -- Raw Patroni member state (e.g. running, streaming, stopped). The
    -- role column stays the folded leader/replica view; state carries
    -- the finer Patroni status verbatim.
    ADD COLUMN state        TEXT,
    -- Replication lag in bytes as reported by Patroni; the leader reports
    -- 0. NULL = unknown (never polled / poll failed).
    ADD COLUMN lag_bytes    BIGINT,
    -- Panel wall-clock at the last successful poll of this member. NULL =
    -- never seen. Drives staleness detection in the admin UI.
    ADD COLUMN last_seen_at TIMESTAMPTZ;
