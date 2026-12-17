ALTER TABLE dns_zones
    DROP COLUMN caa_omitted,
    DROP COLUMN caa_push_pending,
    DROP COLUMN caa_applied;
