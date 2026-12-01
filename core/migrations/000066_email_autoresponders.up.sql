ALTER TABLE email_accounts
    ADD COLUMN autoresponder_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN autoresponder_subject VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN autoresponder_body TEXT NOT NULL DEFAULT '';
