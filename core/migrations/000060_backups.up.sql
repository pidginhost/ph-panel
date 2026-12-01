-- Backups (ROADMAP #19). One row in backup_configs per node carries
-- the per-node restic repo URL + S3 credentials + encryption
-- passphrase the agent uses to read/write its repo. One row in
-- backups per restic snapshot recorded by the agent. The panel is
-- the scheduler + catalog; the agent is the runner.
--
-- Credential columns are BYTEA holding AES-256-GCM ciphertext
-- (nonce || ct) produced by core/internal/crypto.Encrypt with the
-- panel master key. Operator never sees the passphrase; loss of the
-- panel DB = loss of backups, documented in docs/book/src/backups.md.
-- Add the four enc columns to crypto.RotationPlan() so the
-- key-rotation tool covers them.
CREATE TABLE IF NOT EXISTS backup_configs (
    node_id            uuid PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    enabled            BOOLEAN NOT NULL DEFAULT FALSE,
    s3_endpoint        TEXT    NOT NULL DEFAULT '',
    s3_bucket          TEXT    NOT NULL DEFAULT '',
    s3_region          TEXT    NOT NULL DEFAULT '',
    repo_url           TEXT    NOT NULL DEFAULT '',
    s3_access_key_enc  BYTEA,
    s3_secret_key_enc  BYTEA,
    repo_passphrase_enc BYTEA,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Backup catalog. Each row = one restic snapshot in the per-node
-- repo, scoped to a single tenant (one tenant snapshot bundles
-- /home/<user> + per-DB dumps).
--
-- retention_class drives the panel-side retention sweep:
--   "daily"   - kept N days (config.retention_daily, default 7)
--   "weekly"  - kept N weeks (default 4)
--   "monthly" - reserved; not produced in v1
-- Snapshots that age past their class call ForgetBackup on the
-- agent, which restic-prunes the repo.
--
-- status walks pending -> running -> success / failed. The taken_at
-- timestamp is stamped at run start so retention sweeps can age
-- pending rows that crashed mid-run.
CREATE TABLE IF NOT EXISTS backups (
    id                 uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id          uuid        NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    node_id            uuid        NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    restic_snapshot_id TEXT        NOT NULL DEFAULT '',
    bytes              BIGINT      NOT NULL DEFAULT 0,
    sha256             TEXT        NOT NULL DEFAULT '',
    retention_class    VARCHAR(16) NOT NULL DEFAULT 'daily'
        CHECK (retention_class IN ('daily', 'weekly', 'monthly')),
    status             VARCHAR(16) NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'running', 'success', 'failed')),
    error              TEXT        NOT NULL DEFAULT '',
    taken_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at        TIMESTAMPTZ,
    CONSTRAINT backups_success_snapshot_required
        CHECK (status <> 'success' OR restic_snapshot_id <> '')
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_backups_node_snapshot
    ON backups(node_id, restic_snapshot_id)
    WHERE restic_snapshot_id <> '';
CREATE INDEX IF NOT EXISTS idx_backups_tenant_taken
    ON backups(tenant_id, taken_at DESC);
CREATE INDEX IF NOT EXISTS idx_backups_retention
    ON backups(retention_class, taken_at);
