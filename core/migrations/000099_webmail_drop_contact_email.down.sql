-- Recreate webmail_contact_email from the original migration so a 7-A1
-- rollback restores the legacy table fidelity. Schema mirrors
-- 000087_webmail_contact.up.sql; the soft-delete trigger extension (if any) lives in
-- 000080 and is unaffected by this rollback. CREATE TABLE uses
-- IF NOT EXISTS so a partial rollback that already restored the
-- table is a no-op.

CREATE TABLE IF NOT EXISTS webmail_contact_email (
  contact_id        UUID NOT NULL,
  addressbook_id    UUID NOT NULL,
  email_account_id  UUID NOT NULL,
  -- Position lets the service rebuild the wire-order EMAIL rows on
  -- export without depending on hash iteration order.
  ordinal           INTEGER NOT NULL,
  email             TEXT NOT NULL,
  type_label        TEXT NOT NULL DEFAULT '',
  is_preferred      BOOLEAN NOT NULL DEFAULT false,
  PRIMARY KEY (contact_id, ordinal),
  CONSTRAINT webmail_contact_email_contact_match
    FOREIGN KEY (contact_id, addressbook_id, email_account_id)
    REFERENCES webmail_contact (id, addressbook_id, email_account_id)
    ON DELETE CASCADE,
  CONSTRAINT webmail_contact_email_nonempty
    CHECK (octet_length(email) BETWEEN 3 AND 320),
  CONSTRAINT webmail_contact_email_ordinal_nonnegative
    CHECK (ordinal >= 0)
);

CREATE INDEX IF NOT EXISTS webmail_contact_email_account_email_idx
  ON webmail_contact_email USING gin (lower(email) gin_trgm_ops);
