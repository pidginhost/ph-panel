CREATE TYPE domain_type AS ENUM ('main', 'addon', 'parked', 'subdomain');
CREATE TYPE domain_status AS ENUM ('active', 'suspended', 'pending_dns', 'deleted');

CREATE TABLE domains (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id     UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    name           VARCHAR(255) NOT NULL UNIQUE,
    type           domain_type NOT NULL DEFAULT 'addon',
    document_root  VARCHAR(500),
    status         domain_status NOT NULL DEFAULT 'active',
    ssl_enabled    BOOLEAN NOT NULL DEFAULT FALSE,
    ssl_expires_at TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_domains_account ON domains(account_id);
