DROP TABLE IF EXISTS webmail_user_smime_cert;

-- Restore the soft-delete trigger to the state immediately before
-- 000105: drops the webmail_user_smime_cert sweep but keeps every
-- other delete added by 000104. The function body matches the post-
-- 000104 shape so a rollback past 000105 leaves no dangling
-- references to webmail_user_smime_cert.
CREATE OR REPLACE FUNCTION webmail_email_account_soft_delete_cleanup()
RETURNS TRIGGER AS $$
BEGIN
  IF NEW.status = 'deleted' AND (OLD.status IS DISTINCT FROM 'deleted') THEN
    DELETE FROM webmail_session           WHERE email_account_id = NEW.id;
    DELETE FROM webmail_identity          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_pref              WHERE email_account_id = NEW.id;
    DELETE FROM webmail_push_subscription WHERE email_account_id = NEW.id;
    DELETE FROM webmail_contact_index     WHERE account_id = NEW.id;
    DELETE FROM webmail_recipient_index   WHERE account_id = NEW.id;
    DELETE FROM webmail_index_seq         WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index       WHERE account_id = NEW.id;
    DELETE FROM webmail_migration_ledger  WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
