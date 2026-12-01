-- The last parent delegation check per domain, cached against the fleet
-- nameserver settings revision it compared with. checked_at stays NULL
-- until the first check finishes; manual_checked_at is the last "Check now"
-- and backs its per-domain and per-account limits.
CREATE TABLE domain_delegation_checks (
    domain_id         uuid        PRIMARY KEY REFERENCES domains(id) ON DELETE CASCADE,
    settings_revision bigint      NOT NULL,
    status            text        NOT NULL
        CHECK (status IN ('pointed', 'partial', 'not_pointed', 'not_delegated', 'unknown')),
    observed_ns       text[]      NOT NULL DEFAULT '{}',
    sole_parent       boolean     NOT NULL DEFAULT false,
    error             text        NOT NULL DEFAULT '',
    checked_at        timestamptz,
    manual_checked_at timestamptz
);
