DROP TABLE IF EXISTS static_deploys;
DROP SEQUENCE IF EXISTS static_deploys_finish_seq;
DROP TABLE IF EXISTS static_site_removals;
DROP TABLE IF EXISTS static_activations;
DROP TABLE IF EXISTS static_sites;
ALTER TABLE accounts DROP COLUMN IF EXISTS had_static_site;
DROP INDEX IF EXISTS idx_domains_alias_target;
ALTER TABLE domains
    DROP CONSTRAINT IF EXISTS domains_alias_target_parked,
    DROP COLUMN IF EXISTS alias_target_domain_id;
