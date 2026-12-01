-- first_unknown_at is when a zone copy was first seen unknown in its
-- current run of unknown samples (its node or its primary unreadable, or
-- the zone not yet on its primary). It is NULL while the copy is judged.
ALTER TABLE dns_cluster_zone_health ADD COLUMN first_unknown_at TIMESTAMPTZ;
UPDATE dns_cluster_zone_health SET first_unknown_at = checked_at WHERE state = 'unknown';
