-- Zones a nameserver apply job left out of verification because no node
-- with DNS serves them: their account is on a node without DNS or on none.
ALTER TABLE dns_ns_apply_jobs ADD COLUMN not_served integer NOT NULL DEFAULT 0;
