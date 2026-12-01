-- Publication state of each zone on its primary node. A zone is copied to
-- other nameservers only once its primary was seen serving it. The
-- confirmed columns record the latest verified push (serial and node) and
-- are never cleared, so a failed later update keeps the zone published.
-- Existing zones start unconfirmed: phase 1 serving some zones is no proof
-- for every row. The attempt columns pace the reconciler's retries.
ALTER TABLE dns_zones
    ADD COLUMN primary_confirmed_at        TIMESTAMPTZ,
    ADD COLUMN primary_confirmed_revision  BIGINT,
    ADD COLUMN primary_confirmed_node_id   UUID,
    ADD COLUMN publication_attempts        INT NOT NULL DEFAULT 0 CHECK (publication_attempts >= 0),
    ADD COLUMN publication_next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ADD CONSTRAINT dns_zones_primary_confirmed_complete CHECK (
        (primary_confirmed_at IS NULL) = (primary_confirmed_revision IS NULL)
        AND (primary_confirmed_at IS NULL) = (primary_confirmed_node_id IS NULL));
