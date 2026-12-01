-- databases is the panel's first-class record of every database the
-- agent is asked to provision. One row per (account_id, name); the
-- UNIQUE constraint mirrors the identity key the agent's ChangeRequest
-- carries on the wire. Orphan reconciliation can now diff what the
-- panel authorised against what the agent actually has, which was
-- previously impossible because app_connections stores generic
-- connection blobs and has no clean "this is a database" row.
CREATE TABLE databases (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    name       VARCHAR(64) NOT NULL,
    -- "mariadb" / "postgresql" / "mysql" — matches the values the
    -- agent's MultiEngine DB provisioner accepts verbatim so no
    -- translation layer is needed at the push boundary.
    engine     VARCHAR(32) NOT NULL,
    -- The database-scoped user the agent creates alongside the
    -- schema. Stored so the panel can surface it in the UI and in
    -- orphan-adopt flows; the password is transient (panel hands it
    -- to the agent on CREATE and discards it — the agent persists
    -- only what its own secret store accepts).
    username   VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, name)
);

CREATE INDEX idx_databases_account ON databases(account_id);
