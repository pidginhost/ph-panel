CREATE TABLE IF NOT EXISTS account_migrations (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id     uuid        NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    source_node_id uuid        NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    dest_node_id   uuid        NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    backup_id      uuid        REFERENCES backups(id) ON DELETE SET NULL,
    status         VARCHAR(16) NOT NULL DEFAULT 'running'
        CHECK (status IN ('running', 'success', 'failed')),
    phase          VARCHAR(40) NOT NULL DEFAULT 'validating'
        CHECK (phase IN (
            'validating',
            'suspending',
            'backing_up',
            'moving_panel_pointer',
            'provisioning_destination',
            'restoring_destination',
            'activating_destination',
            'deprovisioning_source',
            'completed'
        )),
    error          TEXT        NOT NULL DEFAULT '',
    started_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at    TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT account_migrations_finished_status
        CHECK ((status = 'running' AND finished_at IS NULL) OR (status <> 'running' AND finished_at IS NOT NULL))
);

CREATE INDEX IF NOT EXISTS idx_account_migrations_account_started
    ON account_migrations(account_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_account_migrations_status_started
    ON account_migrations(status, started_at DESC);
