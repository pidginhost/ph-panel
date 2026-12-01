ALTER TABLE node_health
    DROP COLUMN disk_total_bytes,
    DROP COLUMN mem_total_bytes,
    DROP COLUMN cpu_count,
    DROP COLUMN disk_pct,
    DROP COLUMN mem_pct,
    DROP COLUMN cpu_pct;
