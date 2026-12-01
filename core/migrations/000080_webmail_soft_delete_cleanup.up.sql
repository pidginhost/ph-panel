-- The panel's EmailAccountRepo.Delete marks email_accounts.status = 'deleted'
-- instead of removing the row, so ON DELETE CASCADE from the webmail tables
-- never fires. This trigger removes webmail state (including the encrypted
-- IMAP password) when a mailbox transitions to the deleted state, matching
-- the operator expectation that "delete the mailbox" wipes its secrets.
CREATE OR REPLACE FUNCTION webmail_email_account_soft_delete_cleanup()
RETURNS TRIGGER AS $$
BEGIN
  IF NEW.status = 'deleted' AND (OLD.status IS DISTINCT FROM 'deleted') THEN
    DELETE FROM webmail_session  WHERE email_account_id = NEW.id;
    DELETE FROM webmail_draft    WHERE email_account_id = NEW.id;
    DELETE FROM webmail_identity WHERE email_account_id = NEW.id;
    DELETE FROM webmail_pref     WHERE email_account_id = NEW.id;
    DELETE FROM webmail_upload   WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS webmail_email_account_soft_delete ON email_accounts;
CREATE TRIGGER webmail_email_account_soft_delete
  AFTER UPDATE OF status ON email_accounts
  FOR EACH ROW
  EXECUTE FUNCTION webmail_email_account_soft_delete_cleanup();

-- NOTE: domain soft-delete cascade is intentionally NOT a SQL trigger.
-- DomainRepo.Delete soft-deletes the domain without touching child
-- email_accounts. The proper fix lives in the Go application path so it
-- emits EventEmailDeleted per mailbox (the agent reconciles by these
-- events). A trigger that flipped email_accounts.status here would clean
-- up the panel rows but leave the mail node provisioned. Tracked as a
-- follow-up to wire DomainRepo.Delete through DeleteEmailAccount.
