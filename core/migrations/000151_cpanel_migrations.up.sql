CREATE TABLE IF NOT EXISTS cpanel_migrations (
    id                       uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    created_by               uuid        NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    reseller_id              uuid        NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    source_kind              VARCHAR(8)  NOT NULL
        CHECK (source_kind IN ('remote', 'upload')),
    source_host              TEXT        NOT NULL DEFAULT '',
    source_port              INTEGER     NOT NULL DEFAULT 2083,
    source_username          TEXT        NOT NULL DEFAULT '',
    source_token_enc         BYTEA,
    insecure_skip_tls        BOOLEAN     NOT NULL DEFAULT FALSE,
    account_id               uuid        REFERENCES accounts(id) ON DELETE SET NULL,
    node_id                  uuid        REFERENCES nodes(id) ON DELETE RESTRICT,
    plan_id                  uuid        REFERENCES plans(id) ON DELETE SET NULL,
    auto_apply               BOOLEAN     NOT NULL DEFAULT FALSE,
    staging_id               TEXT        NOT NULL DEFAULT '',
    archive_bytes            BIGINT      NOT NULL DEFAULT 0,
    plan_json                JSONB,
    result_json              JSONB,
    credentials_enc          BYTEA,
    credentials_revealed_at  TIMESTAMPTZ,
    status                   VARCHAR(16) NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'running', 'success', 'failed', 'canceled')),
    phase                    VARCHAR(32) NOT NULL DEFAULT 'validating'
        CHECK (phase IN (
            'validating',
            'preparing_source',
            'staging',
            'parsing',
            'awaiting_review',
            'applying',
            'transferring',
            'completed'
        )),
    error                    TEXT        NOT NULL DEFAULT '',
    claimed_by               TEXT        NOT NULL DEFAULT '',
    claimed_at               TIMESTAMPTZ,
    started_at               TIMESTAMPTZ,
    finished_at              TIMESTAMPTZ,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT cpanel_migrations_finished_status
        CHECK ((status IN ('pending', 'running') AND finished_at IS NULL)
            OR (status NOT IN ('pending', 'running') AND finished_at IS NOT NULL)),
    CONSTRAINT cpanel_migrations_remote_source
        CHECK (source_kind <> 'remote'
            OR (source_host <> '' AND source_username <> ''))
);

CREATE INDEX IF NOT EXISTS idx_cpanel_migrations_status_created
    ON cpanel_migrations(status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_cpanel_migrations_creator_created
    ON cpanel_migrations(created_by, created_at DESC);
