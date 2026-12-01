DROP TABLE IF EXISTS webmail_template;
DROP FUNCTION IF EXISTS webmail_template_valid_attachment_hashes(JSONB);
ALTER TABLE webmail_draft_index DROP COLUMN IF EXISTS source_template_id;

CREATE OR REPLACE FUNCTION webmail_email_account_soft_delete_cleanup()
RETURNS TRIGGER AS $$
BEGIN
  IF NEW.status = 'deleted' AND (OLD.status IS DISTINCT FROM 'deleted') THEN
    DELETE FROM webmail_session                  WHERE email_account_id = NEW.id;
    DELETE FROM webmail_identity                 WHERE email_account_id = NEW.id;
    DELETE FROM webmail_pref                     WHERE email_account_id = NEW.id;
    DELETE FROM webmail_push_subscription        WHERE email_account_id = NEW.id;
    DELETE FROM webmail_contact_index            WHERE account_id = NEW.id;
    DELETE FROM webmail_recipient_index          WHERE account_id = NEW.id;
    DELETE FROM webmail_index_seq                WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index              WHERE account_id = NEW.id;
    DELETE FROM webmail_migration_ledger         WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_smime_cert          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_signature_record         WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_openpgp_key         WHERE email_account_id = NEW.id;
    DELETE FROM webmail_user_openpgp_pubkey_ring WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
