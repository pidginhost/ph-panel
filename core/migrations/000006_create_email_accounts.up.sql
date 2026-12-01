CREATE TYPE email_status AS ENUM ('active', 'suspended', 'deleted');

CREATE TABLE email_accounts (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id     UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id      UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    local_part     VARCHAR(255) NOT NULL,
    password_hash  VARCHAR(255) NOT NULL,
    quota_mb       INT NOT NULL DEFAULT 250,
    used_mb        INT NOT NULL DEFAULT 0,
    status         email_status NOT NULL DEFAULT 'active',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(domain_id, local_part)
);

CREATE INDEX idx_email_accounts_account ON email_accounts(account_id);
CREATE INDEX idx_email_accounts_domain ON email_accounts(domain_id);
