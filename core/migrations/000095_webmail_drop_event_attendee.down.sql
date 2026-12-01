-- Recreate webmail_event_attendee identical to the original 000085
-- migration so a 7-A0 rollback restores the legacy projection table.
-- The preflight mutates no persistent state, so no down step is
-- needed for the DO block.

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
