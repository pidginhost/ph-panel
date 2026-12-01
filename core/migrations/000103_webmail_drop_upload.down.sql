-- Recreate webmail_upload from the original migration so a 7-A1
-- rollback restores the legacy table fidelity. Schema mirrors
-- 000079_webmail_upload.up.sql; the soft-delete trigger extension (if any) lives in
-- 000080 and is unaffected by this rollback. CREATE TABLE uses
-- IF NOT EXISTS so a partial rollback that already restored the
-- table is a no-op.

CREATE TABLE IF NOT EXISTS webmail_upload (
  id                UUID PRIMARY KEY,
  email_account_id  UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  owner_email       TEXT NOT NULL,
  draft_id          UUID,
  filename          TEXT NOT NULL,
  mime              TEXT NOT NULL,
  size              BIGINT NOT NULL,
  storage_path      TEXT NOT NULL,
  sha256            BYTEA NOT NULL,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- Composite FK enforces uploads only reference drafts in the same mailbox.
  CONSTRAINT webmail_upload_draft_account_fk
    FOREIGN KEY (draft_id, email_account_id)
    REFERENCES webmail_draft (id, email_account_id)
    ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS webmail_upload_account_idx
  ON webmail_upload (email_account_id, created_at);
CREATE INDEX IF NOT EXISTS webmail_upload_draft_idx
  ON webmail_upload (draft_id) WHERE draft_id IS NOT NULL;

CREATE OR REPLACE FUNCTION webmail_email_account_soft_delete_cleanup()
RETURNS TRIGGER AS $$
BEGIN
  IF NEW.status = 'deleted' AND (OLD.status IS DISTINCT FROM 'deleted') THEN
    DELETE FROM webmail_session           WHERE email_account_id = NEW.id;
    DELETE FROM webmail_draft             WHERE email_account_id = NEW.id;
    DELETE FROM webmail_identity          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_pref              WHERE email_account_id = NEW.id;
    DELETE FROM webmail_upload            WHERE email_account_id = NEW.id;
    DELETE FROM webmail_push_subscription WHERE email_account_id = NEW.id;
    DELETE FROM webmail_contact_index     WHERE account_id = NEW.id;
    DELETE FROM webmail_recipient_index   WHERE account_id = NEW.id;
    DELETE FROM webmail_index_seq         WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index       WHERE account_id = NEW.id;
    DELETE FROM webmail_migration_ledger WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
