-- Three independent mailbox suspensions replace the `suspended` status,
-- which core never set. A row that has it keeps everything withdrawn.
ALTER TABLE email_accounts
  ADD COLUMN login_suspended BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN incoming_suspended BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN outgoing_suspended BOOLEAN NOT NULL DEFAULT false;

-- Both triggers read status, which cannot change type under them. These
-- rows' webmail sessions already ended when they were suspended, and none
-- of them is being deleted, so neither trigger has work to do here.
DROP TRIGGER webmail_email_account_session_revoke ON email_accounts;
DROP TRIGGER webmail_email_account_soft_delete ON email_accounts;

UPDATE email_accounts
SET status = 'active', login_suspended = true, incoming_suspended = true, outgoing_suspended = true
WHERE status = 'suspended';

-- The enum loses `suspended`. The partial unique index and the column
-- default name the old type, so both are rebuilt around the swap.
DROP INDEX idx_email_accounts_domain_local_part_active;
ALTER TABLE email_accounts ALTER COLUMN status DROP DEFAULT;
ALTER TYPE email_status RENAME TO email_status_old;
CREATE TYPE email_status AS ENUM ('active', 'deleted');
ALTER TABLE email_accounts
  ALTER COLUMN status TYPE email_status USING status::text::email_status;
ALTER TABLE email_accounts ALTER COLUMN status SET DEFAULT 'active';
DROP TYPE email_status_old;
CREATE UNIQUE INDEX idx_email_accounts_domain_local_part_active
  ON email_accounts (domain_id, local_part) WHERE status <> 'deleted';

CREATE TRIGGER webmail_email_account_soft_delete
  AFTER UPDATE OF status ON email_accounts
  FOR EACH ROW
  EXECUTE FUNCTION webmail_email_account_soft_delete_cleanup();

-- A login suspension ends webmail sessions and pending logins, like a
-- password change or deletion. Lifting it, or suspending only incoming or
-- outgoing mail, leaves them.
CREATE TRIGGER webmail_email_account_session_revoke
  BEFORE UPDATE OF password_hash, status, login_suspended ON email_accounts
  FOR EACH ROW
  WHEN (OLD.password_hash IS DISTINCT FROM NEW.password_hash
        OR (OLD.status IS DISTINCT FROM NEW.status AND NEW.status <> 'active')
        OR (NEW.login_suspended AND NOT OLD.login_suspended))
  EXECUTE FUNCTION webmail_email_account_session_revoke();
