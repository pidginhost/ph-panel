DROP INDEX IF EXISTS idx_domains_ownership_unverified;
ALTER TABLE domains
    DROP CONSTRAINT IF EXISTS domains_ownership_verified_pair,
    DROP COLUMN IF EXISTS ownership_token,
    DROP COLUMN IF EXISTS ownership_verified_via,
    DROP COLUMN IF EXISTS ownership_verified_at;
