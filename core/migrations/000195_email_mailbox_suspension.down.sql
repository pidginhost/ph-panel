DROP TRIGGER webmail_email_account_session_revoke ON email_accounts;
DROP TRIGGER webmail_email_account_soft_delete ON email_accounts;

DROP INDEX idx_email_accounts_domain_local_part_active;
ALTER TABLE email_accounts ALTER COLUMN status DROP DEFAULT;
ALTER TYPE email_status RENAME TO email_status_new;
CREATE TYPE email_status AS ENUM ('active', 'suspended', 'deleted');
ALTER TABLE email_accounts
  ALTER COLUMN status TYPE email_status USING status::text::email_status;
ALTER TABLE email_accounts ALTER COLUMN status SET DEFAULT 'active';
DROP TYPE email_status_new;
CREATE UNIQUE INDEX idx_email_accounts_domain_local_part_active
  ON email_accounts (domain_id, local_part) WHERE status <> 'deleted';

-- Only a mailbox with every part withdrawn maps back to `suspended`.
UPDATE email_accounts SET status = 'suspended'
WHERE status = 'active' AND login_suspended AND incoming_suspended AND outgoing_suspended;

ALTER TABLE email_accounts
  DROP COLUMN login_suspended,
  DROP COLUMN incoming_suspended,
  DROP COLUMN outgoing_suspended;

CREATE TRIGGER webmail_email_account_soft_delete
  AFTER UPDATE OF status ON email_accounts
  FOR EACH ROW
  EXECUTE FUNCTION webmail_email_account_soft_delete_cleanup();

CREATE TRIGGER webmail_email_account_session_revoke
  BEFORE UPDATE OF password_hash, status ON email_accounts
  FOR EACH ROW
  WHEN (OLD.password_hash IS DISTINCT FROM NEW.password_hash
        OR (OLD.status IS DISTINCT FROM NEW.status AND NEW.status <> 'active'))
  EXECUTE FUNCTION webmail_email_account_session_revoke();
