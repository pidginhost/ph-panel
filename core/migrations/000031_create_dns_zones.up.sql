CREATE TABLE dns_zones (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    domain_id    UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    status       VARCHAR(20) NOT NULL DEFAULT 'active',
    nameservers  TEXT[] NOT NULL DEFAULT '{}',
    admin_email  VARCHAR(255) NOT NULL DEFAULT 'admin.example.com.',
    serial       BIGINT NOT NULL DEFAULT 1,
    refresh      INT NOT NULL DEFAULT 3600,
    retry        INT NOT NULL DEFAULT 900,
    expire       INT NOT NULL DEFAULT 604800,
    minimum_ttl  INT NOT NULL DEFAULT 300,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(domain_id)
);
