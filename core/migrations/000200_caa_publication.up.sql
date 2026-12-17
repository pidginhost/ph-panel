-- NULL means the zone has never been reconciled. A push stays pending
-- until the agent acknowledges it, independently of the local records.
ALTER TABLE dns_zones
    ADD COLUMN caa_applied jsonb,
    ADD COLUMN caa_push_pending uuid,
    ADD COLUMN caa_omitted text[] NOT NULL DEFAULT '{}';
