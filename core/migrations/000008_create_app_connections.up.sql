CREATE TABLE app_connections (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id      UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    app             VARCHAR(50) NOT NULL,
    protocol        VARCHAR(50) NOT NULL,
    host            VARCHAR(255) NOT NULL,
    port            INT NOT NULL,
    username        VARCHAR(255),
    credentials_enc BYTEA,
    root_path       VARCHAR(500),
    extra_config    JSONB DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(account_id, app)
);

CREATE INDEX idx_app_connections_account ON app_connections(account_id);
