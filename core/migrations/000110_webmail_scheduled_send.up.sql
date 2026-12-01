-- Phase 7 Stage 7-E0. Per-mailbox scheduled-send queue. mime_body
-- and rcpt_envelope ship as AES-256-GCM ciphertext so a stolen
-- snapshot of this table never exposes the queued message body.
-- crypto_options carries S/MIME / OpenPGP request flags so the
-- worker can revalidate signing certs at dispatch time. The unique
-- (email_account_id, idempotency_key) index lets the SPA's compose
-- form recover after a network glitch without scheduling the same
-- message twice.

CREATE TABLE webmail_scheduled_send (
    id                       UUID        PRIMARY KEY,
    email_account_id         UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
    identity_id              UUID,
    idempotency_key          TEXT        NOT NULL,
    mime_body_ciphertext     BYTEA       NOT NULL,
    rcpt_envelope_ciphertext BYTEA       NOT NULL,
    crypto_options           JSONB       NOT NULL DEFAULT '{}'::jsonb,
    send_after_at            TIMESTAMPTZ NOT NULL,
    status                   TEXT        NOT NULL,
    locked_at                TIMESTAMPTZ,
    dispatched_at            TIMESTAMPTZ,
    last_attempt_at          TIMESTAMPTZ,
    attempts                 INTEGER     NOT NULL DEFAULT 0,
    last_error_code          TEXT,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT webmail_scheduled_send_status_allowed
        CHECK (status IN ('scheduled', 'dispatching', 'dispatched', 'cancelled', 'delivery_error')),
    CONSTRAINT webmail_scheduled_send_attempts_nonneg
        CHECK (attempts >= 0),
    CONSTRAINT webmail_scheduled_send_idempotency_shape
        CHECK (octet_length(idempotency_key) BETWEEN 1 AND 128),
    CONSTRAINT webmail_scheduled_send_crypto_options_shape
        CHECK (jsonb_typeof(crypto_options) = 'object'),
    CONSTRAINT webmail_scheduled_send_identity_fk
        FOREIGN KEY (identity_id, email_account_id)
        REFERENCES webmail_identity (id, email_account_id)
        ON DELETE SET NULL (identity_id)
);

CREATE UNIQUE INDEX webmail_scheduled_send_idempotency_idx
    ON webmail_scheduled_send (email_account_id, idempotency_key);

CREATE INDEX webmail_scheduled_send_due_idx
    ON webmail_scheduled_send (send_after_at)
    WHERE status = 'scheduled';

CREATE OR REPLACE FUNCTION webmail_email_account_soft_delete_cleanup()
RETURNS TRIGGER AS $$
BEGIN
  IF NEW.status = 'deleted' AND (OLD.status IS DISTINCT FROM 'deleted') THEN
    DELETE FROM webmail_session                  WHERE email_account_id = NEW.id;
    DELETE FROM webmail_identity                 WHERE email_account_id = NEW.id;
    DELETE FROM webmail_pref                     WHERE email_account_id = NEW.id;
    DELETE FROM webmail_push_subscription        WHERE email_account_id = NEW.id;
    DELETE FROM webmail_contact_index            WHERE account_id = NEW.id;
    DELETE FROM webmail_recipient_index          WHERE account_id = NEW.id;
    DELETE FROM webmail_index_seq                WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index              WHERE account_id = NEW.id;
    DELETE FROM webmail_migration_ledger         WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_smime_cert          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_signature_record         WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_openpgp_key         WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_openpgp_pubkey_ring WHERE email_account_id = NEW.id;
    DELETE FROM webmail_template                 WHERE email_account_id = NEW.id;
    DELETE FROM webmail_scheduled_send           WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
