-- A resumed migration keeps its history, but only its current worker may
-- update progress or finish the row.
ALTER TABLE db_cluster_migrations
    ADD COLUMN run_id UUID NOT NULL DEFAULT gen_random_uuid();
