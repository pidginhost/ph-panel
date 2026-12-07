# Webmail Phase 5 runbook

Operational notes for the Phase 5 contacts subsystem of
`apps/webmail`. See
`../../../docs/superpowers/specs/2026-05-24-webmail-phase-5-contacts-design.md`
for the design and
`../../../docs/superpowers/plans/2026-05-24-webmail-phase-5-contacts.md`
for the implementation history.

## Required env vars

Phase 5 adds no new env vars beyond the Phase 1-4 set. The CardDAV
auth middleware shares the same HMAC-keyed credential cache as Phase
4 CalDAV (`ENCRYPTION_KEY`). Recipient-history learning is on by
default; no toggle.

## Database requirement: pg_trgm

Migrations `000086`-`000088` create trigram GIN indexes on
`webmail_contact.formatted_name`, `webmail_contact.primary_email`,
`webmail_contact_email.email`, and `webmail_recipient_history.email`.
The 86 migration runs `CREATE EXTENSION IF NOT EXISTS pg_trgm`. On
bare-VM Postgres 16 the extension ships with `postgresql-contrib`; on
managed tiers the operator must enable it before migrations run, or
the migration fails with "extension pg_trgm not available".

`apps/webmail/docs/phase-5-preflight.md` captures the migration-slot
and pg_trgm assumptions from implementation start. Migration `000086`
performs the actual extension creation at deploy time.

## CardDAV URLs

The CardDAV service is mounted at the webmail origin under
`/dav/contacts`. Principal and discovery URLs:

- `/.well-known/carddav` redirects to the authenticated principal.
- `/dav/contacts/a_<email_account_id>/` is the principal.
- `/dav/contacts/a_<email_account_id>/addressbooks/` is the
  `addressbook-home-set`.
- `/dav/contacts/a_<email_account_id>/addressbooks/<slug>/` is one
  address book collection.
- `/dav/contacts/a_<email_account_id>/addressbooks/<slug>/<uid>.vcf`
  is one vCard resource.

Authentication is HTTP Basic, username = mailbox address, password =
the mailbox IMAP password. The credential cache and rate limiter are
shared with Phase 4 CalDAV so a brute-force burst against either
surface counts against the other.

## Default address book

The first `AddressBook/get` or PROPFIND on the addressbook-home-set
seeds a default address book (slug `contacts`, name "Contacts",
`is_default=true`) via `ContactService.AddressbookList`. Seeding
uses `ON CONFLICT DO NOTHING` so two concurrent first reads cannot
double-seed.

Operator-side address-book seeding is not required.

## Storage caps

- One vCard body: 256 KiB (`MaxRawVCardBytes`). Both the CardDAV PUT
  path and the `Contact/import` / `Contact/set` JMAP path reject
  oversize bodies before any service mutation.
- One bulk import: 4 MiB (16x the single-vCard cap). `Contact/import`
  recovers from mid-stream malformed cards: a bad VCARD block does
  not stop the import, it lands in `rejected` with a reason string.

## Client setup

### Apple Contacts (macOS / iOS)

1. System Settings -> Internet Accounts -> Add Account -> Other -> Add
   CardDAV Account.
2. Account Type: Manual.
3. User Name: `mailbox@example.com`.
4. Password: the IMAP password.
5. Server Address: `webmail.example.com` (no scheme).

Apple Contacts starts at `/.well-known/carddav`, follows the redirect,
and discovers address books via PROPFIND.

### Thunderbird

1. Address Book tab -> New Address Book -> CardDAV Address Book.
2. Username: `mailbox@example.com`.
3. Location: `https://webmail.example.com/dav/contacts/a_<id>/addressbooks/<slug>/`
   or the addressbook-home-set URL; Thunderbird auto-discovers
   collections.
4. Provide the IMAP password when prompted.

### DAVx5 (Android)

1. Add Account -> Login with URL and user name.
2. Base URL: `https://webmail.example.com/`.
3. User name + Password: mailbox address + IMAP password.
4. After sync, the address book appears as a system contact account
   editable by the Android Contacts app.

## Recipient-history privacy

Every successful `Email/send` records the To and Cc addresses (with
display name when present) to `webmail_recipient_history`. Bcc is
intentionally never recorded; the handler snapshots the To+Cc slice
before invoking the Sender so a mid-flight Bcc mutation cannot leak
through.

A user can drop a stale recipient from the composer dropdown via the
inline "Forget" affordance, which calls `RecipientHistory/forget`.
Operators can drop the table contents per account with:

```sql
DELETE FROM webmail_recipient_history WHERE email_account_id = $1;
```

## Backups

Restic snapshots already include the Postgres pg_dump under
`/opt/phpanel/restic/sources/postgres`. The Phase 5 tables ride along
without configuration. The vCard bodies live in `webmail_contact.raw_vcard`
(`BYTEA`), so a Postgres restore is sufficient to recover.

## Observability

- `slog` ERROR records the operation, account id, contact id, and
  redacted error on internal-service-error returns from
  `Contact/get`, `Contact/set`, and friends. Unknown errors land
  with `operation=create|update|destroy`.
- The CardDAV handler delegates normal response shaping to
  `github.com/emersion/go-webdav`. PH Panel wraps that handler so a
  backend 5xx lands as `500 Internal Server Error` with a generic
  body instead of the underlying error text.

## Test surface

- `apps/webmail/internal/domain/contact/...` covers repo + vCard
  normaliser + import/export + service.
- `apps/webmail/internal/carddav/...` covers PropFilter matching +
  end-to-end PROPFIND / PUT / GET / REPORT / DELETE via an in-process
  mux (`e2e_test.go`). The mux variant deliberately avoids
  httptest.Server's TCP listener so the test runs under sandboxes
  that block listening on 127.0.0.1.
- `apps/webmail/internal/http/methods/...` covers every RPC
  including AddressBook/Contact/Recipient handlers and the
  Email/send recorder seam.
- `apps/webmail/frontend/src/features/contacts/...` covers the
  vCard builder, modal, list, and virtualisation reset.
- `apps/webmail/frontend/src/features/compose/...` covers the
  combobox keyboard navigation, focus-trap blur, and forget refresh.

## DAV-client evidence

Live-client interop runs go under
`apps/webmail/test/carddav/evidence/`. The matrix:

| Client            | OS               | Verified on |
|-------------------|------------------|-------------|
| Apple Contacts    | macOS 15 / iOS 18 | TBD         |
| Thunderbird       | 128 ESR           | TBD         |
| DAVx5             | Android 14        | TBD         |

Each row, once captured, is recorded as a short text log under the
evidence directory (server URL, client version, PROPFIND/PUT/REPORT
verbs observed, total cards round-tripped). Phase 5 ships with
end-to-end Go tests against the same wire library the clients drive,
so the live captures are operator-side acceptance, not a CI gate.
