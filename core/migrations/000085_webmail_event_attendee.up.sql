-- Attendee state per event. Created/refreshed on every event PUT and
-- mutated by iMIP REPLY processing. Hard-deletes cascade with the
-- parent event; the soft-delete trigger extension below handles the
-- email_accounts.status='deleted' path.
CREATE TABLE webmail_event_attendee (
  event_id       UUID NOT NULL REFERENCES webmail_event(id) ON DELETE CASCADE,
  email          TEXT NOT NULL,
  display_name   TEXT NOT NULL DEFAULT '',
  role           TEXT NOT NULL DEFAULT 'REQ-PARTICIPANT',
  partstat       TEXT NOT NULL DEFAULT 'NEEDS-ACTION',
  rsvp           BOOLEAN NOT NULL DEFAULT false,
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (event_id, email),
  CONSTRAINT webmail_event_attendee_email_nonempty
    CHECK (octet_length(email) BETWEEN 3 AND 320),
  CONSTRAINT webmail_event_attendee_partstat_allowed
    CHECK (partstat IN ('NEEDS-ACTION', 'ACCEPTED', 'DECLINED', 'TENTATIVE'))
);

-- Extend the existing webmail soft-delete cleanup trigger so that
-- soft-deleting an email account removes its calendars (events,
-- instances, and attendees cascade through the FKs above). This
-- mirrors the pattern from migrations 000080 and 000081.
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
