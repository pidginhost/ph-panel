-- Phase 7 Stage 7-B0 rollback. The drop ordering matches the
-- forward migration so the composite FK on email_accounts releases
-- before the unique constraint is removed.

DROP INDEX IF EXISTS idx_webmail_migration_ledger_status;
DROP INDEX IF EXISTS idx_webmail_migration_ledger_tenant;
DROP TABLE IF EXISTS webmail_migration_ledger;

ALTER TABLE email_accounts
    DROP CONSTRAINT IF EXISTS email_accounts_id_account_unique;

-- Restore the Phase 6 C0 trigger body (without migration ledger cleanup).
CREATE OR REPLACE FUNCTION webmail_email_account_soft_delete_cleanup()
RETURNS TRIGGER AS $$
BEGIN
  IF NEW.status = 'deleted' AND (OLD.status IS DISTINCT FROM 'deleted') THEN
    DELETE FROM webmail_session           WHERE email_account_id = NEW.id;
    DELETE FROM webmail_draft             WHERE email_account_id = NEW.id;
    DELETE FROM webmail_identity          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_pref              WHERE email_account_id = NEW.id;
    DELETE FROM webmail_upload            WHERE email_account_id = NEW.id;
    DELETE FROM webmail_push_subscription WHERE email_account_id = NEW.id;
    DELETE FROM webmail_calendar          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_addressbook       WHERE email_account_id = NEW.id;
    DELETE FROM webmail_recipient_history WHERE email_account_id = NEW.id;
    DELETE FROM webmail_contact_index     WHERE account_id = NEW.id;
    DELETE FROM webmail_recipient_index   WHERE account_id = NEW.id;
    DELETE FROM webmail_index_seq         WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index       WHERE account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
