-- Webmail Phase 4 calendar collections. One row per calendar a user can
-- see on the wire under /dav/calendar/a_<account>/calendars/<slug>/.
CREATE TABLE webmail_calendar (
  id                UUID PRIMARY KEY,
  email_account_id  UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  slug              TEXT NOT NULL,
  name              TEXT NOT NULL,
  description       TEXT NOT NULL DEFAULT '',
  color             TEXT NOT NULL DEFAULT '#1e88e5',
  timezone          TEXT NOT NULL DEFAULT 'UTC',
  ctag              UUID NOT NULL DEFAULT gen_random_uuid(),
  sync_token        BIGINT NOT NULL DEFAULT 1,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- The composite uniqueness lets webmail_event reference both the
  -- calendar id and the tenant scope through one FK; without this row
  -- the FK that gates cross-tenant joins becomes unenforceable.
  CONSTRAINT webmail_calendar_id_account_unique
    UNIQUE (id, email_account_id),
  CONSTRAINT webmail_calendar_slug_shape
    CHECK (slug ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
  CONSTRAINT webmail_calendar_color_shape
    CHECK (color ~ '^#[0-9a-fA-F]{6}$')
);

-- Two uniqueness constraints: the slug is the wire path segment and
-- must stay stable across renames; the lower(name) constraint prevents
-- duplicate display names within an account so the calendar list UI
-- never shows two indistinguishable rows.
CREATE UNIQUE INDEX webmail_calendar_account_slug_idx
  ON webmail_calendar (email_account_id, slug);
CREATE UNIQUE INDEX webmail_calendar_account_name_idx
  ON webmail_calendar (email_account_id, lower(name));
