-- Recreate webmail_addressbook from the original migration so a 7-A1
-- rollback restores the legacy table fidelity. Schema mirrors
-- 000086_webmail_addressbook.up.sql; the soft-delete trigger extension (if any) lives in
-- 000080 and is unaffected by this rollback. CREATE TABLE uses
-- IF NOT EXISTS so a partial rollback that already restored the
-- table is a no-op.

CREATE TABLE IF NOT EXISTS webmail_addressbook (
  id                UUID PRIMARY KEY,
  email_account_id  UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  slug              TEXT NOT NULL,
  name              TEXT NOT NULL,
  description       TEXT NOT NULL DEFAULT '',
  is_default        BOOLEAN NOT NULL DEFAULT false,
  ctag              UUID NOT NULL DEFAULT gen_random_uuid(),
  sync_token        BIGINT NOT NULL DEFAULT 1,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- Composite uniqueness lets webmail_contact reference both the
  -- address book id and the tenant scope through one FK; without
  -- this row that FK becomes unenforceable.
  CONSTRAINT webmail_addressbook_id_account_unique
    UNIQUE (id, email_account_id),
  CONSTRAINT webmail_addressbook_slug_shape
    CHECK (slug ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
  CONSTRAINT webmail_addressbook_name_nonempty
    CHECK (octet_length(name) BETWEEN 1 AND 255)
);

CREATE UNIQUE INDEX IF NOT EXISTS webmail_addressbook_account_slug_idx
  ON webmail_addressbook (email_account_id, slug);
CREATE UNIQUE INDEX IF NOT EXISTS webmail_addressbook_account_name_idx
  ON webmail_addressbook (email_account_id, lower(name));
CREATE UNIQUE INDEX IF NOT EXISTS webmail_addressbook_account_default_idx
  ON webmail_addressbook (email_account_id)
  WHERE is_default;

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
    DELETE FROM webmail_addressbook       WHERE email_account_id = NEW.id;
    DELETE FROM webmail_recipient_history WHERE email_account_id = NEW.id;
    DELETE FROM webmail_contact_index     WHERE account_id = NEW.id;
    DELETE FROM webmail_recipient_index   WHERE account_id = NEW.id;
    DELETE FROM webmail_index_seq         WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index       WHERE account_id = NEW.id;
    DELETE FROM webmail_migration_ledger WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
