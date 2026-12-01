DROP INDEX IF EXISTS idx_databases_domain;
ALTER TABLE databases DROP COLUMN IF EXISTS domain_id;
