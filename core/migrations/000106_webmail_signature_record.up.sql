-- Phase 7 Stage 7-C0. Per-message S/MIME signature audit. The
-- inbound verifier writes one row per signed message body it sees,
-- keyed by (mailbox, uidvalidity, uid, signature_sha256) so the SPA
-- can render the trust badge without re-parsing the body each time.
-- `status` is a fixed allowlist; raw verifier errors are mapped to
-- the allowlist before insert so a deserialised signature cannot
-- inject ad-hoc strings into the panel UI.

CREATE TABLE webmail_signature_record (
    id                         UUID        PRIMARY KEY,
    email_account_id           UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
    mailbox                    TEXT        NOT NULL,
    uidvalidity                BIGINT      NOT NULL,
    uid                        BIGINT      NOT NULL,
    rfc5322_message_id         TEXT,
    signer_email               TEXT,
    signer_subject             TEXT,
    issuer                     TEXT,
    signer_fingerprint_sha256  BYTEA,
    signature_sha256           BYTEA       NOT NULL,
    status                     TEXT        NOT NULL,
    reason_code                TEXT        NOT NULL,
    verified_at                TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT webmail_signature_record_status_allowed
        CHECK (status IN (
            'valid',
            'invalid',
            'unknown_issuer',
            'expired',
            'revoked',
            'unsupported'
        )),
    CONSTRAINT webmail_signature_record_signature_shape
        CHECK (octet_length(signature_sha256) = 32),
    CONSTRAINT webmail_signature_record_signer_fingerprint_shape
        CHECK (signer_fingerprint_sha256 IS NULL OR octet_length(signer_fingerprint_sha256) = 32)
);

CREATE UNIQUE INDEX webmail_signature_record_message_idx
    ON webmail_signature_record (email_account_id, mailbox, uidvalidity, uid, signature_sha256);

-- Extend the soft-delete trigger to sweep signature records too.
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
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
