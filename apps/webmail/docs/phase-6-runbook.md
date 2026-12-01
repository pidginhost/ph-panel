# Webmail Phase 6 runbook

Operational notes for the Phase 6 storage-locality rollout. See
`../../../docs/superpowers/specs/2026-05-24-webmail-phase-6-storage-locality-design.md`
for the design and
`../../../docs/superpowers/plans/2026-05-24-webmail-phase-6-storage-locality.md`
for the implementation history. The resume marker at
`../../../docs/archive/PHASE_6_STATE.md` carries the per-stage commit map.

Phase 6 moves tenant-owned protocol data (calendar, contacts,
drafts, recipient history, mail Maildir) out of panel Postgres and
into the tenant home on the agent. The panel keeps UI state
(sessions, identities, prefs, saved searches, push subs) and a
search index mirrored from agent events.

## Required env vars

Phase 6 added these webmail env vars on top of the Phase 1-5 set. In
Phase 7 and later, agent locality is the only runtime mode:

- `WEBMAIL_AGENT_DAV_URL` — required. The scheme://host:port the
  DAV-over-panel proxy connects to. Must be an absolute http(s)
  URL with no userinfo, path, query, or fragment. The proxy
  appends `/dav/{kind}/{escaped-mailbox}/...` for every forwarded
  request, and refuses bodies over the direct DAV mounts' limits
  (one calendar or contact object for PUT, the XML request limit
  otherwise) with 413 before contacting the agent. Oversized HTTP/1
  uploads close the connection without waiting for the remaining body.
- `WEBMAIL_AGENT_DAV_INSECURE_TLS` — `true` only during the
  bootstrap window before the agent has a CA-signed cert.
  Defaults `false` (fail-closed): verify the agent DAV cert.
  Prefer `WEBMAIL_AGENT_DAV_ROOT_CA_FILE` over disabling
  verification. Agent locality with a self-signed cert is a
  privacy/integrity downgrade and the SPA's login screen surfaces
  no warning here the way `INSECURE_TLS` does on the IMAP/SMTP
  dialers.
- `WEBMAIL_AGENT_DAV_ROOT_CA_FILE` — optional PEM bundle used to
  verify the agent DAV certificate against an internal CA, so
  verification stays on without `WEBMAIL_AGENT_DAV_INSECURE_TLS`.
  Empty uses the system roots.
- `INSECURE_TLS` — IMAP/SMTP certificate verification. Defaults
  `false` (fail-closed) so mailbox credentials never travel over
  an unverified connection. `true` is a dev/bootstrap opt-in only.
- `MAIL_ROOT_CA_FILE` — optional PEM bundle used to verify the
  IMAP/SMTP server certificates against an internal CA. Empty uses
  the system roots.
- `MAIL_TLS_SERVER_NAME` — verifies the IMAP/SMTP certificate
  against this name instead of the dial host. Set it to the mail
  host FQDN when `IMAP_HOST`/`SMTP_HOST` are the node IP: webmail
  dials the IP but verifies the certificate's FQDN SAN. Empty
  verifies against the dial host.
- `WEBMAIL_AGENT_DAV_TLS_SERVER_NAME` — the same override for the
  agent DAV client, for an IP-based `WEBMAIL_AGENT_DAV_URL`.

The bare-VM installer wires these from `PHPANEL_DEV_INSECURE_TLS`
(default `false`), `PHPANEL_MAIL_CA_FILE`, and `PHPANEL_MAIL_FQDN`.
The managed agent host cert carries the host FQDN (and every
`mail.<domain>` / `mta-sts.<domain>` / DAV DNS SAN), but it is not
issued with an IP SAN. So an IP-dialed bare-VM stays
secure-by-default by pointing the dial at the IP while verifying
the FQDN SAN: pass the node FQDN as `PHPANEL_MAIL_FQDN` (the
installer sets `MAIL_TLS_SERVER_NAME` to it only when the mail host
argument is an IP literal, and applies it to the installer-default DAV
endpoint). A custom DAV URL keeps its existing TLS server-name setting.
No CA file and no insecure flag are required. A hostname-dialed
deployment needs none of this — the dial host already matches the cert
SAN.
- `WEBMAIL_AGENT_GRPC_TEST_INSECURE` — test-only plaintext gRPC
  dial mode for local harnesses. Leave unset in production. The
  composer index snapshotter normally reads each target from
  `nodes.agent_url` and uses the panel CA + panel leaf from
  `pki_material` for mTLS.

The panel refuses to boot when `WEBMAIL_AGENT_DAV_URL` is empty
(clear log + exit 1).

Pre-Phase-7 builds also had a storage-locality preflight that
refused to boot when agent mode was selected and any of these ten
legacy panel tables held rows:

- `webmail_calendar`, `webmail_event`, `webmail_event_instance`,
  `webmail_event_attendee`
- `webmail_addressbook`, `webmail_contact`,
  `webmail_contact_email`, `webmail_recipient_history`
- `webmail_draft`, `webmail_upload`

That preflight was a safety net: rows in these tables under agent
mode would be silently orphaned. Phase 7 removes the legacy tables
after the migration ledger proves the data was copied.

## Phase 6.1 additions

Phase 6.1 (`docs/superpowers/specs/2026-05-26-webmail-phase-6-1-cleanup-design.md`)
closes the production-wiring gaps left at the end of Phase 6. The
sections below are layered on top of Phase 6:

### Composer index pipeline (panel-side)

Migration `000093_webmail_index_tailer_cursor` adds the singleton
cursor row the node_events tailer advances. The pipeline starts
under agent locality. The snapshotter resolves each target from
`nodes.agent_url` and dials it with the panel mTLS material in
`pki_material`; local harnesses may opt into plaintext with
`WEBMAIL_AGENT_GRPC_TEST_INSECURE=true`.

Goroutines:

- `node_events tailer` — polls `node_events` for `event_type LIKE
  'webmail.%'` rows, decodes them, and feeds `Consumer.ApplyBatch`.
  Cursor advances under a guarded UPDATE so concurrent webmail
  processes cannot roll the watermark backwards.
- `snapshotter` — periodically reads `webmail_index_seq` rows with
  `resync_requested_at` set, dials each agent via
  `AgentDAVService.Snapshot`, and merges records under the same
  seq lock the live consumer uses. Concurrency configurable via
  `WEBMAIL_INDEX_SNAPSHOT_CONCURRENCY` (default 4).

Both goroutines are no-ops under panel locality.

### New env vars (Phase 6.1)

- `WEBMAIL_AGENT_GRPC_TEST_INSECURE` — test-only plaintext gRPC
  dial mode for local harnesses. Production snapshot dials use
  `nodes.agent_url` plus panel mTLS material from `pki_material`;
  `WEBMAIL_AGENT_GRPC_URL` and `WEBMAIL_AGENT_GRPC_INSECURE_TLS`
  are rejected at startup.
- `WEBMAIL_METRICS_LISTEN` — webmail Prometheus listener address.
  Unset defaults to `:9177`. Empty values are rejected. Mounts
  `/metrics` and `/healthz`.
- `WEBMAIL_INDEX_TAILER_POLL_INTERVAL`,
  `WEBMAIL_INDEX_TAILER_SETTLE_WINDOW`,
  `WEBMAIL_INDEX_TAILER_BATCH_SIZE` — tailer tuning knobs. Defaults:
  `1s`, `2s`, and `500`; ranges: `100ms..1m`, `0..30s`, and
  `1..5000`.
- `WEBMAIL_INDEX_SNAPSHOT_POLL_INTERVAL`,
  `WEBMAIL_INDEX_SNAPSHOT_CONCURRENCY` — snapshotter tuning knobs.
  Defaults: `5s` and `4`; ranges: `1s..5m` and `1..16`.

### Prometheus gauges (Phase 6.1 C5)

The webmail metrics listener publishes:

- `webmail_composer_index_lag_seconds{kind,node_id,account_id}`
- `webmail_composer_index_last_seq{kind,node_id,account_id}`
- `webmail_index_tailer_cursor_lag_seconds{holder}`
- `webmail_composer_index_drops_total{reason}` (`account_not_found`,
  `metadata_malformed`, `node_id_mismatch`,
  `unsupported_resync_kind`, `tailer_decode_failed`)
- `webmail_agent_snapshot_pulls_total{kind,outcome}`
- `webmail_agent_draft_request_seconds{op}` (histogram, agent-side)
- `webmail_agent_draft_errors_total{reason}` (counter, agent-side)

Operators add the webmail target to the existing Prometheus scrape
config and reference the panel-ops Grafana board.

### Agent draft route (Phase 6.1 B2/B3)

Set `dav.draft.enabled: true` in `/etc/phpanel/agent.yaml` on every
node hosting the webmail draft path. Required keys:

```yaml
dav:
  enabled: true
  draft:
    enabled: true
    imap_host: localhost
    imap_port: 993
    imap_tls_server_name: mail.example.com
    imap_root_ca_file: /etc/phpanel/certs/host.crt
    imap_master_user: phpanel-webmail
    imap_timeout: 10s
    max_body_bytes: 52428800
```

The agent provisions the Dovecot master credential at boot
(`/etc/dovecot/master-users` + `/etc/dovecot/conf.d/95-phpanel-webmail-master.conf`).
Rotation:

```
sudo phpanel-agent-tool rotate-dovecot-master --user phpanel-webmail
```

Removal (when decommissioning the draft path):

```
sudo phpanel-agent-tool remove-dovecot-master --user phpanel-webmail
```

Both commands append a JSON audit line to
`/var/log/phpanel-agent/agent-tool-audit.log`.

### Maildir unblocker (Phase 6.1 B5)

The Phase 6 mail-home migration can leave a `Maildir.migrating/`
half-state. The unblocker resolves it without destroying mail:

```
sudo /usr/local/bin/phpanel-agent-tool unblock-maildir-migrating \
    --tenant <id> --mode dry-run

sudo /usr/local/bin/phpanel-agent-tool unblock-maildir-migrating \
    --tenant <id> --mode apply \
    --archive-root /var/lib/phpanel-agent/maildir-unblock
```

The archive root MUST live outside the tenant home so a tenant uid
bug cannot delete the rollback source. Audit log at
`/var/log/phpanel-agent/maildir-unblock.log`. Rollback uses the
`rsync -aHAX --numeric-ids` command printed at the end of the apply
run.

## Agent DAV install

The agent ships the in-process CalDAV/CardDAV daemon as part of
the standard `phpanel-agent` package. Provisioning is per-tenant
and rides on the existing Stage 0 mail-home unification.

### Tenant provisioning

Per-tenant DAV provisioning piggy-backs on the same provisioner
path that creates the mailbox. There is no separate `mail-dav`
system user: the DAV daemon runs as the agent's primary process
user and reads/writes inside `/home/<tenant>/.dav/` as the tenant
uid/gid resolved by `state.TenantIdentity`. The agent's
`EnsureDAVRoot` helper (Stage A3) lazily creates
`/home/<tenant>/.dav/{calendars,addressbooks,.meta}`,
`/home/<tenant>/.draft-blobs/`, and
`/home/<tenant>/.dav/recipient-history.ndjson` on the first DAV
verb that touches them. Mode is reconciled to 0700/0600 on every
existing tree; symlink components are rejected by `dav/store`'s
path safety layer.

Tenant uid/gid resolution flows through the Stage 0 path
documented in
`../../../../phpanel-server-agent/docs/phase-6-mail-home-preflight.md`:
the agent system provisioner persists `state.TenantIdentity`
(bbolt bucket `tenant_identity`) after `LookupUserIDs` succeeds,
the mail provisioner reads the same row to emit Dovecot
passwd-file uid/gid columns, and `EnsureDAVRoot` reads the same
row to chown the `.dav` tree. The DAV process writes as the
agent's primary process user; setuid switching per request and
POSIX ACLs are out of scope for v1 — every tenant directory is
mode 0700 owned by the tenant uid, and the agent process needs
read/write access in the tenant home (the default agent install
runs as root, which has that access; see Phase 7 for a
privilege-drop story).

Per Stage 0 mail-home unification: `Maildir` lives at
`/home/<tenant>/Maildir/<domain>/<local>/Maildir/` owned by the
tenant uid; Dovecot and Postfix resolve uid/gid/home from
per-mailbox passwd-file rows. The DAV tree shares the same home
and inherits the same Stage 0 cutover gate (the operator must
have completed Stage 0 dry-run + cutover on the agent host
before Phase 6 agent locality is supported).

### Listener + firewall

The agent DAV daemon listens on TCP `:8843` (default, configurable
via `dav.listen` in the agent's `agent.yaml`). The listener uses
the agent's host cert (`dav.cert_file` / `dav.key_file`, default
`/etc/phpanel/certs/host.crt` + `.key`). Both Apple Calendar /
DAVx5 external-DAV clients and the panel's DAV-over-panel proxy
talk to this port; the operator must open it on the host firewall
before any external DAV client can hit the agent directly.

Suggested firewall rules (nftables shape):

```
add rule inet filter input tcp dport 8843 accept
```

Or with `ufw`:

```
ufw allow 8843/tcp comment 'phpanel agent DAV'
```

### ACME cert for `dav.<agent-hostname>`

The DAV daemon serves under the agent's primary hostname by
default (whatever cert `dav.cert_file` resolves to). When external
DAV clients are added, the operator picks a stable DAV hostname
(`dav.<agent-hostname>`, e.g. `dav.node-01.example.com`) and
points it at the agent host. The existing agent ACME helper
(`internal/acme/`) issues a cert covering that name; the operator
points `dav.cert_file` / `dav.key_file` at the issued bundle and
restarts the agent.

For the bootstrap window the operator can leave
`WEBMAIL_AGENT_DAV_INSECURE_TLS=true` on the panel side and the
agent serving its self-signed host cert. External DAV clients
(Apple Calendar, DAVx5) refuse self-signed certs without an
explicit trust-store override, so the ACME cert is required for
end-to-end external-client coverage. The panel-side
DAV-over-panel proxy works with the self-signed cert when the
operator opts in.

### Apple Calendar / DAVx5 connection

Apple Calendar (macOS / iOS):

1. System Settings -> Internet Accounts -> Add Account -> Other ->
   Add CalDAV Account.
2. Account Type: Manual.
3. User Name: `mailbox@example.com`.
4. Password: the mailbox IMAP password.
5. Server Address: `dav.<agent-hostname>:8843` (no scheme).

Apple Calendar issues PROPFIND at `/.well-known/caldav`, follows
the redirect to `/dav/calendar/<escaped-mailbox>/`, and discovers
collections.

Apple Contacts: same flow, Add CardDAV Account, Server Address
`dav.<agent-hostname>:8843`. PROPFIND lands at
`/.well-known/carddav` and follows to
`/dav/contacts/<escaped-mailbox>/`.

DAVx5 (Android):

1. Add Account -> Login with URL and user name.
2. Base URL: `https://dav.<agent-hostname>:8843/`.
3. User name + Password: mailbox address + IMAP password.
4. After sync, the calendar and address book appear as system
   accounts editable by the stock Calendar / Contacts apps.

The DAV daemon uses the same Dovecot Basic-auth source of truth as
the Phase 4/5 panel-side handlers, but it has its own
per-(mailbox, remote IP) rate limiter on the agent. The panel-side
DAV/login limiter remains a separate per-IP limiter because those
requests terminate in the webmail server. Verification is via the
agent's `DoveadmVerifier`, which shells out to
`doveadm auth test <user> <password>`.

## Granular restore workflow

Phase 6 Stage E ships per-folder / per-vCard / per-event /
per-database / per-`public_html`-subtree restore from any
retained restic snapshot. The flow lives behind the admin SPA
under Admin -> Tenants -> `<tenant>` -> Backups -> Restore.

### REST endpoints (E3)

- `GET /api/admin/tenants/{id}/backups/snapshots` — returns the
  restic snapshot inventory for the tenant. SPA renders the
  date-selector dropdown from the response.
- `GET /api/admin/tenants/{id}/backups/snapshots/{snapshot_id}?path=<dir>`
  — returns the in-snapshot directory listing at `path` (or the
  snapshot root when empty). SPA expands subdirectories on demand
  by re-issuing this call with the new path.
- `POST /api/admin/tenants/{id}/backups/restore` — submits a
  granular restore job. Body:

  ```json
  {
    "snapshot_id": "abc123",
    "paths": ["/home/<tenant>/Maildir/example.com/alice/Maildir/cur/123"],
    "restore_kind": "RESTORE_KIND_MAILDIR_FOLDER",
    "mode": "RESTORE_MODE_STAGING"
  }
  ```

  `restore_kind` is one of
  `RESTORE_KIND_MAILDIR_FOLDER|RESTORE_KIND_VCARD|RESTORE_KIND_CALENDAR|RESTORE_KIND_DATABASE|RESTORE_KIND_SITE_FILES`.
  `mode` is `RESTORE_MODE_STAGING` or `RESTORE_MODE_OVERWRITE`.

### Admin SPA (E4)

The admin SPA's tree picker drives the three calls above:

1. The operator opens the panel admin UI, navigates to the
   tenant, and picks Restore.
2. The snapshot dropdown loads from `ListRestoreSnapshots`.
3. The tree picker expands subdirectories on demand from
   `BrowseRestoreSnapshot`.
4. The operator selects paths, picks restore-kind and mode,
   confirms, and the SPA POSTs to `RestoreBackupPaths`.

### Staging vs Overwrite

- **Staging mode (`RESTORE_MODE_STAGING`)** — the agent restores
  the selected paths under a per-job staging directory inside the
  tenant home (typically `/home/<tenant>/.restore/<job-id>/`).
  Original files are untouched. The operator manually moves
  restored data into place after verifying correctness. Staging
  is the default and the only mode the tenant-self-service surface
  exposes (admin restore-overwrite is hidden from non-admin
  roles).
- **Overwrite mode (`RESTORE_MODE_OVERWRITE`)** — the agent
  replaces the live paths in place. Required for full disaster
  recovery and large path sets where moving from staging would be
  prohibitive. Overwrite is destructive and irreversible without
  re-restoring from another snapshot.

### Overwrite suspends tenant + manual resume

Overwrite mode performs the suspend dance before calling the
agent:

1. Panel acquires the tenant maintenance lock.
2. Panel pushes `status=suspended` to the agent via the normal
   `ApplyChange` path.
3. Panel waits for desired-state convergence so the tenant's
   runtime, mail, and webmail surfaces stop mutating the home.
4. Panel calls the agent's `RestoreBackupPaths` RPC.

On success the tenant is left in `status=suspended` panel-side.
The agent has been told the same via `ApplyChange`. The operator
must explicitly resume via `POST /api/admin/accounts/{id}/activate`
after verifying the restore succeeded — Resume is intentionally
not automatic so a failed-but-not-detected restore cannot drift
into production. The `RestoreBackupPaths` response carries
`tenant_suspended: true` when this call performed the suspend
(false if the account was already suspended), letting the SPA
show a precise toast.

If the restore RPC itself fails after the suspend lands, the
tenant stays suspended and the operator decides whether to re-run
the restore or resume manually.

## Composer index resync primitives

The panel can mirror a search index of every tenant's address book
and recipient history into Postgres (`webmail_contact_index`,
`webmail_recipient_index`, `webmail_index_seq`; migrations
000089-000091). The composer's `Recipient/lookup` and
`Contact/query` read from this mirror under agent locality so the
SPA does not have to round-trip to the agent on every keystroke.

As of Phase 6.1, `cmd/server` starts the production `node_events`
tailer and `AgentDAVService.Snapshot` poller under agent locality.
The snapshotter resolves each node from `nodes.agent_url`, dials the
agent over mTLS with the panel certificate stored in `pki_material`,
and leaves panel locality on the legacy Phase 5 repositories. The
HTTP admin endpoint for manually requesting a resync is still a Phase
7 follow-up.

### Resync request paths in code

Two implemented paths can stamp `resync_requested_at`:

1. **Agent eviction events** — when the agent's `ControlService`
   outbox evicts a `webmail.*.changed` / `.deleted` event the
   panel never saw, the agent emits a
   `webmail.dav.resync_required` marker. The C1 consumer applies
   the marker by stamping `resync_requested_at` on every matching
   (node_id, account_id, kind) row in `webmail_index_seq`. The
   webmail `node_events` tailer hands those rows to
   `apps/webmail/internal/index/consumer.go`.
2. **Admin trigger** — the snapshotter exposes
   `Snapshotter.RequestResync(accountID, kinds)` which stamps
   `resync_requested_at` on the same seq rows. The HTTP admin
   handler that wires `Snapshotter.RequestResync` into the admin API
   is not yet shipped; Phase 7 will add that surface.

For now, targeted manual resync is still a one-shot operator tool:
construct a `Snapshotter` with `index.PGStore`, a real account
lookup, and a per-node snapshot client factory, call `RequestResync`,
then call `RunOnce`. Agent-emitted `webmail.dav.resync_required`
events are consumed automatically by the running tailer.

### Expected behaviour

When `Snapshotter.RunOnce` processes a resync request:

1. The puller opens a full `AgentDAVService.Snapshot` server-
   streaming RPC scoped to the row's `(tenant_id,
   mailbox_address, kind)` while the seq row is locked
   `FOR UPDATE`.
2. The puller drains every record into memory inside the
   transaction, validates each record's tenant_id metadata,
   replaces the matching projection rows, and stamps the highest
   seq the agent reported as the new `last_seq`.
3. On commit the puller clears `resync_requested_at` only after
   every record is written. A mid-stream error rolls the
   projection writes back and leaves seq + `resync_requested_at`
   in place so the next `RunOnce` retries.

### Verification

Verify that `webmail_index_seq.resync_requested_at` clears after a
successful `RunOnce`:

```
SELECT account_id, kind, last_seq, last_applied_at, resync_requested_at
FROM webmail_index_seq
WHERE account_id = '<uuid>'
ORDER BY kind;
```

`resync_requested_at` should be NULL on every row for the account
after the successful run. `last_seq` should match the highest
agent-side sequence the snapshot reported. The puller emits a
per-pull slog record at `info` level on success; failures are `warn`
records with messages beginning `webmail snapshot`. Grep for
`webmail snapshot pull` to find the successful per-account row.

Composer search staleness is bounded by the running tailer plus
snapshot poller. The F3 harness pins the worker budget: P50 sync lag
<= 500 ms and P99 <= 5 s.

## Migration runbook — pre-Phase-7 locality flip

Phase 6 shipped a panel-wide locality flag before Phase 7 made
agent locality mandatory. In those builds, the preflight refused
to boot when agent locality was selected and any of the ten legacy
webmail tables held rows for any tenant, so flipping an existing
deployment with active Phase 4/5 data required zeroing those
tables first.

There are two paths.

### Path A — fresh tenants only (recommended for v1)

The intended Phase 6 rollout shape:

1. Stand up a new panel + agent pair with agent locality from day
   one. The agent serves DAV on `:8843`, the panel serves the
   DAV-over-panel proxy, the ten legacy tables stay empty by
   construction.
2. Onboard new tenants directly; their address books, calendars,
   contacts, drafts, and recipient history land on the agent.
3. Existing panel-locality deployments stay on `panel` until
   either Path B ships or the operator accepts data loss for the
   ten legacy tables (e.g. a test deployment with no real
   tenant data).

### Path B — one-shot panel -> agent data migration (Phase 7)

A one-shot panel-Postgres -> agent-DAV data migrator is **not
shipped** in Phase 6. The Phase 7 follow-up will read every row
from each of the ten legacy tables, push the canonical bodies
to the agent via the DAV HTTP write surfaces (calendars, address
books, contacts, drafts), zero out the panel rows under the same
transaction, and only then unblock the locality flip.

Until that migrator lands, the operator's only options for a
deployment with real Phase 4/5 data are:

- Export the data via the existing tenant CalDAV/CardDAV
  surfaces (`/dav/calendar/...`, `/dav/contacts/...`) into a
  third-party DAV client, point the same client at the agent
  after the flip, and re-import — manual, tenant-by-tenant,
  not production-scale.
- Drop the legacy tables (`TRUNCATE` the ten tables listed
  above) and accept data loss for calendar / contacts /
  drafts / recipient history. Mail Maildir is unaffected
  (it lives on disk).

Neither option is appropriate for an existing production
panel. The Phase 7 migrator is the real answer; flag this in
the deployment runbook for any operator who asks about
migrating panel locality to agent.

When the preflight fails the panel logs the per-table row
counts:

```
boot: webmail storage-locality preflight failed: locality=agent
but legacy tables hold rows: webmail_contact=42 webmail_event=17 ...
```

The operator zeroes the listed tables (Path B migrator, or
manual `TRUNCATE` with data loss) and reboots the panel.

## Rollback to panel locality

This section applies only to pre-Phase-7 binaries. Phase 7 removes
the panel-locality code and legacy tables, so setting the old
locality flag no longer restores the Phase 4/5 Postgres-backed
store.

In pre-Phase-7 builds, the flip is binary-compatible in the
rollback direction. When the agent DAV daemon fails to come up
(cert issue, port collision, Dovecot auth broken) the operator can
flip the panel back to panel locality without data loss:

1. Set `WEBMAIL_STORAGE_LOCALITY=panel` explicitly in the panel's
   `webmail.env`. In those builds, leaving it unset selects agent
   locality.
2. Optionally clear `WEBMAIL_AGENT_DAV_URL` -- it is ignored under
   panel locality.
3. Restart the panel.

The panel reverts to the Phase 4/5 Postgres-backed CalDAV /
CardDAV backends. Any data the tenant wrote on the agent
between the flip and the rollback stays on disk under
`/home/<tenant>/.dav/` and `/home/<tenant>/.draft-blobs/`; the
panel-side Postgres tables are unchanged from whatever they
held before the original flip. The next attempt at agent
locality (after fixing the original cause) picks up the same
agent-side data. The snapshotter can rebuild the search index from
the agent, and DAV clients reconnect to the agent on `:8843` with no
data loss.

The one-way trip is panel -> agent without a data migrator
(Path B above). The agent -> panel rollback works because
panel locality reads from the panel-Postgres tables directly
and ignores the agent-side `/home/<tenant>/.dav/` tree.

Note that recipient-history learning on the agent (Stage C4)
appends to `/home/<tenant>/.dav/recipient-history.ndjson`
regardless of locality. After a rollback, panel locality reads from
`webmail_recipient_history` (Postgres) and the agent-side ndjson
file becomes dormant until the next flip back to agent.

## Test surface

- `apps/webmail/internal/config/...` — config preflight + storage
  locality parsing + agent DAV URL validation.
- `apps/webmail/internal/davclient/...` — DAV client with
  per-request credential injection + header stripping.
- `apps/webmail/internal/http/proxy/dav*` — DAV-over-panel
  reverse proxy with G4 canary acceptance.
- `apps/webmail/internal/caldav/...` and
  `apps/webmail/internal/carddav/...` — `AgentBackend` for both
  surfaces; the Phase 4/5 panel-Postgres backends still gate the
  panel locality path.
- `apps/webmail/internal/index/...` — C1 event consumer + C2
  snapshot puller + per-account seq cursor + `RequestResync`
  library entry point. Production server wiring is still pending.
- `apps/webmail/internal/domain/draft/...` — Draft/get +
  Draft/set route to the agent under agent locality.
- `apps/webmail/test/dav-locality/evidence/` — operator-side
  live-client interop matrix (Apple Calendar / Contacts / Mail,
  Thunderbird, DAVx5, panel-running + panel-stopped). Not a CI
  gate; see the directory's README for the capture workflow and
  `signoff.txt` for the operator sign-off template.
- `apps/webmail/test/index-sync/` — F3 sync-lag perf budget
  (100 mailboxes x 10 writes/min for 5 minutes; P50 <= 500 ms,
  P99 <= 5 s).

Agent-side coverage lives in the sibling `phpanel-server-agent`
repo under `internal/dav/...` and `test/dav/`.
