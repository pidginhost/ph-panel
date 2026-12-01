ALTER TABLE dns_zones
    DROP CONSTRAINT IF EXISTS dns_zones_primary_confirmed_complete,
    DROP COLUMN IF EXISTS publication_next_attempt_at,
    DROP COLUMN IF EXISTS publication_attempts,
    DROP COLUMN IF EXISTS primary_confirmed_node_id,
    DROP COLUMN IF EXISTS primary_confirmed_revision,
    DROP COLUMN IF EXISTS primary_confirmed_at;
