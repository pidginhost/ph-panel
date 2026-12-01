-- Precomputed RRULE expansions for fast time-range queries. One row
-- per occurrence in the rolling service window. The calendar service
-- replaces these rows on every event write covering the window from
-- six months before the current month through eighteen months after
-- it. A single event capped at 2500 instances; over that, the write
-- fails with the CalDAV max-instances precondition.
CREATE TABLE webmail_event_instance (
  event_id            UUID NOT NULL,
  calendar_id         UUID NOT NULL,
  email_account_id    UUID NOT NULL,
  -- "master" for non-recurring events; the RFC 5545 RECURRENCE-ID value
  -- (UTC stamp serialised as YYYYMMDDTHHMMSSZ) for an expanded instance.
  recurrence_key      TEXT NOT NULL,
  starts_at           TIMESTAMPTZ NOT NULL,
  ends_at             TIMESTAMPTZ NOT NULL,
  -- The original DTSTART before a RECURRENCE-ID override moved this
  -- instance. Lets the SPA show "moved from <when>" hints.
  original_starts_at  TIMESTAMPTZ,
  all_day             BOOLEAN NOT NULL DEFAULT false,
  summary             TEXT NOT NULL DEFAULT '',
  is_exception        BOOLEAN NOT NULL DEFAULT false,
  updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (event_id, recurrence_key),
  CONSTRAINT webmail_event_instance_event_scope
    FOREIGN KEY (event_id, calendar_id, email_account_id)
    REFERENCES webmail_event (id, calendar_id, email_account_id)
    ON DELETE CASCADE,
  CONSTRAINT webmail_event_instance_positive_duration
    CHECK (ends_at > starts_at)
);

CREATE INDEX webmail_event_instance_account_range_idx
  ON webmail_event_instance (email_account_id, starts_at, ends_at);
CREATE INDEX webmail_event_instance_calendar_range_idx
  ON webmail_event_instance (calendar_id, starts_at, ends_at);
