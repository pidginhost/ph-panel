# Phase 6 DAV-locality client evidence

This directory captures live-client interop runs against the Phase 6
storage-locality DAV surface. Each row in the table below stands for
one (client, mode) pair. "panel-running" means the panel is up while
the external client talks directly to the agent's DAV daemon on port
`:8843`; "panel-stopped" means the operator stopped the panel and the
same direct agent-DAV client flow still works. The `/dav-proxy/...`
routes are same-origin SPA routes behind panel session + CSRF
middleware, not endpoints for Apple Calendar, Thunderbird, or DAVx5.

Phase 6 ships in-process Go test coverage for both backends
(`apps/webmail/internal/{caldav,carddav}/...`) and the agent's
go-webdav handler (`phpanel-server-agent/test/dav/...`), so these
captures are operator-side acceptance, not a CI gate. They exist so
that real-world DAV clients are verified against the same wire surface
the Go tests pin.

## Capture workflow

For each row in the matrix below:

1. SSH to the test VM (the agent-side host or the panel-side host, per
   row) and confirm the agent DAV daemon is live:

   ```
   curl -k -X PROPFIND -u <mailbox>:<app-password> \
     https://<agent-dav-host>:8843/dav/contacts/
   ```

   It should return a DAV response.
2. For "panel-running" rows, leave `phpanel-webmail` running on the
   panel host and point the client at
   `https://<agent-dav-host>:8843/dav/{calendar,contacts}` with the
   mailbox address and IMAP password.
3. For "panel-stopped" rows, run `systemctl stop phpanel-webmail` on
   the panel host, then point the client at the same agent DAV URL.
   Apple Mail is the exception: configure the mailbox's normal
   IMAP/SMTP endpoints for both modes because it is only a mail-home
   continuity sanity check.
4. Record the artefacts named in the matrix columns into this
   directory using the file naming convention
   `<client>-<mode>-<yyyy-mm-dd>/`. Each per-run folder holds:
   - `account-add.png` or `.txt`: client UI screenshot or the verb
     log showing the initial PROPFIND chain.
   - `calendars.png` / `addressbooks.png`: listing screenshot.
   - `event-create.txt`: the create + sync round-trip log
     (REPORT or PROPFIND following the PUT). Capture with curl,
     mitmproxy, or Charles.
   - `vcard-create.txt`: same for the CardDAV PUT + sync.
   - `propfind-sample.xml`: one raw PROPFIND request body + the
     server's response body. Headers are fine; redact any
     `Authorization`.
5. Once a row is captured, replace the placeholder cell with the link
   to the per-run folder (e.g. `[run](apple-calendar-panel-running-2026-05-26/)`).

When the operator finishes one (client, mode) pair, flip its column to
include the link. Empty cells mean "not yet captured".

## Target matrix

| Client            | Version + OS | Mode           | Account add | Calendar listing | Event create + sync | vCard create + sync | PROPFIND sample |
|-------------------|--------------|----------------|-------------|------------------|---------------------|---------------------|-----------------|
| Apple Calendar    |              | panel-running  |             |                  |                     | n/a                 |                 |
| Apple Calendar    |              | panel-stopped  |             |                  |                     | n/a                 |                 |
| Apple Contacts    |              | panel-running  |             | n/a              | n/a                 |                     |                 |
| Apple Contacts    |              | panel-stopped  |             | n/a              | n/a                 |                     |                 |
| Apple Mail        |              | panel-running  |             | n/a              | n/a                 | n/a                 |                 |
| Apple Mail        |              | panel-stopped  |             | n/a              | n/a                 | n/a                 |                 |
| Thunderbird       |              | panel-running  |             |                  |                     |                     |                 |
| Thunderbird       |              | panel-stopped  |             |                  |                     |                     |                 |
| DAVx5             |              | panel-running  |             |                  |                     |                     |                 |
| DAVx5             |              | panel-stopped  |             |                  |                     |                     |                 |

`n/a` cells stand for capture columns that do not apply to the
client (Apple Calendar has no addressbook; Apple Contacts has no
calendar; Apple Mail is IMAP-only and only acts as a sanity check
that the unified mail home survives the locality flip).

## Sign-off

The G2 locality-default flip from `panel` to `agent` is not gated by
this evidence matrix. This directory is the operator-side acceptance
record for production rollouts. The operator records the sign-off date
and the panel commit SHA in `signoff.txt` next to this file when both
modes pass for at least one Apple client and one third-party client
(Thunderbird or DAVx5). Empty rows remain documented coverage gaps for
operators who need every listed client verified.
