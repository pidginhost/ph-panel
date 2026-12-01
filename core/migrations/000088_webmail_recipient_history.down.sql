DROP TABLE IF EXISTS webmail_recipient_history;

-- Restore the Phase 4 trigger body (no addressbook / recipient_history
-- cleanup).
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
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
