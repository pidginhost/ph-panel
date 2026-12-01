-- Custom SSL cert upload (GL #30). cert/key sealed AES-256-GCM at rest.
ALTER TABLE domains
    ADD COLUMN ssl_mode VARCHAR(16) NOT NULL DEFAULT 'acme',
    ADD COLUMN custom_cert_encrypted BYTEA,
    ADD COLUMN custom_key_encrypted BYTEA,
    ADD CONSTRAINT domains_ssl_mode_check
        CHECK (ssl_mode IN ('acme', 'custom'));
