# `phpanelctl`

`phpanelctl` is the panel-side operator CLI. It lives at `core/cmd/phpanelctl/`, ships as the `bin/phpanelctl` binary, and reads the same environment as the panel binary (`DATABASE_URL`, `ENCRYPTION_KEY`).

It covers the mTLS bootstrap flow, post-bootstrap mTLS verification, release
smoke checks, encryption-key rotation, and operator-driven account migration
between nodes.

## Commands

### `info`

Print the root CA fingerprint, not-after, and subject.

```bash
phpanelctl info
# CA fingerprint : sha256:7c4f...ae2b
# CA not-after   : 2036-04-21T10:55:00Z
# CA subject     : PHPanel Root CA
```

Useful when the on-host operator needs the fingerprint for a replacement install.

### `issue-token <node-id>`

Mint a single-use bootstrap token for a node. The CLI prints the plaintext token, the CA fingerprint, and the YAML snippet the agent needs.

```bash
phpanelctl issue-token 00000000-0000-0000-0000-000000000000
# Bootstrap token issued for node ... (expires in 15m0s).
#
# Paste these two values into the agent's config (usually /etc/phpanel/agent.yaml):
#
# bootstrap:
#   token: "a9...f1"
#   core_ca_fingerprint: "sha256:7c4f...ae2b"
#
# Then start the agent and run:
#   phpanelctl bootstrap <id> --token <token>
```

Re-running `issue-token` against the same node invalidates any prior pending token.

### `bootstrap <node-id> --token <plaintext>`

Run the panel side of the handshake. Dials the agent at its configured `agent_url`, walks `Initiate → sign CSR → Finalize`, marks the node bootstrapped, consumes the token.

```bash
phpanelctl bootstrap 00000000-0000-0000-0000-000000000000 --token a9...f1
# INFO bootstrap complete node_id=...
```

Retryable in several failure modes:

- **Token wrong**: agent returns `Unauthenticated`; the panel preserves the token.
- **CA fingerprint wrong**: same — correct the agent config and rerun.
- **Network error before `Finalize`**: token preserved, rerun.
- **`Finalize` succeeded but panel post-processing failed**: the CLI surfaces "already finalized but panel has no record" with recovery instructions.
- **Retry after a clean prior success**: no-op. The CLI prints "bootstrap: already completed, no action".

See the [Operator Guide](operator-guide.md) for the full walkthrough.

### `verify-agent-mtls <node-id>`

Dial an already-bootstrapped agent with the panel's mTLS client certificate and
run `ListResources`. This is the release-smoke check that proves bootstrap left
the normal panel-to-agent channel usable, not just that the one-time bootstrap
token was consumed.

```bash
phpanelctl verify-agent-mtls 00000000-0000-0000-0000-000000000000
# Node ... mTLS verified via ListResources (3 resources)
```

### `verify-control-plane --node-id <node-id> [--heartbeat-window 5m] [--require-event cert_renewed] [--event-since 24h]`

Verify the control-plane signals that must be healthy after bootstrap and cert
renewal: the node is marked bootstrapped, certificate metadata is persisted, the
latest heartbeat is fresh, the normal panel-to-agent mTLS channel can run
`ListResources`, and the requested node event has drained into `node_events`.
`mailbox_usage` reports leave no `node_events` row; for that type the check
requires a live mailbox under a live domain and account on the node whose row
was updated in the window. This is an activity heuristic, not proof of report
delivery: creation, password changes, and other mailbox edits also update
`updated_at`. No report-specific timestamp or receipt is stored. For release
evidence, also record a controlled `used_mb` change across a reporter cycle,
without mailbox edits or mailbox cleanup requests during that observation.
Use `--require-event none` only for a host smoke that does not exercise renewal
or event delivery.

```bash
phpanelctl verify-control-plane --node-id 00000000-0000-0000-0000-000000000000
# event: cert_renewed seen within 24h0m0s (1 row(s))
# heartbeat: received_at=... agent_version=...
# certificate: fingerprint=... not_after=... issued_at=...
# mTLS: ListResources returned 3 resources
# control-plane verification complete
```

### `tenant-lifecycle-smoke --node-id <node-id> [--owner-id <user-id>] [--plan-id <plan-id>] [--yes]`

Create a disposable account on a bootstrapped node, push an account update,
suspend it, activate it, terminate it, and verify each agent-visible state over
the normal mTLS resource API. If `--plan-id` is omitted, the command creates a
temporary smoke plan and removes it after the tenant is terminated. If
`--owner-id` is omitted, the first active owner user is used.

```bash
phpanelctl tenant-lifecycle-smoke --node-id 00000000-0000-0000-0000-000000000000 --yes
# create: account ... active on node ...
# update: account ... pushed
# suspend: account ... suspended
# activate: account ... active
# terminate: account ... removed from agent
# tenant lifecycle smoke complete
```

### `file-app-smoke --account-id <account-id> [--path <basename>]`

Exercise the file-manager agent backend for an existing active account. The
command writes a disposable hidden file in the tenant home, verifies it with
stat, root browse, read, and search operations, then deletes it. `--path` is
limited to a single basename so the smoke cannot target arbitrary tenant paths.

```bash
phpanelctl file-app-smoke --account-id 11111111-1111-1111-1111-111111111111
# write: .phpanel-file-smoke-...txt (98 bytes)
# stat: .phpanel-file-smoke-...txt size=98
# browse: root returned 3 entries
# read: 98 bytes verified
# search: found .phpanel-file-smoke-...txt
# delete: removed .phpanel-file-smoke-...txt
# file app smoke complete
```

### `web-runtime-smoke --account-id <account-id> --url <base-url> [--path <basename>]`

Write a disposable PHP probe in the account's active domain document root,
fetch it through the tenant vhost, verify PHP execution, then remove it. The
default name is `phpanel-web-runtime-<uuid>.php`. Custom names must be single
basenames ending in `.php` and cannot start with a dot because tenant vhosts
deny dotfiles. Use `--host-header <domain>` when the URL points at a local IP.

### `database-app-smoke --account-id <account-id> [--engine mariadb] [--name-prefix phsmoke]`

Create a disposable tenant database and user through the same panel event path
used by Account -> Databases, verify db-manager-style agent RPCs, and delete
the database again. Run it once for each engine that must be covered in the
release matrix, typically `mariadb` and `postgresql`.

```bash
phpanelctl database-app-smoke --account-id 11111111-1111-1111-1111-111111111111 --engine mariadb
# create: database phsmoke... (mariadb)
# list: database phsmoke... visible to db-manager
# execute: created table phpanel_smoke
# execute: selected inserted row
# tables: found phpanel_smoke
# columns: id and note present
# table-data: inserted row visible
# execute: dropped table phpanel_smoke
# delete: database phsmoke... removed
# database app smoke complete
```

### `runtime-switch-smoke --account-id <account-id> --runtime <name> --version <version>`

Switch an active validation account to a target runtime through the normal
account update event, verify the agent-visible tenant runtime, and restore the
original runtime. The command refuses to run when the target runtime is not in
the panel catalog, is not available on the account's node labels, or already
matches the account. When the node reports installed runtimes, both the target
and original runtime must be installed before the command changes the account.
Nodes without runtime capability reports keep the account API's catalog-only
validation. Each step waits for the agent to apply the change and
fails when the agent rejects it, for example a runtime version the node cannot
install. Restoration also runs after a failed switch, with a separate timeout,
and verifies the original runtime on the agent. A restoration failure is
reported alongside the switch error; check the account before continuing.

```bash
phpanelctl runtime-switch-smoke --account-id 11111111-1111-1111-1111-111111111111 --runtime php --version 8.3
# switch: account ... now uses php/8.3 on agent
# restore: account ... restored to php/8.5
# runtime switch smoke complete
```

### `domain-dns-ssl-smoke --domain-id <domain-id> --dns-node-id <node-id> [--require-dns=true] [--require-ssl=true]`

Verify an existing validation domain. The command checks the panel domain row,
the hosting agent's domain desired state, current SSL metadata, and the DNS
node's `ZoneHealth` view for the zone. Set `--require-dns=false` or
`--require-ssl=false` only for a narrower custom release run.

```bash
phpanelctl domain-dns-ssl-smoke --domain-id 33333333-3333-3333-3333-333333333333 --dns-node-id 22222222-2222-2222-2222-222222222222
# domain: example.com visible on hosting node ...
# ssl: mode=acme issuer=... expires_at=...
# dns: zone=example.com type=primary serial=2026051001
# domain DNS SSL smoke complete
```

### `mail-smoke-fixture --domain-id <domain-id> [--local-part <name>] [--password <password>] [--env-file <path>]`

Create or reset a disposable mailbox and print the environment variables used
by the mail, DNS, mailbox-usage, and webmail smoke checks. Pass `--env-file` to
write only the shell exports to an owner-readable file; this keeps the mailbox
password out of terminal transcripts and is the preferred form for release
evidence runs.

```bash
phpanelctl mail-smoke-fixture \
  --domain-id 33333333-3333-3333-3333-333333333333 \
  --env-file /tmp/phpanel-mail-smoke.env
. /tmp/phpanel-mail-smoke.env
```

An existing destination is replaced atomically and the resulting file mode is
`0600`. Remove the file after the smoke run.

### `revoke <node-id>`

Mark a node's mTLS cert as revoked. The panel's gRPC server refuses subsequent inbound mTLS handshakes whose client-cert CN matches the node id (`VerifyPeerCertificate` queries the indexed `nodes.revoked_at` column on every handshake). Existing in-flight connections are **not** torn down; the next reconnection is gated.

```bash
phpanelctl revoke 00000000-0000-0000-0000-000000000000
# INFO node revoked node_id=...
```

Idempotent: revoking an already-revoked node updates the timestamp (so audit reflects the most recent operator action) but does not error.

### `unrevoke <node-id>`

Clear the `revoked_at` column. The agent's recorded cert is still trusted, so the next reconnection succeeds without a re-bootstrap. Use this when revocation was a mistake or recovery completed.

```bash
phpanelctl unrevoke 00000000-0000-0000-0000-000000000000
# INFO node unrevoked node_id=...
```

Full CRL / OCSP is intentionally out of scope for a single-panel single-CA fleet; the `revoked_at` column is the authoritative source and the `VerifyPeerCertificate` hook is the only enforcement point.

### `rotate-encryption-key --old-key <hex64> --new-key <hex64>`

Re-encrypt every column protected by `ENCRYPTION_KEY` under a new key; [Secret Rotation](secret-rotation.md#effect) lists them. The pass runs inside a single serializable transaction with `FOR UPDATE` on every row, so either everything flips to the new key or nothing does.

```bash
phpanelctl rotate-encryption-key --old-key "$OLD" --new-key "$NEW"
# About to re-encrypt every protected column in the database.
# The panel binary MUST be stopped right now. Continue? [y/N] y
# Rotation complete. Row counts:
#   pki_material:      2 row(s)
#   providers:         3 row(s)
#   alert_channels:    1 row(s)
#   app_connections:   0 row(s)
```

Pass `--yes` to skip the confirmation prompt (for non-interactive runs from a wrapper script).

The tool refuses to proceed if the `ENCRYPTION_KEY` env var is set and does not match `--old-key`, on the assumption the operator is about to rotate against the wrong database. **The panel must be stopped before this runs** — concurrent panel writes during rotation become unreadable after cutover. See [Secret Rotation](secret-rotation.md) for the full runbook including the pre-flight backup, env-file update, and post-rotation smoke tests.

### `audit-webmail-migration [--json]`

Read-only pre-deploy check for the webmail storage-locality migration. The
Phase 7-A migrations drop the legacy panel-Postgres webmail tables, guarded by
an inlined preflight that fails the deploy if any non-deleted mailbox still
holds legacy rows without a complete `webmail_migration_ledger` entry for all
seven kinds (or whose account has no `node_id`). This command runs the same check
without writing anything, so the blocking mailboxes can be found and migrated
before the deploy rather than via a failed migration.

```bash
phpanelctl audit-webmail-migration
# audit-webmail-migration
#   legacy tables present : webmail_contact, webmail_calendar
#   mailboxes with legacy : 12
#   ready (all complete)  : 10
#   blocking the drops    : 2
#   - alice@example.com (account_id=..., email_account_id=...)
#       kind calendar not migrated (ledger status running, completed_at <missing>)
#   result: NOT ready; assign node_id for no-node accounts, then migrate ledger blockers
```

It exits non-zero when any mailbox would block the drops, so a deploy script can
gate on it. When no legacy tables remain it reports the drops are satisfied and
exits zero. For one listed mailbox, run:

```bash
phpanelctl migrate-webmail-tenant --tenant <account_id> \
  --email-account <email_account_id> --apply
```

Use `--all-active --apply` for the tenant's active mailboxes. If a blocker says
the account has no `node_id`, assign the account to a node or delete the legacy
rows before running the migrator. Re-run the audit and migrate any listed
non-deleted mailbox by ID until it is clean. See
[Webmail](webmail.md#storage-locality-migration).

### `migrate-account <account-id> --to-node <node-id> [--yes]`

Move a tenant account to another node using the panel backup/restore workflow.
The source and destination nodes must both have enabled backup configs pointing
at the same restic repository and passphrase.

```bash
phpanelctl migrate-account 11111111-1111-1111-1111-111111111111 --to-node 22222222-2222-2222-2222-222222222222
# Account ... migrated:
#   migration: ...
#   source:    ...
#   dest:      ... (node-name)
#   backup:    ...
```

The command records `account_migrations` status, suspends the account, takes a
fresh source snapshot, provisions the destination tenant, restores the snapshot
there, reactivates if the account started active, and deprovisions the source
tenant. If a step before the source delete fails, the service deletes the
destination copy, rolls the panel pointer back to the source, reactivates the
account if it started active, and marks the migration failed with the phase and
error.

The command runs the move in the foreground for up to 12 hours and waits for
each agent update before it moves on, so it does not exit with updates still in
flight. Rejected updates fail the command. A source deletion failure leaves
the destination in place; inspect the source before retrying. Rollback errors
are recorded alongside the original failure. Ctrl-C cancels the move and
still rolls it back before the command returns. It refuses an account that
already has a migration running, whether started here or from the admin API.

### `backup-panel-db`

Back up the panel's own Postgres database to the restic repository. Safe to run
on a live panel. With `PANEL_BACKUP_KEEP_DAILY` set it then applies that
retention to panel-db snapshots. See [Panel Database Backup](panel-db-backup.md)
for the full guide, the required `RESTIC_*` / `AWS_*` environment, and the daily
timer the bare-VM installer enables.

```bash
phpanelctl backup-panel-db
```

### `list-panel-db-backups`

List the `scope=panel-node` snapshots in the restic repository.

### `restore-panel-db --snapshot <id> [--yes]`

Restore the panel database from a snapshot. Destructive (`pg_restore --clean`),
so the panel binary must be stopped first; the command prompts unless `--yes` is
passed.

```bash
systemctl stop phpanel
phpanelctl restore-panel-db --snapshot 9f3c1a2b --yes
systemctl start phpanel
```

### `verify-panel-db-backup`

Prove the latest panel-db backup is restorable: `restic check` plus a test
restore of the newest snapshot into a throwaway database that is dropped
afterwards. Never touches the live panel database, so it is safe to run on a
schedule. The connecting role must be allowed to `CREATE DATABASE`. See
[Panel Database Backup](panel-db-backup.md#verifying-backups).

### `import-cpanel --archive <cpmove-USER.tar.gz> [--apply --reseller-id <uuid>] [--transfer-data] [--node-id <uuid>] [--plan-id <uuid>] [--json]`

Without `--apply` or `--transfer-data` this is read-only: it parses the archive
and prints the migration plan (account, domains with document roots, databases and database
users, mailboxes with quotas, forwarders, DNS zones) without touching the panel
database or an agent.

With `--apply` it creates the account and its resources — addon/parked domains,
subdomains, databases, database users, mailboxes, forwarders, and the BIND zone's
DNS records (panel-managed records such as SOA, apex NS, MX, SPF, DKIM, DMARC,
`mail.<domain>`, and `_acme-challenge` are skipped) — and emits the agent push
events so the owning node provisions them. `--reseller-id` (the
owning operator) is required; `--node-id` pins the host (auto-placed otherwise)
and `--plan-id` assigns a plan. It is idempotent on a per-resource basis and
refuses to touch a pre-existing account of the same username or active domains
owned by another account. cPanel password hashes are not portable, so it
generates fresh account/database/mailbox passwords and prints them once —
capture them. Database credentials use the database name as the generated owner
username. Every domain it creates is verified as owned by the account, so its
mail works at once. Forwarders with non-address cPanel targets are skipped with warnings.

`--transfer-data` uploads the archive once to the account's node. The node
extracts document roots, imports MySQL and PostgreSQL dumps, and repacks each
provisioned mailbox's Maildir locally. Dumps are streamed into database clients
and have no unary RPC size limit. Run it with `--apply`, or on its own after
provisioning: it resolves the account by the archive's username and refuses
accounts without a hosting node. A transfer-only retry retrieves the current
database credentials from that node without reprovisioning or resetting them.

Ambiguous or unmatched dump paths fail parsing. Uploads must match their
declared size and the node's acknowledgement. Failed resources and unmatched
document roots cause a nonzero exit status; partial progress remains in the
transfer result if the stream breaks. When
`--apply --transfer-data --json` are used together, output is a
single JSON object with `import` and `transfer` fields. Otherwise `--json` emits
the plan, the apply result, or the transfer result as JSON. See the
[cPanel Migration Assistant](cpanel-migration.md#inspect-a-cpanel-archive).

## Environment

- `DATABASE_URL` — the same connection string the panel uses.
- `ENCRYPTION_KEY` — the 32-byte hex key protecting PKI private keys. Without it, `phpanelctl info` and `issue-token` both error out.
- `RESTIC_REPOSITORY` / `RESTIC_PASSWORD` (or `RESTIC_PASSWORD_FILE`) and the `AWS_*` S3 variables — required by the `*-panel-db` commands. See [Panel Database Backup](panel-db-backup.md).

The CLI never writes logs to disk; everything is stdout/stderr.

## Exit codes

- `0` — success.
- `1` — operational failure (token mismatch, agent unreachable, DB error).
- `2` — argument or usage error (missing `--token`, unknown subcommand).
