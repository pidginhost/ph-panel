# Panel database backup and restore

The per-tenant backup system snapshots tenant data on hosting nodes through the agent. It does not cover the panel's own Postgres database, which holds the control plane: accounts, nodes, PKI, DNS, alert rules, and every other panel-owned row. If that database is lost, restoring tenant snapshots is not enough to bring the panel back.

`phpanelctl` backs up and restores the panel database directly with `pg_dump`/`pg_restore` and stores the dump in a restic repository, using the same repository layout and credentials as the per-tenant backups. Panel-db snapshots carry the `scope=panel-node` tag so they are easy to tell apart from tenant snapshots in a shared repository.

## Configuration

The panel-db commands read the panel database connection from `DATABASE_URL` (the same value the panel binary uses) and the restic target from the standard restic environment variables:

| Variable | Purpose |
|----------|---------|
| `DATABASE_URL` | Panel Postgres DSN, for example `postgres://phpanel:pw@db:5432/phpanel?sslmode=require`. |
| `RESTIC_REPOSITORY` | Restic repository. Local path, `sftp:...`, or `s3:...`. |
| `RESTIC_PASSWORD` | Repository passphrase. `RESTIC_PASSWORD_FILE` is also accepted. |
| `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` | S3 credentials, when the repository is an `s3:` repo. |
| `AWS_DEFAULT_REGION` / `AWS_S3_ENDPOINT` | S3 region and endpoint for non-AWS S3-compatible stores. |
| `PANEL_BACKUP_STAGE_DIR` | Where the plaintext dump is staged before restic ingests it. Defaults to `/var/lib/phpanel/panel-backup-stage`. The dump is removed as soon as the run finishes. |
| `PANEL_BACKUP_KEEP_DAILY` | Retention: after a successful backup, keep the newest panel-db snapshot of each of the last N days that have one, and prune the rest. Unset or `0` keeps every snapshot. |

The connection password and the restic passphrase are passed to `pg_dump`/`pg_restore`/`restic` through the process environment, never on the command line, so they do not show up in `/proc/<pid>/cmdline` or process listings.

`pg_dump` and `pg_restore` from a matching Postgres major version, and `restic`, must be on `PATH`.

## Taking a backup

Safe to run against a live panel:

```sh
phpanelctl backup-panel-db
```

The command initialises the restic repository on first use, dumps the panel database in restic's custom archive format, stores it, and prints the snapshot id, byte count, and dump SHA-256:

```
panel db backup complete
  snapshot : 9f3c1a2b
  bytes    : 4194304
  sha256   : 5e88...
  dump     : panel-db-phpanel.dump
```

With `PANEL_BACKUP_KEEP_DAILY` set, the same run then forgets older panel-db snapshots and prunes the repository. Retention selects only `scope=panel-node` snapshots for the current host and database, leaving other panels and tenant snapshots alone. A database name containing a comma is rejected for retention because it cannot identify one database tag. Prune locks the repository exclusively, which makes a concurrent tenant backup into the same repository fail, so give the panel database its own repository. If retention fails, the command exits non-zero after reporting the stored snapshot.

## Scheduled backups

The bare-VM installer (`deploy/bare-vm/install.sh`) enables `phpanel-panel-db-backup.timer`, which runs `backup-panel-db` daily as the `phpanel` user. The unit reads `/etc/phpanel/env`, then `/etc/phpanel/operator.env`, then `/etc/phpanel/panel-backup.env`. This keeps the database connection aligned with the panel while letting backup-specific settings take precedence.

The installer writes `/etc/phpanel/panel-backup.env` (mode 0600) once, with a repository under `/var/lib/phpanel/panel-db-backups`, a generated `RESTIC_PASSWORD`, and `PANEL_BACKUP_KEEP_DAILY=14`. Reruns never overwrite it. That default repository lives on the panel host and is lost with it: point `RESTIC_REPOSITORY` at off-host storage and keep a copy of `RESTIC_PASSWORD` out of band, because no snapshot restores without it.

Check the last run with `systemctl status phpanel-panel-db-backup.service` or `journalctl -u phpanel-panel-db-backup.service`.

## Listing snapshots

```sh
phpanelctl list-panel-db-backups
```

```
SNAPSHOT      TIME
9f3c1a2b      2026-06-03T01:00:00Z
7a1b9c8d      2026-06-02T01:00:00Z
```

## Restoring

Restore drops and reloads every object in the panel database (`pg_restore --clean --if-exists`). The panel binary **must be stopped** for the duration: a running panel writing during the restore would corrupt the result.

```sh
# 1. Stop the panel.
systemctl stop phpanel

# 2. Restore from a chosen snapshot.
phpanelctl restore-panel-db --snapshot 9f3c1a2b

# 3. Start the panel again.
systemctl start phpanel
```

`restore-panel-db` prompts for confirmation because it is destructive; pass `--yes` to skip the prompt in automation. The target database named in `DATABASE_URL` must already exist and the connecting role must be allowed to drop and recreate the objects it contains.

The restore drops only what the backup contains. It fails halfway when the database has a table that the backup lacks and that points to one it contains, for example after an upgrade or after [going back past migration 214](release-process.md#rollback-past-migration-214). Restore a backup from before that into an empty database.

## Verifying backups

A backup you have never restored is a guess. `verify-panel-db-backup` proves the chain end to end without touching the live panel:

```sh
phpanelctl verify-panel-db-backup
```

It runs `restic check` for repository integrity, restores the newest panel-db snapshot into a throwaway database named `phpanel_verify_<random>`, confirms the dump replays and contains tables, then drops that database. It is read-only with respect to the live panel database, so it is safe to run on a schedule (for example a daily systemd timer or cron entry). The connecting role must be allowed to `CREATE DATABASE`.

A non-zero exit means the latest backup could not be verified: investigate before trusting it for recovery.

## Disaster recovery outline

To rebuild a panel node from nothing:

1. Provision the host, install the panel binary and `restic`, and create an empty Postgres database matching `DATABASE_URL`.
2. Put the original `RESTIC_REPOSITORY` / `RESTIC_PASSWORD` and `ENCRYPTION_KEY` back in the panel environment. `ENCRYPTION_KEY` is required to decrypt the restored ciphertext columns (PKI keys, provider credentials); without it the restored rows are unreadable. See [Secret Rotation](secret-rotation.md).
3. With the panel stopped, run `phpanelctl restore-panel-db --snapshot <id>`.
4. Start the panel and verify control-plane health (`phpanelctl verify-control-plane --node-id <id>` against a known node).
