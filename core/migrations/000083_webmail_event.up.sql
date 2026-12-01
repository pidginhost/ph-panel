-- One row per CalDAV object resource. A recurring series and its
-- RECURRENCE-ID exceptions live together in the row's raw_ical when
-- they share the same iCalendar UID.
CREATE TABLE webmail_event (
  id                UUID PRIMARY KEY,
  calendar_id       UUID NOT NULL,
  email_account_id  UUID NOT NULL,
  resource_name     TEXT NOT NULL,
  uid               TEXT NOT NULL,
  etag              UUID NOT NULL DEFAULT gen_random_uuid(),
  raw_ical          BYTEA NOT NULL,
  content_length    INTEGER NOT NULL,
  summary           TEXT NOT NULL DEFAULT '',
  description       TEXT NOT NULL DEFAULT '',
  location          TEXT NOT NULL DEFAULT '',
  dtstart           TIMESTAMPTZ NOT NULL,
  dtend             TIMESTAMPTZ NOT NULL,
  all_day           BOOLEAN NOT NULL DEFAULT false,
  timezone          TEXT NOT NULL DEFAULT 'UTC',
  rrule             TEXT NOT NULL DEFAULT '',
  sequence          INTEGER NOT NULL DEFAULT 0,
  status            TEXT NOT NULL DEFAULT 'CONFIRMED',
  transparency      TEXT NOT NULL DEFAULT 'OPAQUE',
  organizer_email   TEXT NOT NULL DEFAULT '',
  organizer_name   TEXT NOT NULL DEFAULT '',
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- The instance table needs the (event_id, calendar_id, email_account_id)
  -- triple to enforce tenant scope across joins; this uniqueness backs
  -- that composite FK.
  CONSTRAINT webmail_event_id_calendar_account_unique
    UNIQUE (id, calendar_id, email_account_id),
  CONSTRAINT webmail_event_calendar_account_match
    FOREIGN KEY (calendar_id, email_account_id)
    REFERENCES webmail_calendar (id, email_account_id)
    ON DELETE CASCADE
    DEFERRABLE INITIALLY IMMEDIATE,
  CONSTRAINT webmail_event_resource_name_shape
    CHECK (resource_name ~ '^[A-Za-z0-9._~-]{1,200}[.]ics$'),
  CONSTRAINT webmail_event_uid_nonempty
    CHECK (octet_length(uid) BETWEEN 1 AND 1024),
  CONSTRAINT webmail_event_raw_size
    CHECK (octet_length(raw_ical) <= 1048576),
  CONSTRAINT webmail_event_content_length_match
    CHECK (content_length = octet_length(raw_ical)),
  CONSTRAINT webmail_event_positive_duration
    CHECK (dtend > dtstart),
  CONSTRAINT webmail_event_status_allowed
    CHECK (status IN ('TENTATIVE', 'CONFIRMED', 'CANCELLED')),
  CONSTRAINT webmail_event_transparency_allowed
    CHECK (transparency IN ('OPAQUE', 'TRANSPARENT'))
);

-- CalDAV requires UID uniqueness within a calendar collection. The
-- resource_name index backs the URL routing path:
-- /dav/calendar/.../<slug>/<resource_name>.
CREATE UNIQUE INDEX webmail_event_calendar_uid_idx
  ON webmail_event (calendar_id, uid);
CREATE UNIQUE INDEX webmail_event_calendar_resource_idx
  ON webmail_event (calendar_id, resource_name);
-- Time-range queries on Event/query and free-busy reads scan this
-- index per account before joining to webmail_event_instance.
CREATE INDEX webmail_event_account_range_idx
  ON webmail_event (email_account_id, dtstart, dtend);
