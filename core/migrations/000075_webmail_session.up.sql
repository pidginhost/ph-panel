CREATE TABLE webmail_session (
  id                 UUID PRIMARY KEY,
  email_account_id   UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  owner_email        TEXT NOT NULL,
  csrf_token         TEXT NOT NULL,
  imap_password_enc  BYTEA NOT NULL,
  ip                 INET NOT NULL,
  user_agent         TEXT,
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_seen_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at         TIMESTAMPTZ NOT NULL
);
CREATE INDEX webmail_session_account_idx ON webmail_session (email_account_id);
CREATE INDEX webmail_session_expires_idx ON webmail_session (expires_at);
