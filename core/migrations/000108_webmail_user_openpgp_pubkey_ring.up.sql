-- Phase 7 Stage 7-D0. Per-mailbox recipient public-key trust ring.
-- Each row is a third-party recipient's OpenPGP public key that the
-- mailbox owner has imported + classified. `trust_state` is a fixed
-- allowlist; the SPA shows the matching trust badge on compose +
-- read. `revoked_at` lets the operator soft-delete a ring entry
-- without losing audit history.

CREATE TABLE webmail_user_openpgp_pubkey_ring (
    id                     UUID        PRIMARY KEY,
    email_account_id       UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
    recipient_email_lower  TEXT        NOT NULL,
    fingerprint_hex        TEXT        NOT NULL,
    key_id                 TEXT        NOT NULL,
    pubkey_armored         TEXT        NOT NULL,
    trust_state            TEXT        NOT NULL,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at             TIMESTAMPTZ,
    CONSTRAINT webmail_user_openpgp_pubkey_ring_trust_allowed
        CHECK (trust_state IN ('trusted', 'untrusted', 'revoked')),
    CONSTRAINT webmail_user_openpgp_pubkey_ring_email_shape
        CHECK (octet_length(recipient_email_lower) BETWEEN 3 AND 320),
    CONSTRAINT webmail_user_openpgp_pubkey_ring_email_lower_form
        CHECK (recipient_email_lower = lower(recipient_email_lower)),
    CONSTRAINT webmail_user_openpgp_pubkey_ring_fingerprint_shape
        CHECK (fingerprint_hex ~ '^[0-9a-f]{40,64}$'),
    CONSTRAINT webmail_user_openpgp_pubkey_ring_keyid_shape
        CHECK (key_id ~ '^[0-9A-Fa-f]{8,16}$'),
    CONSTRAINT webmail_user_openpgp_pubkey_ring_pubkey_size
        CHECK (octet_length(pubkey_armored) BETWEEN 64 AND 65536)
);

CREATE UNIQUE INDEX webmail_user_openpgp_pubkey_ring_account_recipient_fp_idx
    ON webmail_user_openpgp_pubkey_ring (email_account_id, recipient_email_lower, fingerprint_hex);

CREATE INDEX webmail_user_openpgp_pubkey_ring_recipient_idx
    ON webmail_user_openpgp_pubkey_ring (email_account_id, recipient_email_lower);

CREATE OR REPLACE FUNCTION webmail_email_account_soft_delete_cleanup()
RETURNS TRIGGER AS $$
BEGIN
  IF NEW.status = 'deleted' AND (OLD.status IS DISTINCT FROM 'deleted') THEN
    DELETE FROM webmail_session                 WHERE email_account_id = NEW.id;
    DELETE FROM webmail_identity                WHERE email_account_id = NEW.id;
    DELETE FROM webmail_pref                    WHERE email_account_id = NEW.id;
    DELETE FROM webmail_push_subscription       WHERE email_account_id = NEW.id;
    DELETE FROM webmail_contact_index           WHERE account_id = NEW.id;
    DELETE FROM webmail_recipient_index         WHERE account_id = NEW.id;
    DELETE FROM webmail_index_seq               WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index             WHERE account_id = NEW.id;
    DELETE FROM webmail_migration_ledger        WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_smime_cert         WHERE email_account_id = NEW.id;
    DELETE FROM webmail_signature_record        WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_openpgp_key        WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_openpgp_pubkey_ring WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
