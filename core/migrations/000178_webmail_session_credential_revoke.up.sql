-- A webmail session keeps the mailbox password it logged in with for up
-- to 30 days. End it in the same transaction as any write that changes
-- that password or takes the mailbox out of service, whichever code path
-- makes the write. The soft-delete cleanup trigger from 000080 still
-- wipes the rest of the webmail state on deletion.
CREATE OR REPLACE FUNCTION webmail_email_account_session_revoke()
RETURNS TRIGGER AS $$
BEGIN
  DELETE FROM webmail_session WHERE email_account_id = NEW.id;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS webmail_email_account_session_revoke ON email_accounts;
CREATE TRIGGER webmail_email_account_session_revoke
  AFTER UPDATE OF password_hash, status ON email_accounts
  FOR EACH ROW
  WHEN (OLD.password_hash IS DISTINCT FROM NEW.password_hash
        OR (OLD.status IS DISTINCT FROM NEW.status AND NEW.status <> 'active'))
  EXECUTE FUNCTION webmail_email_account_session_revoke();
