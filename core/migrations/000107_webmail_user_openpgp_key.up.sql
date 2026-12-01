-- Phase 7 Stage 7-D0. Per-mailbox OpenPGP private-key bundle. The
-- browser wraps the private key with Argon2id-derived AES-256-GCM
-- before upload; the panel persists only the resulting ciphertext +
-- nonce + KDF parameters and the cleartext public key. The
-- kdf_params object is limited to the browser Argon2id parameters
-- needed to derive the wrapping key again. The pubkey_armored column
-- is the OpenPGP ASCII-armored public key block; key_id and
-- fingerprint_hex are extracted from it for search + dedup.
-- `revoked_at` marks the row as no-longer-usable while preserving
-- audit history; the SPA filters revoked rows from the active-key
-- list.

CREATE TABLE webmail_user_openpgp_key (
    id                  UUID        PRIMARY KEY,
    email_account_id    UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
    key_id              TEXT        NOT NULL,
    fingerprint_hex     TEXT        NOT NULL,
    pubkey_armored      TEXT        NOT NULL,
    privkey_ciphertext  BYTEA       NOT NULL,
    privkey_nonce       BYTEA       NOT NULL,
    kdf_name            TEXT        NOT NULL,
    kdf_params          JSONB       NOT NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at          TIMESTAMPTZ,
    CONSTRAINT webmail_user_openpgp_key_kdf_allowed
        CHECK (kdf_name = 'argon2id'),
    CONSTRAINT webmail_user_openpgp_key_fingerprint_shape
        CHECK (fingerprint_hex ~ '^[0-9a-f]{40,64}$'),
    CONSTRAINT webmail_user_openpgp_key_keyid_shape
        CHECK (key_id ~ '^[0-9A-Fa-f]{8,16}$'),
    CONSTRAINT webmail_user_openpgp_key_nonce_shape
        CHECK (octet_length(privkey_nonce) = 12),
    CONSTRAINT webmail_user_openpgp_key_pubkey_size
        CHECK (octet_length(pubkey_armored) BETWEEN 64 AND 65536),
    CONSTRAINT webmail_user_openpgp_key_ciphertext_size
        CHECK (octet_length(privkey_ciphertext) BETWEEN 64 AND 524288),
    CONSTRAINT webmail_user_openpgp_key_kdf_shape
        CHECK (
            CASE
                WHEN jsonb_typeof(kdf_params) = 'object'
                    AND (kdf_params ? 'salt_b64url')
                    AND (kdf_params ? 'memory_kib')
                    AND (kdf_params ? 'iterations')
                    AND (kdf_params ? 'parallelism')
                    AND (kdf_params ? 'version')
                    AND (kdf_params - 'salt_b64url' - 'memory_kib' - 'iterations' - 'parallelism' - 'version') = '{}'::jsonb
                    AND jsonb_typeof(kdf_params -> 'salt_b64url') = 'string'
                    AND jsonb_typeof(kdf_params -> 'memory_kib') = 'number'
                    AND jsonb_typeof(kdf_params -> 'iterations') = 'number'
                    AND jsonb_typeof(kdf_params -> 'parallelism') = 'number'
                    AND jsonb_typeof(kdf_params -> 'version') = 'number'
                    AND (kdf_params ->> 'salt_b64url') ~ '^[A-Za-z0-9_-]{22,256}={0,2}$'
                    AND octet_length(kdf_params ->> 'salt_b64url') BETWEEN 22 AND 258
                    AND (kdf_params ->> 'memory_kib') ~ '^[0-9]{1,7}$'
                    AND (kdf_params ->> 'iterations') ~ '^[0-9]{1,2}$'
                    AND (kdf_params ->> 'parallelism') ~ '^[0-9]$'
                    AND (kdf_params ->> 'version') ~ '^[0-9]{1,2}$'
                THEN
                    (kdf_params ->> 'memory_kib')::int BETWEEN 65536 AND 1048576
                    AND (kdf_params ->> 'iterations')::int BETWEEN 3 AND 16
                    AND (kdf_params ->> 'parallelism')::int BETWEEN 1 AND 8
                    AND (kdf_params ->> 'version')::int = 19
                ELSE false
            END
        )
);

CREATE UNIQUE INDEX webmail_user_openpgp_key_account_fingerprint_idx
    ON webmail_user_openpgp_key (email_account_id, fingerprint_hex);

-- Soft-delete trigger now also sweeps OpenPGP keys.
CREATE OR REPLACE FUNCTION webmail_email_account_soft_delete_cleanup()
RETURNS TRIGGER AS $$
BEGIN
  IF NEW.status = 'deleted' AND (OLD.status IS DISTINCT FROM 'deleted') THEN
    DELETE FROM webmail_session            WHERE email_account_id = NEW.id;
    DELETE FROM webmail_identity           WHERE email_account_id = NEW.id;
    DELETE FROM webmail_pref               WHERE email_account_id = NEW.id;
    DELETE FROM webmail_push_subscription  WHERE email_account_id = NEW.id;
    DELETE FROM webmail_contact_index      WHERE account_id = NEW.id;
    DELETE FROM webmail_recipient_index    WHERE account_id = NEW.id;
    DELETE FROM webmail_index_seq          WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index        WHERE account_id = NEW.id;
    DELETE FROM webmail_migration_ledger   WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_smime_cert    WHERE email_account_id = NEW.id;
    DELETE FROM webmail_signature_record   WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_openpgp_key   WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
