CREATE TABLE IF NOT EXISTS protected_directories (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id    uuid NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id     uuid NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    path          TEXT NOT NULL,
    realm         TEXT NOT NULL DEFAULT 'Protected Area',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT protected_directories_path_not_empty CHECK (length(trim(path)) > 0),
    CONSTRAINT protected_directories_unique_path UNIQUE (domain_id, path)
);

CREATE TABLE IF NOT EXISTS protected_directory_users (
    id                       uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    protected_directory_id   uuid NOT NULL REFERENCES protected_directories(id) ON DELETE CASCADE,
    username                 TEXT NOT NULL,
    password_hash            TEXT NOT NULL,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT protected_directory_users_username_not_empty CHECK (length(trim(username)) > 0),
    CONSTRAINT protected_directory_users_hash_not_empty CHECK (length(trim(password_hash)) > 0),
    CONSTRAINT protected_directory_users_unique UNIQUE (protected_directory_id, username)
);

CREATE INDEX IF NOT EXISTS idx_protected_directories_account
    ON protected_directories(account_id, domain_id);

CREATE TABLE IF NOT EXISTS account_onboarding_states (
    account_id    uuid PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    skipped_at    TIMESTAMPTZ,
    completed_at  TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS webhook_endpoints (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id     uuid REFERENCES accounts(id) ON DELETE CASCADE,
    created_by     uuid REFERENCES users(id) ON DELETE SET NULL,
    name           TEXT NOT NULL,
    url            TEXT NOT NULL,
    secret_enc     BYTEA,
    event_types    TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    enabled        BOOLEAN NOT NULL DEFAULT TRUE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT webhook_endpoints_name_not_empty CHECK (length(trim(name)) > 0),
    CONSTRAINT webhook_endpoints_url_not_empty CHECK (length(trim(url)) > 0)
);

CREATE INDEX IF NOT EXISTS idx_webhook_endpoints_account
    ON webhook_endpoints(account_id);
CREATE INDEX IF NOT EXISTS idx_webhook_endpoints_enabled
    ON webhook_endpoints(enabled);

CREATE TABLE IF NOT EXISTS webhook_deliveries (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    endpoint_id        uuid NOT NULL REFERENCES webhook_endpoints(id) ON DELETE CASCADE,
    event_type         TEXT NOT NULL,
    scope_account_id   uuid REFERENCES accounts(id) ON DELETE SET NULL,
    payload            JSONB NOT NULL DEFAULT '{}'::jsonb,
    status             TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'sent', 'failed', 'dead')),
    attempts           INTEGER NOT NULL DEFAULT 0,
    http_status        INTEGER,
    error              TEXT NOT NULL DEFAULT '',
    delivered_at       TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_endpoint_created
    ON webhook_deliveries(endpoint_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_scope
    ON webhook_deliveries(scope_account_id, event_type, created_at DESC);
