-- Per-domain, per-directory directory-listing (autoindex) overrides on top
-- of domains.directory_index_mode. 1:many, mirrors domain_ip_rules. Each
-- rule turns the listing on or off for a path prefix; the agent renders it
-- as a plain-prefix nginx location.

CREATE TABLE domain_directory_index_rules (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id  UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id   UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    path        TEXT NOT NULL CHECK (octet_length(path) BETWEEN 1 AND 512),
    mode        TEXT NOT NULL CHECK (mode IN ('enabled', 'disabled')),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(domain_id, path)
);

CREATE INDEX idx_domain_dir_index_rules_account ON domain_directory_index_rules(account_id);
CREATE INDEX idx_domain_dir_index_rules_domain ON domain_directory_index_rules(domain_id);
