DROP INDEX IF EXISTS idx_domains_ssl_expires_at;
ALTER TABLE domains
    DROP COLUMN IF EXISTS ssl_issuer,
    DROP COLUMN IF EXISTS ssl_fingerprint;
