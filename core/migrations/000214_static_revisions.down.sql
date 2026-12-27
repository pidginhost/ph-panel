-- The choices are the customers', so they are kept for the next upgrade. An
-- earlier panel does not use this table. It can exist already when a backup
-- was restored over it; the choices in use win.
CREATE TABLE IF NOT EXISTS static_revisions_saved (
    account_id uuid PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    enabled boolean NOT NULL,
    version bigint NOT NULL,
    changed_at timestamptz NOT NULL
);
INSERT INTO static_revisions_saved (account_id, enabled, version, changed_at)
SELECT account_id, enabled, version, changed_at FROM static_revisions
ON CONFLICT (account_id) DO UPDATE SET
    enabled = EXCLUDED.enabled, version = EXCLUDED.version, changed_at = EXCLUDED.changed_at;
DROP TABLE static_revisions;
