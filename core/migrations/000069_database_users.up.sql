CREATE TABLE database_users (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    engine     VARCHAR(32) NOT NULL,
    username   VARCHAR(64) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, engine, username)
);

CREATE INDEX idx_database_users_account ON database_users(account_id);

CREATE TABLE database_user_grants (
    user_id     UUID NOT NULL REFERENCES database_users(id) ON DELETE CASCADE,
    database_id UUID NOT NULL REFERENCES databases(id) ON DELETE CASCADE,
    privileges  TEXT[] NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, database_id)
);

CREATE INDEX idx_database_user_grants_database ON database_user_grants(database_id);
