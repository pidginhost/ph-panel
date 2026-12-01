CREATE TABLE dns_records (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    zone_id    UUID NOT NULL REFERENCES dns_zones(id) ON DELETE CASCADE,
    type       VARCHAR(10) NOT NULL,
    name       VARCHAR(255) NOT NULL,
    content    TEXT NOT NULL,
    ttl        INT NOT NULL DEFAULT 3600,
    priority   INT NOT NULL DEFAULT 0,
    comment    TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_dns_records_zone ON dns_records(zone_id);
CREATE INDEX idx_dns_records_type ON dns_records(zone_id, type);
