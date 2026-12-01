CREATE TABLE domain_redirects (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id    UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id     UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    source_path   VARCHAR(512) NOT NULL,
    target_url    TEXT NOT NULL,
    status_code   INT NOT NULL DEFAULT 301 CHECK (status_code IN (301, 302, 307, 308)),
    preserve_path BOOLEAN NOT NULL DEFAULT FALSE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(domain_id, source_path)
);

CREATE INDEX idx_domain_redirects_account ON domain_redirects(account_id);
CREATE INDEX idx_domain_redirects_domain ON domain_redirects(domain_id);
