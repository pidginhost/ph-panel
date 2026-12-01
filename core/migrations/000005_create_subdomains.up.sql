CREATE TABLE subdomains (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    domain_id      UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    account_id     UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    prefix         VARCHAR(100) NOT NULL,
    document_root  VARCHAR(500),
    status         domain_status NOT NULL DEFAULT 'active',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(domain_id, prefix)
);

CREATE INDEX idx_subdomains_domain ON subdomains(domain_id);
CREATE INDEX idx_subdomains_account ON subdomains(account_id);
