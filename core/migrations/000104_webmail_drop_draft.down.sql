-- Recreate webmail_draft from the original migration so a 7-A1
-- rollback restores the legacy table fidelity. Schema mirrors
-- 000077_webmail_draft.up.sql; the soft-delete trigger extension (if any) lives in
-- 000080 and is unaffected by this rollback. CREATE TABLE uses
-- IF NOT EXISTS so a partial rollback that already restored the
-- table is a no-op.

CREATE TABLE IF NOT EXISTS webmail_draft (
  id                UUID PRIMARY KEY,
  email_account_id  UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  owner_email       TEXT NOT NULL,
  identity_id       UUID,
  in_reply_to       TEXT,
  thread_refs       TEXT,
  to_addrs          TEXT[] NOT NULL DEFAULT '{}',
  cc_addrs          TEXT[] NOT NULL DEFAULT '{}',
  bcc_addrs         TEXT[] NOT NULL DEFAULT '{}',
  subject           TEXT NOT NULL DEFAULT '',
  body_html         TEXT NOT NULL DEFAULT '',
  body_text         TEXT NOT NULL DEFAULT '',
  attachments       JSONB NOT NULL DEFAULT '[]',
  imap_uid          BIGINT,
  imap_uidvalidity  BIGINT,
  content_version   BIGINT NOT NULL DEFAULT 1,
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- Composite FK enforces that any referenced identity belongs to the same
  -- mailbox; ON DELETE SET NULL clears the link if the identity is removed.
  -- ON DELETE SET NULL (identity_id) is PG15+ syntax that nulls only the
  -- identity column on parent delete, preserving the NOT NULL email_account_id.
  CONSTRAINT webmail_draft_identity_account_fk
    FOREIGN KEY (identity_id, email_account_id)
    REFERENCES webmail_identity (id, email_account_id)
    ON DELETE SET NULL (identity_id),
  CONSTRAINT webmail_draft_id_account_uk UNIQUE (id, email_account_id)
);

CREATE INDEX IF NOT EXISTS webmail_draft_account_idx
  ON webmail_draft (email_account_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS webmail_draft_identity_idx
  ON webmail_draft (identity_id) WHERE identity_id IS NOT NULL;

CREATE OR REPLACE FUNCTION webmail_email_account_soft_delete_cleanup()
RETURNS TRIGGER AS $$
BEGIN
  IF NEW.status = 'deleted' AND (OLD.status IS DISTINCT FROM 'deleted') THEN
    DELETE FROM webmail_session           WHERE email_account_id = NEW.id;
    DELETE FROM webmail_draft             WHERE email_account_id = NEW.id;
    DELETE FROM webmail_identity          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_pref              WHERE email_account_id = NEW.id;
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
