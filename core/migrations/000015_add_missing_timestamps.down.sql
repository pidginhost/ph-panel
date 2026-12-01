ALTER TABLE email_forwarders DROP COLUMN updated_at;
ALTER TABLE api_tokens DROP COLUMN updated_at;
ALTER TABLE app_registry DROP COLUMN created_at, DROP COLUMN updated_at;
ALTER TABLE preferences DROP COLUMN created_at;
