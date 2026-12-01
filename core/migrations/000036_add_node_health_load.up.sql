-- Host-load columns extend node_health with the per-heartbeat resource
-- utilisation snapshot the agent already sends in HeartbeatRequest.load.
-- Every column is NULL-able: an agent that cannot gather accurate
-- readings on its host (dev builds on unsupported OS, first heartbeat
-- before the sampler has run a full interval) omits the sub-message,
-- and the panel records "unknown" rather than a misleading zero.
ALTER TABLE node_health
    ADD COLUMN cpu_pct           DOUBLE PRECISION,
    ADD COLUMN mem_pct           DOUBLE PRECISION,
    ADD COLUMN disk_pct          DOUBLE PRECISION,
    ADD COLUMN cpu_count         INTEGER,
    ADD COLUMN mem_total_bytes   BIGINT,
    ADD COLUMN disk_total_bytes  BIGINT;
