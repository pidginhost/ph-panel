-- One row per CardDAV resource. The raw vCard 4.0 bytes are the
-- wire source of truth; normalised columns power the SPA grid and
-- the trigram index.
CREATE TABLE webmail_contact (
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

-- CardDAV addressbook-level UID uniqueness + URL routing on the
-- resource_name segment.
CREATE UNIQUE INDEX webmail_contact_addressbook_uid_idx
  ON webmail_contact (addressbook_id, uid);
CREATE UNIQUE INDEX webmail_contact_addressbook_resource_idx
  ON webmail_contact (addressbook_id, resource_name);

-- Auto-complete and grid sort by formatted_name then email; the
-- trigram indexes power as-you-type substring match.
CREATE INDEX webmail_contact_account_formatted_name_idx
  ON webmail_contact USING gin (lower(formatted_name) gin_trgm_ops);
CREATE INDEX webmail_contact_account_primary_email_idx
  ON webmail_contact USING gin (lower(primary_email) gin_trgm_ops);
CREATE INDEX webmail_contact_account_sort_idx
  ON webmail_contact (email_account_id, lower(formatted_name), lower(primary_email));

-- Additional EMAIL rows per contact. The vCard wire format
-- supports multiple EMAIL properties; webmail_contact.primary_email
-- carries the first one for indexing convenience, and this side
-- table preserves every value plus its TYPE and PREF parameters so
-- the SPA can surface them.
CREATE TABLE webmail_contact_email (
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

CREATE INDEX webmail_contact_email_account_email_idx
  ON webmail_contact_email USING gin (lower(email) gin_trgm_ops);
