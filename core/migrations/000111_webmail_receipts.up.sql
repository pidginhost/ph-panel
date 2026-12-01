-- Phase 7 Stage 7-E0. MDN return-receipt audit + matching tables.
-- webmail_receipt_request stores the expectation created when a user
-- sends a message with "Request a read receipt" enabled.
-- webmail_message_receipt stores every MDN the inbound parser
-- accepts, matched or not. The matcher writes matched=true when the
-- MDN's Original-Message-Id maps to a receipt_request row in the
-- same mailbox; unmatched rows persist for the UI's spoof-detection
-- list.

CREATE TABLE webmail_receipt_request (
    id                       UUID        PRIMARY KEY,
    email_account_id         UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
    identity_id              UUID,
    originating_message_id   TEXT        NOT NULL,
    requested_to             JSONB       NOT NULL DEFAULT '[]'::jsonb,
    sent_at                  TIMESTAMPTZ NOT NULL,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT webmail_receipt_request_identity_fk
        FOREIGN KEY (identity_id, email_account_id)
        REFERENCES webmail_identity (id, email_account_id)
        ON DELETE SET NULL (identity_id),
    CONSTRAINT webmail_receipt_request_originating_size
        CHECK (octet_length(originating_message_id) BETWEEN 3 AND 998),
    CONSTRAINT webmail_receipt_request_requested_to_shape
        CHECK (jsonb_typeof(requested_to) = 'array')
);

CREATE UNIQUE INDEX webmail_receipt_request_origmsg_idx
    ON webmail_receipt_request (email_account_id, originating_message_id);

CREATE TABLE webmail_message_receipt (
    id                      UUID        PRIMARY KEY,
    email_account_id        UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
    originating_message_id  TEXT        NOT NULL,
    reporting_message_id    TEXT,
    reporting_from          TEXT        NOT NULL,
    final_recipient         TEXT,
    receipt_status          TEXT        NOT NULL,
    matched                 BOOLEAN     NOT NULL DEFAULT false,
    received_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT webmail_message_receipt_status_allowed
        CHECK (receipt_status IN (
            'displayed',
            'deleted',
            'dispatched',
            'processed',
            'failed',
            'denied',
            'unknown'
        ))
);

CREATE UNIQUE INDEX webmail_message_receipt_reporting_idx
    ON webmail_message_receipt (email_account_id, reporting_message_id)
    WHERE reporting_message_id IS NOT NULL;

CREATE INDEX webmail_message_receipt_originating_idx
    ON webmail_message_receipt (email_account_id, originating_message_id);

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
    DELETE FROM webmail_index_seq               WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index              WHERE account_id = NEW.id;
    DELETE FROM webmail_migration_ledger         WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_smime_cert          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_signature_record         WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_openpgp_key         WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_openpgp_pubkey_ring WHERE email_account_id = NEW.id;
    DELETE FROM webmail_template                 WHERE email_account_id = NEW.id;
    DELETE FROM webmail_scheduled_send           WHERE email_account_id = NEW.id;
    DELETE FROM webmail_receipt_request          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_message_receipt          WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
