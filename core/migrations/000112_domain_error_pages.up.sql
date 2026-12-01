CREATE TABLE domain_error_pages (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id   UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id    UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    status_code  INT NOT NULL CHECK (status_code IN (403, 404, 500)),
    content_html TEXT NOT NULL CHECK (octet_length(content_html) BETWEEN 1 AND 65536),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(domain_id, status_code)
);

CREATE INDEX idx_domain_error_pages_account ON domain_error_pages(account_id);
CREATE INDEX idx_domain_error_pages_domain ON domain_error_pages(domain_id);
