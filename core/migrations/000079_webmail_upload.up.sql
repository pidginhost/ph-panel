CREATE TABLE webmail_upload (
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
CREATE INDEX webmail_upload_account_idx ON webmail_upload (email_account_id, created_at);
CREATE INDEX webmail_upload_draft_idx ON webmail_upload (draft_id) WHERE draft_id IS NOT NULL;
