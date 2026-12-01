-- Snapshots still in a restic repository after their catalog row went away:
-- deleting an account cascades its backups rows, and a backup can finish
-- after that. The retention sweep forgets each one through the agent of
-- node_id and then deletes the row; a failure is recorded and retried on
-- the next sweep. Before a node is deleted its rows move to a node sharing
-- the same repository. tenant_id has no foreign key because the account is
-- normally gone.
CREATE TABLE IF NOT EXISTS backup_pending_forgets (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    node_id     uuid        NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    snapshot_id TEXT        NOT NULL CHECK (snapshot_id <> ''),
    tenant_id   uuid        NOT NULL,
    attempts    INTEGER     NOT NULL DEFAULT 0,
    last_error  TEXT        NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT backup_pending_forgets_node_snapshot UNIQUE (node_id, snapshot_id)
);

-- A finished account migration is history the operator reads, and it keeps
-- the ids of the nodes it moved between after either node is deleted, as
-- audit_logs does. The foreign keys made any node that was ever a migration
-- endpoint impossible to delete. Node delete refuses while a migration that
-- names the node is still running.
ALTER TABLE account_migrations
    DROP CONSTRAINT IF EXISTS account_migrations_source_node_id_fkey,
    DROP CONSTRAINT IF EXISTS account_migrations_dest_node_id_fkey;

-- The same for cPanel imports: a finished job keeps the id of the node it
-- targeted. Node delete refuses while a pending or running import names it.
ALTER TABLE cpanel_migrations
    DROP CONSTRAINT IF EXISTS cpanel_migrations_node_id_fkey;
