-- Phase 6 Stage C0. Per-(node, account, kind) high-water mark for
-- the composer index event consumer (Stage C1). The agent stamps each
-- webmail.<kind>.changed event with a monotonic seq drawn from the
-- per-mailbox sequence file under .dav/.meta/seq.json; the consumer
-- ignores rows where seq <= last_seq for the same node so a replay of
-- the ReportEvents outbox stays idempotent without suppressing events
-- from another node.
--
-- kind values: 'contact', 'addressbook', 'recipient'. Live
-- contact/addressbook deltas use the addressbook cursor because the
-- agent's CardDAV sequence is collection-scoped; contact remains a
-- supported value for snapshot/resync bookkeeping.
CREATE TABLE webmail_index_seq (
  node_id             UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  account_id          UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  kind                TEXT NOT NULL,
  last_seq            BIGINT NOT NULL DEFAULT 0,
  last_applied_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  resync_requested_at TIMESTAMPTZ,
  PRIMARY KEY (node_id, account_id, kind),
  CONSTRAINT webmail_index_seq_kind_known
    CHECK (kind IN ('contact', 'addressbook', 'recipient')),
  CONSTRAINT webmail_index_seq_seq_nonneg
    CHECK (last_seq >= 0)
);

-- Extend the existing webmail soft-delete cleanup trigger so the
-- rebuildable agent-locality indexes disappear with the mailbox
-- account. Hard deletes are covered by the FKs above; status='deleted'
-- keeps the email_accounts row, so the trigger has to clear these
-- tables explicitly.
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
