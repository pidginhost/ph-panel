-- publication_primary_down marks a zone whose last publication attempt
-- failed because its primary's agent did not answer (stopped or
-- restarting). Such a zone backs off like any failure, but the wake that
-- reports the primary's return also makes it due, as it does for the
-- zones parked waiting for their primary.
ALTER TABLE dns_zones
    ADD COLUMN publication_primary_down BOOLEAN NOT NULL DEFAULT false;
