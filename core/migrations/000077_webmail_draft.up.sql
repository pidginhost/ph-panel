CREATE TABLE webmail_draft (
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
CREATE INDEX webmail_draft_account_idx ON webmail_draft (email_account_id, updated_at DESC);
CREATE INDEX webmail_draft_identity_idx ON webmail_draft (identity_id) WHERE identity_id IS NOT NULL;
