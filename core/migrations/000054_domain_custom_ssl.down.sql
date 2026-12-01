ALTER TABLE domains
    DROP CONSTRAINT IF EXISTS domains_ssl_mode_check,
    DROP COLUMN IF EXISTS ssl_mode,
    DROP COLUMN IF EXISTS custom_cert_encrypted,
    DROP COLUMN IF EXISTS custom_key_encrypted;
