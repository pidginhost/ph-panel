-- Per-domain nginx site controls: hotlink protection (1:1), IP access
-- rules (1:many), and a whole-site directory-listing (autoindex) mode.
-- Application-layer, tenant-scoped — distinct from CSM host-wide nftables.

CREATE TABLE domain_hotlink_protection (
    id                   UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id           UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id            UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    enabled              BOOLEAN NOT NULL DEFAULT TRUE,
    allowed_hosts        TEXT[] NOT NULL DEFAULT '{}',
    protected_extensions TEXT[] NOT NULL DEFAULT '{}',
    allow_empty_referer  BOOLEAN NOT NULL DEFAULT FALSE,
    redirect_url         TEXT NOT NULL DEFAULT '',
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(domain_id)
);

CREATE INDEX idx_domain_hotlink_account ON domain_hotlink_protection(account_id);

CREATE TABLE domain_ip_rules (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id  UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id   UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    cidr        TEXT NOT NULL CHECK (octet_length(cidr) BETWEEN 1 AND 64),
    action      TEXT NOT NULL CHECK (action IN ('allow', 'deny')),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(domain_id, cidr)
);

CREATE INDEX idx_domain_ip_rules_account ON domain_ip_rules(account_id);
CREATE INDEX idx_domain_ip_rules_domain ON domain_ip_rules(domain_id);

ALTER TABLE domains
    ADD COLUMN directory_index_mode TEXT NOT NULL DEFAULT 'default'
    CHECK (directory_index_mode IN ('default', 'enabled', 'disabled'));
