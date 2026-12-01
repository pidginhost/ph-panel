-- Account job schemas, kept separate from the backup heartbeat migration
-- (159). IF NOT EXISTS lets a database that already has some of these
-- definitions apply the rest.
ALTER TABLE account_migrations
    ADD COLUMN IF NOT EXISTS heartbeat_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

-- One running migration per account. Older duplicates left by the unguarded
-- path are failed before the index is built.
UPDATE account_migrations AS m
   SET status = 'failed',
       error = 'interrupted: superseded by a newer migration of the same account',
       finished_at = NOW(),
       updated_at = NOW()
 WHERE m.status = 'running'
   AND EXISTS (
       SELECT 1
         FROM account_migrations AS n
        WHERE n.account_id = m.account_id
          AND n.status = 'running'
          AND (n.started_at, n.id) > (m.started_at, m.id)
   );

CREATE UNIQUE INDEX IF NOT EXISTS idx_account_migrations_one_running
    ON account_migrations(account_id)
    WHERE status = 'running';

-- A full restore of a tenant from a catalog snapshot, run in the background.
-- The row is what the tenant and the operator see once the request that
-- started it has returned. One restore runs per tenant at a time.
CREATE TABLE IF NOT EXISTS backup_restores (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      uuid        NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    backup_id      uuid        REFERENCES backups(id) ON DELETE SET NULL,
    snapshot_id    TEXT        NOT NULL DEFAULT '',
    status         VARCHAR(16) NOT NULL DEFAULT 'running'
        CHECK (status IN ('running', 'success', 'failed')),
    phase          VARCHAR(16) NOT NULL DEFAULT 'queued'
        CHECK (phase IN ('queued', 'suspending', 'restoring', 'resuming', 'completed')),
    error          TEXT        NOT NULL DEFAULT '',
    left_suspended BOOLEAN     NOT NULL DEFAULT FALSE,
    heartbeat_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at    TIMESTAMPTZ,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT backup_restores_finished_status
        CHECK ((status = 'running' AND finished_at IS NULL) OR (status <> 'running' AND finished_at IS NOT NULL))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_backup_restores_one_running
    ON backup_restores(tenant_id)
    WHERE status = 'running';
CREATE INDEX IF NOT EXISTS idx_backup_restores_tenant_started
    ON backup_restores(tenant_id, started_at DESC);

ALTER TABLE db_cluster_migrations
    ADD COLUMN IF NOT EXISTS heartbeat_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

-- One running database cluster migration per account. Older duplicates are
-- failed first; a failed row stays resumable.
UPDATE db_cluster_migrations AS m
   SET status = 'failed',
       error = 'interrupted: superseded by a newer migration of the same account',
       finished_at = NOW(),
       updated_at = NOW()
 WHERE m.status = 'running'
   AND EXISTS (
       SELECT 1
         FROM db_cluster_migrations AS n
        WHERE n.account_id = m.account_id
          AND n.status = 'running'
          AND (n.started_at, n.id) > (m.started_at, m.id)
   );

CREATE UNIQUE INDEX IF NOT EXISTS idx_db_cluster_migrations_one_running
    ON db_cluster_migrations(account_id)
    WHERE status = 'running';
