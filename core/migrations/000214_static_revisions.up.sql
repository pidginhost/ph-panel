-- Whether an account keeps earlier versions of its static sites. An account
-- without a row has no choice yet. version grows with each change; the node
-- has applied the choice once confirmed_version reaches it. claimed_by and
-- claimed_until name the worker that is asking the node, and until when.
CREATE TABLE static_revisions (
    account_id uuid PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    enabled boolean NOT NULL,
    version bigint NOT NULL DEFAULT 1,
    confirmed_version bigint NOT NULL DEFAULT 0,
    attempts int NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT NOW(),
    changed_at timestamptz NOT NULL DEFAULT NOW(),
    claimed_by uuid,
    claimed_until timestamptz,
    CHECK (confirmed_version <= version),
    CHECK ((claimed_by IS NULL) = (claimed_until IS NULL))
);
CREATE INDEX static_revisions_due ON static_revisions (next_attempt_at) WHERE confirmed_version < version;

-- Going back to an earlier panel saved the choices. The nodes have to confirm
-- them again, as they may have changed under that panel.
DO $$
BEGIN
    IF to_regclass('static_revisions_saved') IS NOT NULL THEN
        INSERT INTO static_revisions (account_id, enabled, version, changed_at)
        SELECT account_id, enabled, version, changed_at FROM static_revisions_saved;
        DROP TABLE static_revisions_saved;
    END IF;
END $$;
