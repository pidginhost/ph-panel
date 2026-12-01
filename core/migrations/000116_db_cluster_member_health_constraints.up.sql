UPDATE db_cluster_members
   SET lag_bytes = NULL
 WHERE lag_bytes < 0;

ALTER TABLE db_cluster_members
    ADD CONSTRAINT db_cluster_members_lag_bytes_nonnegative
    CHECK (lag_bytes IS NULL OR lag_bytes >= 0);
