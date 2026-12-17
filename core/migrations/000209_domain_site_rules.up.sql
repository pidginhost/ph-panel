-- A domain's own rules: response headers, denied paths, PHP front
-- controllers, and the asset_cache and canonical_name settings (one row
-- each at most).
CREATE TABLE domain_site_rules (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id  UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    kind       VARCHAR(20) NOT NULL CHECK (kind IN ('header', 'deny', 'front_controller', 'asset_cache', 'canonical_name')),
    path       VARCHAR(1024) NOT NULL DEFAULT '',
    name       VARCHAR(100) NOT NULL DEFAULT '',
    value      VARCHAR(2000) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (kind <> 'canonical_name' OR value IN ('www', 'apex'))
);

CREATE UNIQUE INDEX idx_domain_site_rules_unique ON domain_site_rules (domain_id, kind, path, lower(name));
CREATE INDEX idx_domain_site_rules_account ON domain_site_rules (account_id);
