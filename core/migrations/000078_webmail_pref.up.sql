CREATE TABLE webmail_pref (
  email_account_id UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  owner_email      TEXT NOT NULL,
  key              TEXT NOT NULL,
  value            JSONB NOT NULL,
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (email_account_id, key)
);
