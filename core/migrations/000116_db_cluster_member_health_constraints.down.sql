ALTER TABLE db_cluster_members
    DROP CONSTRAINT IF EXISTS db_cluster_members_lag_bytes_nonnegative;
