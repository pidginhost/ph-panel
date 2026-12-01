CREATE TABLE webmail_identity (
  id                UUID PRIMARY KEY,
  email_account_id  UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  owner_email       TEXT NOT NULL,
  display_name      TEXT NOT NULL,
  from_email        TEXT NOT NULL,
  reply_to          TEXT,
  signature_html    TEXT NOT NULL DEFAULT '',
  signature_text    TEXT NOT NULL DEFAULT '',
  is_default        BOOLEAN NOT NULL DEFAULT false,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX webmail_identity_account_idx ON webmail_identity (email_account_id);
CREATE UNIQUE INDEX webmail_identity_one_default_idx
  ON webmail_identity (email_account_id) WHERE is_default = true;
-- Composite uniqueness lets downstream tables (drafts) reference identities
-- with a composite FK that also enforces same email_account_id.
ALTER TABLE webmail_identity
  ADD CONSTRAINT webmail_identity_id_account_uk UNIQUE (id, email_account_id);
