DROP INDEX IF EXISTS idx_accounts_db_cluster;
DROP INDEX IF EXISTS idx_nodes_db_cluster;
DROP INDEX IF EXISTS idx_db_cluster_members_patroni_name;
DROP INDEX IF EXISTS idx_db_cluster_members_node;
ALTER TABLE accounts DROP COLUMN IF EXISTS db_cluster_id;
ALTER TABLE nodes    DROP COLUMN IF EXISTS db_cluster_id;
DROP TABLE IF EXISTS db_cluster_members;
DROP TABLE IF EXISTS db_clusters;
