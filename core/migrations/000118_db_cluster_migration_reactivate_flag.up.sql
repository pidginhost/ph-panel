ALTER TABLE db_cluster_migrations
    ADD COLUMN reactivate_account boolean NOT NULL DEFAULT false;
