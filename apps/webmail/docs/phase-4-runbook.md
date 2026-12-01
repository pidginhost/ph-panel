# Webmail Phase 4 runbook

Operational notes for running the Phase 4 calendar additions to
`apps/webmail`. See
`../../../docs/superpowers/specs/2026-05-24-webmail-phase-4-calendar-design.md`
for the design and
`../../../docs/superpowers/plans/2026-05-24-webmail-phase-4-calendar.md`
for the implementation history.

## Required env vars

Phase 4 adds no new env vars beyond the Phase 1-3 set. The CalDAV
credential cache derives its HMAC key from `ENCRYPTION_KEY`; the iMIP
RSVP reply uses the already authenticated session mailclient from
`Session/login`.

## CalDAV URLs

The CalDAV service is mounted at the webmail origin under
`/dav/calendar`. Principal and discovery URLs:

- `/.well-known/caldav` redirects to the authenticated principal.
- `/dav/calendar/a_<email_account_id>/` is the principal.
- `/dav/calendar/a_<email_account_id>/calendars/` is the
  `calendar-home-set`.
- `/dav/calendar/a_<email_account_id>/calendars/<slug>/` is one
  calendar collection.

Authentication is HTTP Basic, username = mailbox address, password =
the mailbox IMAP password. The auth middleware verifies the password
against Dovecot once per credential and caches the verified state for
5 minutes (idle) / 30 minutes (absolute) so DAV clients that fire many
PROPFIND calls per second do not flood Dovecot. Parallel requests from
one client with the same credential share a single check and its original
cache lifetime, even if a waiting request resumes after cache eviction.

Password checks share the `Session/login` limiter. Failures count
against the client network (IPv4 address or IPv6 /64) and against the
mailbox; five in a row lock that key for one minute, and a locked
client gets the same 401 as a wrong password. A mailbox lock does not
apply to a client network that signed in to that mailbox in the last
30 days; that network still has its own limit. A cached credential does
not bypass a lockout. Cache lookups reserve an attempt slot too, so a
client cannot test cached passwords while all IMAP slots are occupied.

## Client setup

### Apple Calendar (macOS / iOS)

1. Preferences -> Accounts -> Add Account -> Other CalDAV Account.
2. Account Type: Manual.
3. Username: `mailbox@example.com`.
4. Password: the IMAP password.
5. Server Address: `webmail.example.com` (no scheme).

Apple Calendar starts at `/.well-known/caldav`, follows the redirect,
and discovers calendars via PROPFIND.

### Thunderbird

1. Calendar tab -> New Calendar -> On the Network.
2. Username: `mailbox@example.com`.
3. Location: `https://webmail.example.com/dav/calendar/a_<id>/calendars/<slug>/`
   or the calendar-home-set URL; Thunderbird auto-discovers collections.
4. Provide the IMAP password when prompted.

### DAVx5 (Android)

1. Add Account -> Login with URL and user name.
2. Base URL: `https://webmail.example.com/`.
3. User name + Password: mailbox address + IMAP password.

## Bundle budget

The SPA's `/calendar` route splits as a separate Vite chunk. The plan
caps the chunk at 180 KiB gzip. Current measurement (per
`vite build`):

```
dist/assets/Calendar-*.js  ~80 KiB gzip
```

Re-measure with:

```bash
pnpm --filter @phpanel/webmail-frontend build
```

The Calendar chunk's gzip size is printed in the Vite output ta## iMIP

Webmail handles inbound invitations only. It sends no outbound invites
and no CANCEL: creating or changing an event with attendees emails no
one.

  - `Calendar/invite` loads a message and parses its `text/calendar`
    part (`internal/domain/imip`). Only METHOD:REQUEST counts as an
    invitation; a REPLY, a CANCEL or an undecodable part returns no
    invite, and the SPA shows no card.
  - `Calendar/rsvp` takes accepted, declined or tentative. It emails
    a METHOD:REPLY with the owner's PARTSTAT to the ORGANIZER through
    the session mailclient, then, for accepted or tentative, writes the
    event into the owner's default calendar. The resource name is a
    hash of the VEVENT UID, so answering again overwrites the event
    instead of duplicating it.
  - The inbox renders the invitation as `InviteCard` with Accept /
    Decline / Tentative.

ler.

## Observability

The only dedicated slog subsystem relevant here is:

  - `subsys=push.delivery` (Phase 3) for push fan-out.

Phase 4 calendar RPC errors are logged by the RPC method layer with
messages such as `webmail event get failed` and
`webmail event rpc mutation failed`; those records carry
`calendar_id`, `event_id` or `operation` + `id` depending on the
failure point. CalDAV Basic-auth failures are returned as 401 and are
not logged per request.

## Rollback

Each Phase 4 stage was committed independently so a single revert
plus a redeploy backs out one slice. The non-trivial rollback is
the migration set:

  - `000085` down drops `webmail_event_attendee` and restores the
    Phase 3 trigger body (removes the `webmail_calendar` cascade).
  - `000084`, `000083`, and `000082` down drop
    `webmail_event_instance`, `webmail_event`, and
    `webmail_calendar`.

Tenant ICS exports are the on-disk backup before destructive
operations; run `Event/export` against each calendar before applying
a maintenance query that drops rows.

## Known limitations

  - Calendar sharing / delegation: not in v1; Phase 5 or later.
  - Realtime calendar updates over SSE: deferred.
  - DKIM-bound iMIP trust on inbound REQUEST: deferred to mail
    authentication phase.
  - Per-row encryption for calendar data: not in v1; calendar rows
    use the same Postgres role and disk-encryption assumptions as
    other webmail tables.
