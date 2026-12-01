-- Phase 6 Stage C0. Composer-facing contact projection. The agent
-- holds the canonical vCards under /home/<tenant>/.dav/addressbooks/;
-- this table mirrors a denormalised projection the panel composer
-- queries for autocomplete + Contact/query results when locality=agent.
--
-- The event consumer (Stage C1) UPSERTs rows as
-- webmail.contact.changed / .deleted events arrive in the panel's
-- ReportEvents subscription. The snapshot puller (Stage C2) seeds the
-- table on locality flip and on resync events.
--
-- This index has no FK to webmail_contact: under locality=agent the
-- webmail_contact table is empty (it stays the panel-locality
-- canonical store). The (account_id, addressbook_slug, resource_name)
-- tuple is the CardDAV routing key on the agent side; uid is still
-- unique within a book so composer lookups can expose the vCard UID.
-- account_id still references the local email_accounts row so hard
-- deletes cascade.
CREATE TABLE webmail_contact_index (
  account_id        UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  addressbook_slug  TEXT NOT NULL,
  resource_name     TEXT NOT NULL,
  uid               TEXT NOT NULL,
  etag              TEXT NOT NULL,
  formatted_name    TEXT NOT NULL DEFAULT '',
  primary_email     TEXT NOT NULL DEFAULT '',
  emails_lower      JSONB NOT NULL DEFAULT '[]'::jsonb,
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (account_id, addressbook_slug, resource_name),
  CONSTRAINT webmail_contact_index_addressbook_slug_shape
    CHECK (addressbook_slug ~ '^[A-Za-z0-9._~-]{1,200}$'),
  CONSTRAINT webmail_contact_index_resource_name_shape
    CHECK (resource_name ~ '^[A-Za-z0-9._~-]{1,200}[.]vcf$'),
  CONSTRAINT webmail_contact_index_uid_nonempty
    CHECK (octet_length(uid) BETWEEN 1 AND 1024),
  CONSTRAINT webmail_contact_index_etag_nonempty
    CHECK (octet_length(etag) BETWEEN 1 AND 512),
  CONSTRAINT webmail_contact_index_emails_array
    CHECK (jsonb_typeof(emails_lower) = 'array')
);

CREATE UNIQUE INDEX webmail_contact_index_account_uid
  ON webmail_contact_index (account_id, addressbook_slug, uid);

-- pg_trgm GIN indexes drive the Recipient/lookup + Contact/query
-- substring search. Lower-casing inside the index keeps the SPA's
-- case-insensitive UX without case folding at query time.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE INDEX webmail_contact_index_formatted_name_trgm
  ON webmail_contact_index USING GIN (lower(formatted_name) gin_trgm_ops);

CREATE INDEX webmail_contact_index_primary_email_trgm
  ON webmail_contact_index USING GIN (lower(primary_email) gin_trgm_ops);

-- Per-account scoped lookups (account_id, primary_email) carry the
-- bulk of composer autocomplete queries; B-tree avoids the trgm scan
-- when the SPA filter already pins primary_email.
CREATE INDEX webmail_contact_index_account_primary_email
  ON webmail_contact_index (account_id, lower(primary_email))
  WHERE primary_email <> '';
