DROP TRIGGER webmail_email_account_session_revoke ON email_accounts;

CREATE OR REPLACE FUNCTION webmail_email_account_session_revoke()
RETURNS TRIGGER AS $$
BEGIN
  DELETE FROM webmail_session WHERE email_account_id = NEW.id;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER webmail_email_account_session_revoke
  AFTER UPDATE OF password_hash, status ON email_accounts
  FOR EACH ROW
  WHEN (OLD.password_hash IS DISTINCT FROM NEW.password_hash
        OR (OLD.status IS DISTINCT FROM NEW.status AND NEW.status <> 'active'))
  EXECUTE FUNCTION webmail_email_account_session_revoke();

ALTER TABLE email_accounts DROP COLUMN webmail_auth_version;
