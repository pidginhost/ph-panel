DROP INDEX IF EXISTS webmail_draft_index_subject_trgm;
DROP INDEX IF EXISTS webmail_draft_index_account_updated_at;
DROP TABLE IF EXISTS webmail_draft_index;
DROP FUNCTION IF EXISTS webmail_draft_index_valid_attachment_hashes(JSONB, INTEGER);

DELETE FROM webmail_index_seq WHERE kind = 'draft';
ALTER TABLE webmail_index_seq
  DROP CONSTRAINT webmail_index_seq_kind_known,
  ADD CONSTRAINT webmail_index_seq_kind_known
    CHECK (kind IN ('contact', 'addressbook', 'recipient'));

-- Restore the C0 trigger body (without webmail_draft_index cleanup).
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
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
