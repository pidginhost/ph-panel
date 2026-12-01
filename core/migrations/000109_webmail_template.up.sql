-- Phase 7 Stage 7-E0. Per-mailbox compose template store. Each row
-- carries the template's subject, text body, optional HTML body, and
-- a JSONB list of attachment SHA-256 hashes. Templates are panel-
-- local: the agent does not host them. `source_template_id` is
-- added to webmail_draft_index in the same migration so a draft that
-- originated from a template carries the audit pointer through the
-- snapshot rebuild even after the template row is deleted.

CREATE OR REPLACE FUNCTION webmail_template_valid_attachment_hashes(hashes JSONB)
RETURNS BOOLEAN
LANGUAGE sql
IMMUTABLE
STRICT
AS $$
  SELECT CASE
    WHEN jsonb_typeof(hashes) <> 'array' THEN false
    WHEN jsonb_array_length(hashes) > 32 THEN false
    ELSE NOT EXISTS (
      SELECT 1
      FROM jsonb_array_elements_text(hashes) AS elem(hash)
      WHERE elem.hash IS NULL OR elem.hash !~ '^[0-9a-f]{64}$'
    )
  END
$$;

CREATE TABLE webmail_template (
    id                  UUID        PRIMARY KEY,
    email_account_id    UUID        NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
    name                TEXT        NOT NULL,
    subject             TEXT        NOT NULL,
    body_text           TEXT        NOT NULL,
    body_html           TEXT,
    attachment_hashes   JSONB       NOT NULL DEFAULT '[]'::jsonb,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT webmail_template_name_shape
        CHECK (octet_length(name) BETWEEN 1 AND 128),
    CONSTRAINT webmail_template_subject_size
        CHECK (octet_length(subject) <= 998),
    CONSTRAINT webmail_template_body_text_size
        CHECK (octet_length(body_text) <= 1048576),
    CONSTRAINT webmail_template_body_html_size
        CHECK (body_html IS NULL OR octet_length(body_html) <= 1048576),
    CONSTRAINT webmail_template_attachments_shape
        CHECK (webmail_template_valid_attachment_hashes(attachment_hashes))
);

CREATE INDEX webmail_template_account_name_idx
    ON webmail_template (email_account_id, lower(name));

-- Track which template a draft was forked from so audit + analytics
-- survive snapshot rebuilds. No FK because the audit pointer must
-- outlive the source template.
ALTER TABLE webmail_draft_index
    ADD COLUMN source_template_id UUID;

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
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
