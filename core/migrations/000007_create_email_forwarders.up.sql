CREATE TABLE email_forwarders (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id     UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id      UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    source         VARCHAR(255) NOT NULL,
    destination    VARCHAR(255) NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(domain_id, source, destination)
);

CREATE INDEX idx_email_forwarders_account ON email_forwarders(account_id);
CREATE INDEX idx_email_forwarders_domain ON email_forwarders(domain_id);
