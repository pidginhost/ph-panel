# Phase 5 contacts preflight

Evidence captured before A1 starts, per the Phase 5 plan's A0 entry.

## Migration numbers

```
$ ls core/migrations | sort | tail -8
000082_webmail_calendar.down.sql
000082_webmail_calendar.up.sql
000083_webmail_event.down.sql
000083_webmail_event.up.sql
000084_webmail_event_instance.down.sql
000084_webmail_event_instance.up.sql
000085_webmail_event_attendee.down.sql
000085_webmail_event_attendee.up.sql
```

000086 / 000087 / 000088 free on the rebased branch. Plan A1 takes
those three slots without renumbering.

## pg_trgm extension

Phase 5 auto-complete and case-insensitive contact search both depend
on `pg_trgm`. The production deployment is bare-VM Postgres 16 with
the `postgres` superuser running migrations (see
`apps/webmail/docs/phase-1-runbook.md`), so `CREATE EXTENSION IF NOT
EXISTS pg_trgm` succeeds without operator intervention. On a managed
tier the migration would require the role to hold `rds_superuser` or
equivalent; that is the operator-side gate documented in
`phase-5-runbook.md` once Stage G lands.

The actual run-time probe is the responsibility of the operator
applying the migration. The dev Postgres bundled with the integration
test harness already has the extension available.

## Email/send recorder seam

The current Phase 1 `EmailSendDeps` struct:

```go
type EmailSendDeps struct {
    Sender      Sender
    Identities  IdentityGetter
    Attachments AttachmentOwnership
}
```

No post-success hook field exists. Stage E1 adds a single optional
field `Recorder RecipientRecorder` to that struct; the EmailSend
handler calls `deps.Recorder.RecordSent(ctx, accountID,
to+cc-only-list)` only on a successful `Sender.Send` return. Bcc is
intentionally excluded (recipient-history privacy decision in the
codex-reviewed spec).

## No-core-import gate

`grep -rn "phpanel/core" apps/webmail` returns no hits today; Phase 5
must preserve that.

## Branch base

```
Branch: feat/webmail-phase-5-contacts
Base:   feat/webmail-phase-4-calendar
```
