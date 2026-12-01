ALTER TABLE email_accounts
    ADD COLUMN filters JSONB NOT NULL DEFAULT '[]'::jsonb;
