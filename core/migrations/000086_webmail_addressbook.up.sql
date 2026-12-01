-- pg_trgm powers the auto-complete trigram index in 000087 +
-- 000088. CREATE EXTENSION IF NOT EXISTS is idempotent against a
-- pre-installed instance.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- Phase 5 CardDAV address books. One row per address book a user
-- can see at /dav/contacts/a_<email_account_id>/addressbooks/<slug>/.
CREATE TABLE webmail_addressbook (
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

CREATE UNIQUE INDEX webmail_addressbook_account_slug_idx
  ON webmail_addressbook (email_account_id, slug);
CREATE UNIQUE INDEX webmail_addressbook_account_name_idx
  ON webmail_addressbook (email_account_id, lower(name));
CREATE UNIQUE INDEX webmail_addressbook_account_default_idx
  ON webmail_addressbook (email_account_id)
  WHERE is_default;
