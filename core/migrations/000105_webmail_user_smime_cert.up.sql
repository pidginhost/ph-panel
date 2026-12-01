-- Phase 7 Stage 7-C0. Per-mailbox S/MIME certificate store. Each row
-- holds the AES-256-GCM ciphertext of a PKCS#12 bundle's private key
-- material; the panel never persists plaintext keys. `subject_dn`,
-- `issuer_dn`, validity window, and the SHA-256 fingerprint are
-- extracted from the certificate after the bundle parses
-- successfully. `revoked_at` is set by `Smime/cert/delete` and used
-- by the SPA to filter the active-cert list without losing the audit
-- history of revoked certs.

CREATE TABLE webmail_user_smime_cert (
    id                       UUID        PRIMARY KEY,
    email_account_id         UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
    identity_id              UUID,
    key_material_ciphertext  BYTEA       NOT NULL,
    subject_dn               TEXT        NOT NULL,
    issuer_dn                TEXT        NOT NULL,
    not_before               TIMESTAMPTZ NOT NULL,
    not_after                TIMESTAMPTZ NOT NULL,
    fingerprint_sha256       BYTEA       NOT NULL,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at               TIMESTAMPTZ,
    CONSTRAINT webmail_user_smime_cert_identity_fk
        FOREIGN KEY (identity_id, email_account_id)
        REFERENCES webmail_identity (id, email_account_id)
        ON DELETE SET NULL (identity_id),
    CONSTRAINT webmail_user_smime_cert_validity_window
        CHECK (not_after > not_before),
    CONSTRAINT webmail_user_smime_cert_fingerprint_shape
        CHECK (octet_length(fingerprint_sha256) = 32)
);

CREATE UNIQUE INDEX webmail_user_smime_cert_account_fingerprint_idx
    ON webmail_user_smime_cert (email_account_id, fingerprint_sha256);

-- Extend the existing webmail soft-delete cleanup trigger to remove
-- the per-mailbox S/MIME cert rows when an email account is soft-
-- deleted. Hard deletes cascade through the FK above.
CREATE OR REPLACE FUNCTION webmail_email_account_soft_delete_cleanup()
RETURNS TRIGGER AS $$
BEGIN
  IF NEW.status = 'deleted' AND (OLD.status IS DISTINCT FROM 'deleted') THEN
    DELETE FROM webmail_session           WHERE email_account_id = NEW.id;
    DELETE FROM webmail_identity          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_pref              WHERE email_account_id = NEW.id;
    DELETE FROM webmail_push_subscription WHERE email_account_id = NEW.id;
    DELETE FROM webmail_contact_index     WHERE account_id = NEW.id;
    DELETE FROM webmail_recipient_index   WHERE account_id = NEW.id;
    DELETE FROM webmail_index_seq         WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index       WHERE account_id = NEW.id;
    DELETE FROM webmail_migration_ledger  WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_smime_cert   WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
