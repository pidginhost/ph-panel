-- Database and database-user names are an authority claim on a shared
-- server: the agent provisions them as the MariaDB/PostgreSQL superuser, so a
-- second account that reuses a name gets GRANT ALL on the first account's
-- database, or resets its user's password. UNIQUE(account_id, name) on
-- databases and UNIQUE(account_id, engine, username) on database_users only
-- stop an account colliding with itself.
--
-- A claim row gives one account a name, globally and case-insensitively
-- (MariaDB with lower_case_table_names=1 folds case). Database names and user
-- names are separate namespaces on both engines, hence the kind column. A user
-- name claim covers both a database's owner (databases.username) and a
-- standalone database user, so one account can reuse its own user across
-- databases while no other account can take it.
--
-- Claims are not released when the database or user row is deleted: the
-- agent's DROP may not have run yet, and a name must never pass to another
-- account while the old object can still exist on the node. Deleting the
-- account releases its claims.
CREATE TABLE database_identifier_claims (
    kind       VARCHAR(16) NOT NULL CHECK (kind IN ('database', 'user')),
    name       VARCHAR(64) NOT NULL CHECK (name = lower(name)),
    account_id UUID        NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (kind, name)
);

CREATE INDEX idx_database_identifier_claims_account ON database_identifier_claims(account_id);

-- Existing rows keep their names. Where accounts already share a name, the
-- oldest row's account holds the claim; the others keep their rows but cannot
-- create new objects under that name.
INSERT INTO database_identifier_claims (kind, name, account_id, created_at)
SELECT DISTINCT ON (lower(name)) 'database', lower(name), account_id, created_at
  FROM databases
 ORDER BY lower(name), created_at, id
ON CONFLICT DO NOTHING;

INSERT INTO database_identifier_claims (kind, name, account_id, created_at)
SELECT DISTINCT ON (lower(username)) 'user', lower(username), account_id, created_at
  FROM (
        SELECT username, account_id, created_at, id FROM databases WHERE username <> ''
        UNION ALL
        SELECT username, account_id, created_at, id FROM database_users WHERE username <> ''
       ) AS owners
 ORDER BY lower(username), created_at, id
ON CONFLICT DO NOTHING;
