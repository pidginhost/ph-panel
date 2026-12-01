ALTER TABLE email_accounts
  ADD COLUMN webmail_auth_version UUID NOT NULL DEFAULT gen_random_uuid();

-- A login reads this version before IMAP authentication and checks it
-- under a shared row lock when inserting its session. Revocation must
-- also invalidate logins that have not inserted a session yet.
CREATE OR REPLACE FUNCTION webmail_email_account_session_revoke()
RETURNS TRIGGER AS $$
BEGIN
  NEW.webmail_auth_version := gen_random_uuid();
  DELETE FROM webmail_session WHERE email_account_id = NEW.id;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER webmail_email_account_session_revoke ON email_accounts;
CREATE TRIGGER webmail_email_account_session_revoke
  BEFORE UPDATE OF password_hash, status ON email_accounts
  FOR EACH ROW
  WHEN (OLD.password_hash IS DISTINCT FROM NEW.password_hash
        OR (OLD.status IS DISTINCT FROM NEW.status AND NEW.status <> 'active'))
  EXECUTE FUNCTION webmail_email_account_session_revoke();
