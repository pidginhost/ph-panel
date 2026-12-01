-- Phase F: migrate legacy node-local databases onto a Patroni cluster.
-- db_cluster_migrations tracks one operator-initiated, resumable migration of
-- an account's PostgreSQL databases onto a target cluster, then the flip of
-- accounts.db_cluster_id. Mirrors account_migrations (node->node) but is
-- account->cluster: it carries target_cluster_id instead of dest_node_id. The
-- per-database child table makes a resume skip already-imported DBs.
CREATE TABLE db_cluster_migrations (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id        uuid NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    target_cluster_id uuid NOT NULL REFERENCES db_clusters(id) ON DELETE CASCADE,
    -- Source node the account's databases live on at migration start. Nullable
    -- so a row survives node deletion for audit.
    source_node_id    uuid REFERENCES nodes(id) ON DELETE SET NULL,
    status            text NOT NULL DEFAULT 'running'
                      CHECK (status IN ('running', 'success', 'failed')),
    phase             text NOT NULL DEFAULT 'validating',
    error             text NOT NULL DEFAULT '',
    started_at        timestamptz NOT NULL DEFAULT now(),
    finished_at       timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_db_cluster_migrations_account ON db_cluster_migrations(account_id);

-- Per-database progress, one row per PostgreSQL database being moved. Phase
-- gates re-export/re-import on resume; bytes is the last imported dump size.
CREATE TABLE db_cluster_migration_databases (
    migration_id uuid NOT NULL REFERENCES db_cluster_migrations(id) ON DELETE CASCADE,
    database_id  uuid NOT NULL REFERENCES databases(id) ON DELETE CASCADE,
    phase        text NOT NULL DEFAULT 'pending'
                 CHECK (phase IN ('pending', 'exporting', 'creating', 'importing', 'verifying', 'completed', 'failed')),
    bytes        bigint NOT NULL DEFAULT 0 CHECK (bytes >= 0),
    error        text NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (migration_id, database_id)
);
