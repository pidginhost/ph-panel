ALTER TABLE db_cluster_members
    DROP COLUMN IF EXISTS last_seen_at,
    DROP COLUMN IF EXISTS lag_bytes,
    DROP COLUMN IF EXISTS state;
