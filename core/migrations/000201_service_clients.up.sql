CREATE TABLE service_clients (
    id                      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    reseller_id             UUID NOT NULL REFERENCES users(id),
    name                    TEXT NOT NULL UNIQUE CHECK (btrim(name) <> ''),
    plan_id                 UUID NOT NULL REFERENCES plans(id),
    paused                  BOOLEAN NOT NULL DEFAULT FALSE,
    removals_per_hour       INTEGER NOT NULL DEFAULT 20 CHECK (removals_per_hour > 0),
    site_removals_per_hour  INTEGER NOT NULL DEFAULT 100 CHECK (site_removals_per_hour > 0),
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE service_credentials (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id       UUID NOT NULL REFERENCES service_clients(id) ON DELETE CASCADE,
    token_hash      BYTEA NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    last_four       VARCHAR(4) NOT NULL CHECK (length(last_four) = 4),
    allowed_cidrs   TEXT[] NOT NULL CHECK (cardinality(allowed_cidrs) > 0),
    expires_at      TIMESTAMPTZ,
    revoked_at      TIMESTAMPTZ,
    last_used_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_service_credentials_client ON service_credentials (client_id, created_at DESC);

CREATE TABLE service_accounts (
    id                    UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id             UUID NOT NULL REFERENCES service_clients(id) ON DELETE RESTRICT,
    ref                   TEXT NOT NULL CHECK (ref COLLATE "C" ~ '^[A-Za-z0-9_-]{1,64}$'),
    owner                 TEXT NOT NULL CHECK (owner COLLATE "C" ~ '^[A-Za-z0-9_-]{1,64}$'),
    account_id            UUID UNIQUE REFERENCES accounts(id) ON DELETE SET NULL,
    -- Keep the node's tenant identity and limits after deleting the account.
    original_id           UUID NOT NULL UNIQUE,
    node_id               UUID NOT NULL,
    username              TEXT NOT NULL,
    sites                 INTEGER NOT NULL CHECK (sites > 0),
    disk_mb               BIGINT NOT NULL CHECK (disk_mb > 0),
    bandwidth_mb          BIGINT NOT NULL CHECK (bandwidth_mb > 0),
    wanted                TEXT NOT NULL DEFAULT 'active' CHECK (wanted IN ('active', 'suspended', 'removed')),
    operation             TEXT NOT NULL DEFAULT '',
    operation_started_at  TIMESTAMPTZ,
    operation_error       TEXT NOT NULL DEFAULT '',
    attempts              INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at       TIMESTAMPTZ,
    claimed_by            TEXT NOT NULL DEFAULT '',
    claimed_at            TIMESTAMPTZ,
    removed_at            TIMESTAMPTZ,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (client_id, ref),
    CHECK (account_id IS NULL OR account_id = original_id),
    CHECK ((claimed_by = '') = (claimed_at IS NULL))
);
CREATE INDEX idx_service_accounts_pending ON service_accounts (next_attempt_at, id) WHERE operation <> '';

CREATE TABLE service_removals (
    client_id  UUID NOT NULL REFERENCES service_clients(id) ON DELETE CASCADE,
    what       TEXT NOT NULL CHECK (what IN ('account', 'site')),
    at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_service_removals_window ON service_removals (client_id, what, at);

ALTER TABLE accounts ADD COLUMN billing_hold BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE audit_logs
    ADD COLUMN actor_type TEXT NOT NULL DEFAULT 'unknown'
        CHECK (actor_type IN ('session', 'api_token', 'service', 'system', 'unknown')),
    ADD COLUMN actor_credential_id UUID,
    ADD COLUMN on_behalf_of VARCHAR(64) NOT NULL DEFAULT '';

ALTER TABLE audit_logs ALTER COLUMN actor_type SET DEFAULT 'system';

ALTER TABLE api_tokens ADD COLUMN service_credential_id UUID REFERENCES service_credentials(id);
ALTER TABLE static_deploys
    ADD COLUMN service_credential_id UUID REFERENCES service_credentials(id),
    DROP CONSTRAINT static_deploys_source_check,
    ADD CONSTRAINT static_deploys_source_check CHECK (source IN ('session', 'api_token', 'service'));
CREATE INDEX idx_api_tokens_service ON api_tokens (service_credential_id, created_at)
    WHERE service_credential_id IS NOT NULL;
CREATE INDEX idx_static_deploys_service ON static_deploys (service_credential_id, created_at)
    WHERE service_credential_id IS NOT NULL;
