-- Recreate webmail_contact from the original migration so a 7-A1
-- rollback restores the legacy table fidelity. Schema mirrors
-- 000087_webmail_contact.up.sql; the soft-delete trigger extension (if any) lives in
-- 000080 and is unaffected by this rollback. CREATE TABLE uses
-- IF NOT EXISTS so a partial rollback that already restored the
-- table is a no-op.

CREATE TABLE IF NOT EXISTS webmail_contact (
  id                UUID PRIMARY KEY,
  addressbook_id    UUID NOT NULL,
  email_account_id  UUID NOT NULL,
  resource_name     TEXT NOT NULL,
  uid               TEXT NOT NULL,
  etag              UUID NOT NULL DEFAULT gen_random_uuid(),
  raw_vcard         BYTEA NOT NULL,
  content_length    INTEGER NOT NULL,
  formatted_name    TEXT NOT NULL DEFAULT '',
  family_name       TEXT NOT NULL DEFAULT '',
  given_name        TEXT NOT NULL DEFAULT '',
  organization      TEXT NOT NULL DEFAULT '',
  primary_email     TEXT NOT NULL DEFAULT '',
  is_group          BOOLEAN NOT NULL DEFAULT false,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT webmail_contact_id_addressbook_account_unique
    UNIQUE (id, addressbook_id, email_account_id),
  CONSTRAINT webmail_contact_addressbook_account_match
    FOREIGN KEY (addressbook_id, email_account_id)
    REFERENCES webmail_addressbook (id, email_account_id)
    ON DELETE CASCADE
    DEFERRABLE INITIALLY IMMEDIATE,
  CONSTRAINT webmail_contact_resource_name_shape
    CHECK (resource_name ~ '^[A-Za-z0-9._~-]{1,200}[.]vcf$'),
  CONSTRAINT webmail_contact_uid_nonempty
    CHECK (octet_length(uid) BETWEEN 1 AND 1024),
  CONSTRAINT webmail_contact_raw_size
    CHECK (octet_length(raw_vcard) <= 262144),
  CONSTRAINT webmail_contact_content_length_match
    CHECK (content_length = octet_length(raw_vcard))
);

CREATE UNIQUE INDEX IF NOT EXISTS webmail_contact_addressbook_uid_idx
  ON webmail_contact (addressbook_id, uid);
CREATE UNIQUE INDEX IF NOT EXISTS webmail_contact_addressbook_resource_idx
  ON webmail_contact (addressbook_id, resource_name);
CREATE INDEX IF NOT EXISTS webmail_contact_account_formatted_name_idx
  ON webmail_contact USING gin (lower(formatted_name) gin_trgm_ops);
CREATE INDEX IF NOT EXISTS webmail_contact_account_primary_email_idx
  ON webmail_contact USING gin (lower(primary_email) gin_trgm_ops);
CREATE INDEX IF NOT EXISTS webmail_contact_account_sort_idx
  ON webmail_contact (email_account_id, lower(formatted_name), lower(primary_email));
