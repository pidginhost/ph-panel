-- TOTP secrets are sealed with ENCRYPTION_KEY like every other panel secret.
-- SQL has no access to the key, so this migration only adds the sealed
-- column. The panel moves any plaintext secret still in totp_secret into it
-- at startup and clears the plaintext; until then logins read either column.
ALTER TABLE users ADD COLUMN totp_secret_enc BYTEA;
