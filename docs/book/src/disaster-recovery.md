# Disaster recovery runbooks

This page is the operator playbook for rebuilding after a loss. It ties
together the individual backup mechanisms into three concrete recovery
scenarios: a lost panel node, a lost agent node, and a single damaged
tenant.

## What is backed up where

| Data | Backup | Restore tool |
|------|--------|--------------|
| Panel control-plane Postgres (accounts, PKI, nodes, DNS, alerts) | `phpanelctl backup-panel-db` to restic (daily timer on bare-VM installs) | `phpanelctl restore-panel-db` |
| Agent control state (`/var/lib/phpanel/agent.state`: agent id, cached desired state, database credentials, fleet config, ACME accounts, outbox) | periodic `agent.state.snapshot` sidecar | `phpanel-agent-tool restore-state` |
| Tenant files (`/home/<user>`, incl. `Maildir`) and tenant databases | per-tenant restic snapshots via the agent | panel restore action (whole-tenant or granular) |

These facts shape every procedure below:

- The panel owns account metadata and can re-emit most desired state, but
  an agent reconnect does not rebuild a missing `agent.state` by itself.
  Restore the state snapshot when it exists. If the state snapshot is
  gone, re-bootstrap, push config from the panel, and re-enter any
  credentials that were never stored in the panel. Tenant database
  restore needs database entries in the agent's desired-state cache.
- Plaintext operational secrets are not in the panel-db backup.
  `ENCRYPTION_KEY` decrypts the panel's PKI and credential columns;
  `JWT_SECRET`, the restic repository URL, and the restic password gate
  everything else. Store them out of band (a password manager or sealed
  secret). Without `ENCRYPTION_KEY`, encrypted columns in the restored
  database are unreadable.

## Before you need it: verify backups

A backup you have never restored is a guess. On a schedule (a daily
systemd timer or cron entry):

```sh
phpanelctl verify-panel-db-backup
```

This runs `restic check` and test-restores the newest panel-db snapshot
into a throwaway database, so repository rot or an unrestorable dump is
caught while there is still time to fix it, not during an outage. See
[Panel Database Backup](panel-db-backup.md#verifying-backups).

## Scenario 1: panel-node restore

The panel host is lost. Tenant nodes keep serving traffic while it is
down, but no control-plane operations (provisioning, billing, cert
issuance) work until it is back.

1. Provision a fresh host. Install the panel binary, `restic`, and
   Postgres. Create an empty database matching `DATABASE_URL`; the
   connecting role must be allowed to drop and recreate objects.
2. Put the original secrets back in the panel environment:
   `ENCRYPTION_KEY`, `JWT_SECRET`, `RESTIC_REPOSITORY`,
   `RESTIC_PASSWORD` (or `RESTIC_PASSWORD_FILE`), and the `AWS_*` S3
   variables. Using the wrong `ENCRYPTION_KEY` leaves every PKI and
   credential column undecryptable. If the snapshot was taken during an
   `ENCRYPTION_KEY` rotation, restore `ENCRYPTION_KEY_PREVIOUS` too until
   the old-key rows have been rewritten. See [Secret Rotation](secret-rotation.md).
3. With the panel binary stopped, restore the database:

   ```sh
   phpanelctl list-panel-db-backups
   phpanelctl restore-panel-db --snapshot <id>
   ```

4. If the restored snapshot predates a node revocation, re-apply it before
   the panel accepts agent traffic:

   ```sh
   phpanelctl revoke <node-id>
   ```

   If it predates an agent's cert renewal, the row holds the fingerprint of
   the leaf that agent replaced, and the panel refuses the agent's current
   leaf. Redeploy and re-bootstrap each such node (see
   [Operator Guide](operator-guide.md#bootstrap-succeeded-on-the-agent-but-failed-on-the-panel))
   so the panel records its current identity again.

5. Start the panel. Confirm control-plane health against a known-good
   node:

   ```sh
   phpanelctl verify-control-plane --node-id <node-id> --require-event none
   ```

6. Agents whose local cert files survived reconnect over mTLS using their
   existing certs (the CA was restored with the database) and resume
   heartbeating. No agent re-bootstrap is required for those nodes as
   long as the CA material was in the restored snapshot.

## Scenario 2: agent-node restore

A hosting node is lost. Its tenants are down until it (or a replacement)
is back.

There are two paths depending on whether the host's disk survived:

- **Replacement host (disk lost).** Provision a new host and install the
  agent. Re-bootstrap it against the panel (`phpanelctl issue-token
  <node-id>`, then `phpanelctl bootstrap <node-id> --token <plaintext>`).
  Use the admin node **Push config** action to re-emit panel-persisted
  desired state and reprovision tenant shells. Replayed creation events do
  not fire webhooks. New changes made during replay, such as DNS updates,
  still fire their usual webhooks. Push config preflights all
  resource lists, tenant limits and complete domain payloads before sending;
  a preflight failure sends nothing. Resource replay then revalidates current
  state and waits for delivery. A later read or delivery failure stops the
  replay and reports an error; already applied changes remain, so correct
  the failure and run it again. It does not
  rebuild database desired state, because the panel does not persist
  database-owner or database-user plaintext passwords. If no usable
  `agent.state.snapshot` exists, restore tenant files from their
  per-tenant snapshots, then reconstruct database entries and credentials
  through an operator or engineering path before running database restore
  validation.
- **Same host, state corrupted.** If only `/var/lib/phpanel/agent.state`
  is damaged, restore it from its snapshot instead of re-bootstrapping:

  ```sh
  systemctl stop phpanel-agent
  phpanel-agent-tool restore-state --from /var/lib/phpanel/agent.state.snapshot
  systemctl start phpanel-agent
  ```

  The restore refuses to run while the agent holds the state lock, keeps
  the previous file at `agent.state.replaced`, and installs the snapshot
  atomically. After restart, use **Push config** if the restored snapshot
  may be missing panel mutations that happened after it was taken. Full
  detail is in the agent's own "Backups and Restore Recovery" guide.

Tenant mailboxes live under
`/home/<user>/Maildir/<domain>/<local>/Maildir`, so they are covered by
the same per-tenant `/home` snapshot as the rest of the tenant's files.

## Scenario 3: partial tenant restore

A single account's files or databases are damaged, lost, or need
rolling back. The rest of the fleet is healthy.

1. Confirm the panel restore view can list the target snapshot. If the
   node cannot reach the restic repository or rejects the passphrase, fix
   that before starting the restore window.
2. Suspend the account from the panel so nothing writes during the
   restore.
3. Use the panel restore action for that account. Two shapes are
   available: a whole-tenant rollback, and a granular "browse and
   restore" that restores only chosen paths (optionally into a staging
   tree to diff before promoting). The agent refuses an overwrite
   restore unless the tenant is suspended.
4. Keep the account suspended until `/home/<user>` and every listed
   database have been checked. If a step fails, follow the step-by-step
   failure recovery in the agent's backup guide (it identifies the
   failed stage from the node event feed) before retrying.
5. Resume the account from the panel once files, database content, and
   runtime health check out.

## After any restore

- Re-run `phpanelctl verify-control-plane --node-id <node-id>
  --require-event none` and a tenant smoke (`phpanelctl web-runtime-smoke
  --account-id <account-id> --url <base-url>`, `phpanelctl
  database-app-smoke --account-id <account-id> --engine mariadb`, or
  `phpanelctl mail-smoke-fixture --domain-id <domain-id>`) to confirm the
  recovered surface actually works.
- If a secret was exposed during the incident, rotate it. See
  [Secret Rotation](secret-rotation.md).
