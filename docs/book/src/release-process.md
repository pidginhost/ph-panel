# Release Process

This is the public release checklist for PH Panel and the companion agent.

## Versioning

Use semantic versions with a `v` prefix. A prerelease uses a hyphen suffix,
for example `v1.0.0-rc.1`. Every release tags both repos with the same
version, agent first:

```bash
# in the agent checkout, then in the panel checkout
git tag -s v1.0.0-rc.1 -m "v1.0.0-rc.1"
git push origin v1.0.0-rc.1
```

The panel tag pipeline runs core checks and builds its bundle and image against
the exact agent tag of the same name. It fails when that tag does not exist,
even if a branch has the same name, so a panel-only fix still tags the agent.
Only the requested agent tag is fetched, so other tags on that commit cannot
change the bundled agent's version stamp. The bundle requires the latest agent
tag pipeline for that commit to pass with successful `test` and `build` jobs.
If that pipeline is still running, wait for it to pass and retry the panel's
`deploy-bundle` job. A CI job token needs both `READ_PIPELINES` and `READ_JOBS`
in the agent project's allowlist. An `AGENT_API_TOKEN` with `read_api` also works.
Only maintainers can push `v*` tags; the tags are protected so
that the agent's signing and mirror keys reach their pipelines.

Each tag pipeline runs every check, then fails before building anything when
`CHANGELOG.md` has no `## [<version>]` section for the tag
(`## [1.0.0-rc.1]` for `v1.0.0-rc.1`). That section supplies the notes for the
GitLab and GitHub releases.

## Recovering the 1.7.0 mirror

The original tag pipeline published the GitLab bundle before the mirror
stopped on a repeated test password. Keep both signed tags in place.
On the protected main pipeline immediately following the panel release
commit, run `deploy:github` manually with `RECOVER_PANEL_170=1` after the pipeline passes.
The job checks the original tag object, release notes, bundle and checksum,
runs the filtered mirror and verifies the public tag mapping before calling
the usual release publisher. Check the GitHub release assets against the
original GitLab checksums. The original tag pipeline retains its failure
record. Later main pushes ignore this one-time option.

## Pre-Tag Gate

Before tagging:

- `make ci` passes in the panel repo.
- `make ci` passes in the agent repo.
- `mdbook build docs/book` passes in both repos.
- Supported-distro validation evidence is attached for Ubuntu 26.04,
  Ubuntu 24.04, and Debian 13.
- `CHANGELOG.md` has the release section.
- No release-blocking item remains in `ROADMAP.md` for the target.

## Supported-Distro Evidence

The 1.0 matrix is the Debian family: Ubuntu 26.04, Ubuntu 24.04, and Debian 13.
AlmaLinux 10 stays out of it until these RHEL-family gaps close:

- the panel installer and agent enrollment are apt-only
- agent bootstrap validation ignores the Remi PHP path
- SELinux file contexts are not persistent and MAC profile loading is a stub
- XFS root quota is not enabled, and a failed quota set only warns
- no packaged nginx ModSecurity connector, so WAF-enabled domains fail closed

Attach one row per disposable validation host. Store logs or CI job URLs with
the release issue; do not mark a row complete from local unit-test results.

Each validation host runs the whole stack: the panel (`phpanel.service`, which
the bare-install row checks), an enrolled local agent with
`/etc/phpanel/agent.yaml` (which the bootstrap validation row checks), the panel
checkout with the sibling agent checkout, and a Go toolchain for the agent e2e
rows. A second enrolled agent node provides the second bootstrap pair and the
migration destination.

The preferred local collector writes one log per check plus `summary.tsv`:

```bash
scripts/collect-release-evidence.sh --distro "Ubuntu 26.04"
```

For a fillable per-host checklist, generate an env file and keep the filled
copy out of git:

```bash
scripts/collect-release-evidence.sh --env-template > release-evidence.env
set -a
. ./release-evidence.env
set +a
scripts/collect-release-evidence.sh --distro "Ubuntu 26.04"
```

To catch incomplete host inputs before any live smoke starts, run the collector
preflight after loading the filled env file:

```bash
scripts/collect-release-evidence.sh --distro "Ubuntu 26.04" --require-complete-inputs
```

After all rows for a validation host pass, update the supported-distro matrix
from the generated summaries. The updater refuses skipped, dry-run, failed, or
partial summaries, so a `pass` link in the matrix always points at complete
collector evidence:

```bash
scripts/update-release-matrix.sh \
  dist/release-evidence/<ubuntu-2604-run> \
  dist/release-evidence/<ubuntu-2404-run> \
  dist/release-evidence/<debian-run>
```

For SSH-accessible validation hosts, the matrix runner can execute the collector
on every matrix distro, fetch the generated summaries/logs, and run the same
strict matrix updater. The runner verifies each remote host's `/etc/os-release`
against the requested distro label before it starts collection, so a mislabeled
host cannot produce supported-distro evidence:

```bash
scripts/run-release-evidence-matrix.sh \
  --host 'Ubuntu 26.04|root@ubuntu2604-host|/srv/phpanel|/root/release-evidence.env' \
  --host 'Ubuntu 24.04|root@ubuntu2404-host|/srv/phpanel|/root/release-evidence.env' \
  --host 'Debian 13|root@debian-host|/srv/phpanel|/root/release-evidence.env'
```

For repeatable operator handoff, put the same specs in a local file and pass
`--hosts-file` instead:

```text
# release-evidence-hosts.txt
Ubuntu 26.04|root@ubuntu2604-host|/srv/phpanel|/root/release-evidence.env
Ubuntu 24.04|root@ubuntu2404-host|/srv/phpanel|/root/release-evidence.env
Debian 13|root@debian-host|/srv/phpanel|/root/release-evidence.env
```

```bash
scripts/run-release-evidence-matrix.sh --hosts-file release-evidence-hosts.txt
```

The matrix runner performs the same collector input preflight on each remote
host after sourcing its env file, before it starts the live smoke suite. It
runs every host even after one fails and fetches each host's logs, failed runs
included, then prints a per-host result. When any host failed it exits non-zero
and leaves the release doc unchanged.

Set the optional bootstrap/mTLS, tenant lifecycle, migration, mailbox, and S3
environment variables printed by `scripts/collect-release-evidence.sh --help`
before running the collector when those cells should be recorded for the host.
The bare-install check defaults to `phpanel.service` plus the local panel health
endpoint; set `PHPANEL_HEALTH_URL` or `PHPANEL_BARE_INSTALL_CMD` when the
validation host uses a different address or service layout. The bootstrap/mTLS
check runs `phpanelctl bootstrap` followed by `phpanelctl verify-agent-mtls`
when `PHPANEL_BOOTSTRAP_NODE_TOKENS` contains at least two `node-id=token`
pairs; use `PHPANEL_BOOTSTRAP_MTLS_CMD` only for a custom site flow. The tenant
lifecycle check runs
`phpanelctl tenant-lifecycle-smoke` when `PHPANEL_TENANT_NODE_ID` is set; use
`PHPANEL_TENANT_LIFECYCLE_CMD` only for a custom site flow. The
control-plane check runs `phpanelctl verify-control-plane` when
`PHPANEL_CONTROL_PLANE_NODE_ID` is set. By default it requires a fresh
heartbeat, working panel-to-agent mTLS, persisted cert metadata, and a
`cert_renewed` event in the last 24 hours; set
`PHPANEL_CONTROL_PLANE_EVENT_TYPE=none` only when that host did not exercise
renewal/event delivery, or use `PHPANEL_CONTROL_PLANE_CMD` for a custom site
flow. The domain/DNS/SSL check runs `phpanelctl domain-dns-ssl-smoke` when
`PHPANEL_DOMAIN_DNS_SSL_DOMAIN_ID` is set; provide
`PHPANEL_DOMAIN_DNS_SSL_DNS_NODE_ID` when DNS is required. By default this row
also requires a recent `cert_renewed` event whose metadata names the ACME
validation domain; set `PHPANEL_DOMAIN_DNS_SSL_REQUIRE_RENEWAL_EVENT=false`
only when this row is intentionally proving current certificate metadata rather
than renewal delivery. The DNS record lifecycle check runs
`phpanelctl dns-record-lifecycle-smoke` when
`PHPANEL_DNS_RECORD_DOMAIN_ID` is set; provide `PHPANEL_DNS_RECORD_DNS_NODE_ID`
unless `PHPANEL_DNS_RECORD_REQUIRE_ZONE_HEALTH=false`. The DNS zone lifecycle
check runs `phpanelctl dns-zone-lifecycle-smoke` when
`PHPANEL_DNS_ZONE_NODE_ID` is set and uses only disposable
`phpanel-smoke-*.test` zones. The database app
check runs `phpanelctl database-app-smoke` for each engine in
`PHPANEL_DATABASE_APP_ENGINES` when
`PHPANEL_DATABASE_APP_ACCOUNT_ID` is set; the default engine list covers
`mariadb` and `postgresql`. The file-manager backend check runs
`phpanelctl file-app-smoke` when `PHPANEL_FILE_APP_ACCOUNT_ID` is set. The
web/PHP runtime check runs `phpanelctl web-runtime-smoke` when
`PHPANEL_WEB_RUNTIME_ACCOUNT_ID` and `PHPANEL_WEB_RUNTIME_URL` are set; use
`PHPANEL_WEB_RUNTIME_HOST_HEADER` when probing a local IP with the tenant vhost
name. Use the matching `*_CMD` override only for a custom site flow. The runtime
catalog check runs `phpanelctl runtime-catalog-smoke` when
`PHPANEL_RUNTIME_CATALOG_NODE_ID` is set, using disposable `phsmoke-*` runtime
names and labels. The runtime switch check runs `phpanelctl runtime-switch-smoke`
when
`PHPANEL_RUNTIME_SWITCH_ACCOUNT_ID`, `PHPANEL_RUNTIME_SWITCH_NAME`, and
`PHPANEL_RUNTIME_SWITCH_VERSION` are set; choose a target runtime that differs
from the validation account's current runtime. When the node reports installed
runtimes, both the target and original must be installed before the smoke runs.
The switch fails when the agent rejects the runtime change, not only when its
desired state differs.
Validation areas that depend on site-specific domains, DNS provider state, app
sessions, outage simulation, or package repository setup are explicit collector
rows too; set the matching `*_CMD` variable from `--help` so the release issue
records a pass/skip/fail row instead of burying the gap in notes.
For reconciler validation, induce a harmless drift on the validation node,
wait for the agent reconciler to repair it and emit `drift_fixed`, then set
`PHPANEL_RECONCILER_DRIFT_NODE_ID` so the collector records that event.
The `mailbox-usage` row checks recent mailbox row activity, which can also come
from creation or unrelated edits. A pass alone does not prove usage report
delivery. Attach a controlled change in stored `used_mb` across a reporter
cycle, with no concurrent mailbox edits or cleanup requests, as described in
[the CLI reference](phpanelctl.md#verify-control-plane---node-id-node-id---heartbeat-window-5m---require-event-cert_renewed---event-since-24h).
The database restore row needs local MariaDB, PostgreSQL, and restic, plus
`PHPANEL_BACKUP_DB_E2E_ACCOUNT`: an unprivileged system account that the dump
and reload clients run as.

Every agent e2e suite on a release host is a required row. The rows below need
host setup before the collector runs:

- `nginx-serving`: `PHPANEL_TEST_NGINX` names nginx 1.25.1 or newer (default
  `/usr/sbin/nginx`). Ubuntu 24.04 ships 1.24.0; an nginx.org build works, and
  its compiled-in `nginx` user must exist (`useradd --system nginx`).
- `migration`: backups enabled on the source and destination nodes with the
  same remote restic repository and passphrase (`PUT
  /api/admin/nodes/{id}/backup-config` on both). Without one the migration
  stops at validation with "backup repository settings are not compatible".
- `mail-external`: `swaks` on the validation host.
- `postgres-provisioner`: a disposable PostgreSQL server on 127.0.0.1 at
  `PHPANEL_TEST_POSTGRES_PORT`, with the `postgres` password in
  `PHPANEL_TEST_POSTGRES_PASSWORD` and `max_prepared_transactions` above 0. The
  tests create and drop their own roles and databases.
- `cpanel-db-import`: an unprivileged system account
  (`PHPANEL_DB_E2E_TENANT_UID`, `PHPANEL_DB_E2E_TENANT_GID`) and a MariaDB
  database and login granted all privileges on it (`PHPANEL_DB_E2E_DATABASE`,
  `PHPANEL_DB_E2E_USERNAME`, `PHPANEL_DB_E2E_PASSWORD`).
- `cluster-import-account` creates the cluster import account. `cluster-import`
  then needs PostgreSQL reachable through `sudo -u postgres` and over 127.0.0.1
  with passwords, plus `pg_dump`.
- `waf`: `PHPANEL_WAF_URL` points at a tenant vhost whose domain has WAF mode
  `on` and serves a page at `/`; set `PHPANEL_WAF_HOST_HEADER` when the URL is
  an address. Plain and benign query requests must return 2xx, and a script-tag
  query must get 403. Use the final URL, without redirects. Each request has a
  10-second connection timeout and a 30-second total timeout.
- `disk-quota`: `PHPANEL_QUOTA_ACCOUNT` names a tenant system user whose plan
  disk limit is under 2 GiB. The smoke writes to a unique temporary file as that
  user until the kernel refuses with `Disk quota exceeded`, then removes the
  file before recording the quota backend. Only ZFS, ext4, and XFS are accepted.
  The agent uses the ZFS backend when its home base is a ZFS dataset and VFS quota
  otherwise, so the matrix runner requires one host with tenant homes on ZFS
  (Ubuntu ships `zfsutils-linux`) and one on ext4 or XFS.

`io-throttle`, `cgroup-live`, and `cpanel-docroot` take no inputs but need root,
a writable cgroup v2 hierarchy, and, for the I/O meter, BPF.

| Distro | Bare install | Bootstrap + mTLS | Bootstrap validation | Tenant lifecycle | Migration | Mail smoke | Cron smoke | nsjail smoke | Backup/restore | Runtime/update | WAF | Disk quota | I/O throttle + cgroups | nginx serving | PG provisioner | cPanel + cluster import |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| Ubuntu 26.04 | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u26/summary.tsv) |
| Ubuntu 24.04 | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) | [pass](../../../dist/release-evidence/rc3-u24/summary.tsv) |
| Debian 13 | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) | [pass](../../../dist/release-evidence/rc3-d13/summary.tsv) |

The collector wraps these executable smoke commands. Commands run from the
panel checkout unless the example changes into the default sibling agent
checkout, `../phpanel-server-agent`. `sudo` resets `PATH` to its
`secure_path`, which drops `/usr/local/go/bin`, so the agent Go test commands
pass `PATH` through explicitly. The collector does the same with an absolute
`go`: the one on `PATH`, else `/usr/local/go/bin/go`, or `PHPANEL_GO_BIN`. Its
input preflight fails when that binary is missing. `go test` exits 0 when a
test skips, so every agent Go test row fails when any selected test or subtest
skipped, any selected package ran no tests, or capturing the output failed.
`summary.tsv` records the pass, fail, and skip counts in its detail column.

```bash
systemctl is-active phpanel.service && curl -fsS "$PHPANEL_HEALTH_URL"
PHPANEL_BOOTSTRAP_NODE_TOKENS='<node-id-a>=<token-a> <node-id-b>=<token-b>' \
scripts/smoke-test-bootstrap-mtls.sh
phpanelctl tenant-lifecycle-smoke --node-id <node-id> --yes
phpanelctl verify-control-plane --node-id <node-id> --heartbeat-window 5m --require-event cert_renewed --event-since 24h
phpanelctl domain-dns-ssl-smoke --domain-id <acme-domain-id> --dns-node-id <dns-node-id> --require-ssl-mode acme --require-renewal-event=true --renewal-event-since 24h
phpanelctl dns-record-lifecycle-smoke --domain-id <domain-id> --dns-node-id <dns-node-id>
phpanelctl dns-zone-lifecycle-smoke --dns-node-id <dns-node-id>
phpanelctl domain-dns-ssl-smoke --domain-id <custom-ssl-domain-id> --require-dns=false --require-ssl-mode custom
phpanelctl database-app-smoke --account-id <account-id> --engine mariadb
phpanelctl database-app-smoke --account-id <account-id> --engine postgresql
phpanelctl file-app-smoke --account-id <account-id>
phpanelctl web-runtime-smoke --account-id <account-id> --url http://127.0.0.1 --host-header <domain>
phpanelctl runtime-catalog-smoke --node-id <node-id>
phpanelctl runtime-switch-smoke --account-id <account-id> --runtime php --version 8.3
PHPANEL_NODE_OPS_ADMIN_TOKEN='<owner-jwt>' \
PHPANEL_NODE_OPS_ACCOUNT_ID='<placed-account-id>' \
PHPANEL_NODE_OPS_ORPHAN_NODE_ID='<node-id>' \
PHPANEL_NODE_OPS_ORPHAN_TENANT_ID='<tenant-id>' \
PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE='domain' \
PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID='<disposable-delete-orphan>' \
PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE='domain' \
PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID='<disposable-adopt-orphan>' \
scripts/smoke-test-node-ops.sh
phpanelctl verify-control-plane --node-id <node-id> --require-event drift_fixed --event-since 24h
sudo phpanel-agent --validate-bootstrap --config /etc/phpanel/agent.yaml
phpanelctl migrate-account <account-id> --to-node <destination-node-id> --yes
(cd ../phpanel-server-agent && sudo env PATH="$PATH" PHPANEL_MAIL_E2E=1 \
  go test -v ./internal/provisioner/mail -run TestMailProvisionerLiveDeliveryE2E -count=1)
(cd ../phpanel-server-agent && scripts/smoke-test-mail.sh <mail-host> __smoketest@example.com <password>)
PHPANEL_MAIL_DNS_DOMAIN='<mail-domain>' scripts/smoke-test-mail-dns.sh
phpanelctl verify-control-plane --node-id <mail-node-id> --require-event mailbox_usage --event-since 24h
PHPANEL_WEBMAIL_URL='<webmail-url>' \
PHPANEL_WEBMAIL_MAILBOX='__smoketest@example.com' \
PHPANEL_WEBMAIL_PASSWORD='<password>' \
scripts/smoke-test-webmail.sh
(cd ../phpanel-server-agent && sudo env PATH="$PATH" PHPANEL_CRON_E2E=1 \
  go test -v ./internal/provisioner/cron -run TestCronProvisionerLiveE2E -count=1)
(cd ../phpanel-server-agent && sudo env PATH="$PATH" PHPANEL_NSJAIL_E2E=1 \
  go test -v ./internal/provisioner/runtime -run TestNsjailIsolationE2E -count=1)
(cd ../phpanel-server-agent && PHPANEL_BACKUP_S3_E2E=1 \
  go test -v ./internal/backup -run TestResticS3E2E -count=1)
(cd ../phpanel-server-agent && sudo env PATH="$PATH" PHPANEL_BACKUP_DB_E2E=1 \
  PHPANEL_BACKUP_DB_E2E_ACCOUNT=<tenant-account> \
  go test -v ./internal/backup -run 'TestRestore.*E2E' -count=1)
(cd ../phpanel-server-agent && sudo env PATH="$PATH" go test -v ./internal/iothrottle \
  -run '^(TestMeter_CountsIO|TestFreezer_RealCgroupFreezesProcess)$' -count=1)
(cd ../phpanel-server-agent && sudo env PATH="$PATH" go test -v ./cmd/cgexec ./internal/provisioner/system \
  -run '^(TestAttachCgroupLive|TestDeprovisionKillsCgroupProcessesBeforeTeardown)$' -count=1)
(cd ../phpanel-server-agent && sudo env PATH="$PATH" PHPANEL_TEST_NGINX=/usr/sbin/nginx \
  go test -v ./internal/provisioner/web/nginx ./internal/provisioner/ssl \
  -run '^(TestSymlinkGuardWithLiveNginx|TestTLSProtectedDirectoriesWithLiveNginx)$' -count=1)
PHPANEL_WAF_URL='https://<tenant-domain>' scripts/smoke-test-waf.sh
PHPANEL_QUOTA_ACCOUNT='<tenant-user>' scripts/smoke-test-disk-quota.sh
(cd ../phpanel-server-agent && PHPANEL_TEST_POSTGRES_PORT=<port> PHPANEL_TEST_POSTGRES_PASSWORD='<password>' \
  go test -v ./internal/provisioner/db -run '^TestPostgres.*WithLive(Server|Catalog)$' -count=1)
(cd ../phpanel-server-agent && sudo env PATH="$PATH" PHPANEL_MIGRATION_E2E=1 \
  go test -v ./internal/files -run '^TestExtractCpanelDocrootLandsTenantOwnedE2E$' -count=1)
(cd ../phpanel-server-agent && sudo env PATH="$PATH" PHPANEL_DB_E2E=1 \
  PHPANEL_DB_E2E_TENANT_UID=<uid> PHPANEL_DB_E2E_TENANT_GID=<gid> \
  PHPANEL_DB_E2E_DATABASE=<db> PHPANEL_DB_E2E_USERNAME=<login> PHPANEL_DB_E2E_PASSWORD='<password>' \
  go test -v ./internal/databases -run '^TestImportCpanelDumpCannotRunCommandsAsRootE2E$' -count=1)
(cd ../phpanel-server-agent && sudo env PATH="$PATH" PHPANEL_CLUSTER_IMPORT_E2E=1 \
  go test -v ./internal/host -run '^TestEnsureClusterImportAccountE2E$' -count=1)
(cd ../phpanel-server-agent && sudo env PATH="$PATH" PHPANEL_CLUSTER_IMPORT_E2E=1 \
  go test -v ./internal/databases -run '^TestClusterImportCannotRunCommandsAsRootE2E$' -count=1)
(cd ../phpanel-server-agent && \
  scripts/smoke-test-update-rollback.sh --target-version <candidate-package-version>)
```

## Artifacts

A tag pipeline publishes:

- panel: the deploy bundle (`phpanel`, `phpanelctl`, the apps and the agent
  binaries of the same tag, linux/amd64) and its SHA-256 file in the package
  registry under the tag, linked from the GitLab release. After the tag is
  mirrored, GitHub publishes the same bundle and checksum with the release.
  Release candidates appear as prereleases.
- panel: the container image `phpanel:<tag>`; a release without a prerelease
  suffix also moves `phpanel:stable`, while `main` moves only `phpanel:latest`
  and publishes `phpanel:<commit-sha>`. Tag builds do not overwrite that image.
- agent: raw Linux binaries, `.deb` and `.rpm` packages and `SHA256SUMS` in the
  package registry under the tag, linked from the GitLab release
- agent: the signed apt repository and `versions.json` at
  `https://mirrors.pidginhost.com/phpanel/`; a prerelease goes to the `beta`
  channel only, a release to `stable` and `beta`

Cleanup keeps every release, the current main build and the four newest
other main build versions in the package registry. SBOMs are not produced yet.

Retrying the GitHub release job keeps matching downloads and uploads missing
ones. A different published download stops the job. For drafts, the job can
replace an incomplete or different download. An unexpected attachment stops
the job before it publishes the draft.

## Signing

Release artifacts are signed in CI, never on a maintainer's machine. The
agent's `publish` job signs `SHA256SUMS`, and `repo:publish` verifies that
signature before it signs the apt repository. Both use the release key
(fingerprint `78E8FD62D85C3A8DE0D5BFF2A3713ECE9EDB31F5`) from the protected
file variable `PHPANEL_GPG_SIGNING_KEY` in the agent project. The GitHub
release jobs use the protected `GITHUB_TOKEN` variable. Protected variables
reach only pipelines of protected `v*` tags, which only maintainers can push.

Any maintainer of both projects can cut a release by pushing the tags. Nobody
needs a copy of the release key, and CI does not check tag signatures.

Sign tags with a maintainer GPG or Sigstore identity. Package repositories must
be signed:

- apt repositories expose `InRelease`/`Release.gpg`
- RPM repositories expose signed metadata and signed packages
- bootstrap scripts pin the expected repository key fingerprint

Do not publish unsigned replacement artifacts under an existing version. If a
release artifact is wrong, yank it and cut the next patch version.

## Rollback

The rollback path is version pinning:

1. Pin agents to the previous version from the admin updates UI or fleet config.
2. Redeploy the previous panel image/bundle.
3. Restore the database only if the new release ran an irreversible migration
   and the release notes explicitly require it.

An older panel does not start on a newer schema. `phpanel-upgrade rollback`
restores the database of before the upgrade. Otherwise undo the newer
migrations first, with their `down` files from `core/migrations/` of the release
that made them.

### Rollback past migration 214

Migration 214 (panel 1.11.0) holds the customers' choices to keep earlier
versions of their static sites. Undoing it drops them. After the next upgrade
the panel would choose again, and every account with a site would start with
earlier versions on. Save the choices first and put them back before the
upgraded panel starts.

Do not go back with the agents of static nodes. Step 1 above does not apply to
a node whose agent has reported `static_revisions_v1`. With an older panel it
goes on with the choice it has.

Use the panel's own `DATABASE_URL`, so that the panel owns the table. Take the
two migration files from `core/migrations/` of the newer release.

To go back:

1. Stop every panel process. Take a [backup of the panel database](panel-db-backup.md).
2. Check that this prints `214|f`. If the number is higher, undo the later
   migrations first.

   ```sh
   psql "$DATABASE_URL" -XtAc "SELECT version, dirty FROM schema_migrations"
   ```

3. Save the choices, and keep the file until the next upgrade is done:

   ```sh
   psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 \
     -c "\copy (SELECT account_id, enabled, changed_at FROM static_revisions) TO 'static-revisions.csv' CSV HEADER"
   ```

4. Undo the migration. Leave this out if you use `phpanel-upgrade rollback`,
   which restores the whole database.

   ```sh
   psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 --single-transaction \
     -f 000214_static_revisions.down.sql \
     -c "UPDATE schema_migrations SET version = 213, dirty = false"
   ```

5. Install and start the older panel.

At the next upgrade:

1. Stop every panel process. The check of step 2 above must print `213|f`.
2. Apply the migration and put the choices back. Accounts that were deleted
   since are left out.

   ```sh
   psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 --single-transaction \
     -f 000214_static_revisions.up.sql \
     -c "CREATE TEMP TABLE saved (account_id uuid, enabled boolean, changed_at timestamptz)" \
     -c "\copy saved FROM 'static-revisions.csv' CSV HEADER" \
     -c "INSERT INTO static_revisions (account_id, enabled, changed_at) SELECT s.* FROM saved s JOIN accounts a ON a.id = s.account_id" \
     -c "UPDATE schema_migrations SET version = 214, dirty = false"
   ```

3. Install and start the newer panel. Do not start the older one in between: it
   refuses the schema. The panel sends each choice to its node again. If this
   upgrade fails and you go back once more, start from "To go back".

For release validation, set `PHPANEL_UPDATE_ROLLBACK_TARGET_VERSION` to a
different agent package version available in the host package cache. The
collector runs `scripts/smoke-test-update-rollback.sh` from the agent checkout,
installs that candidate, verifies the agent service is active, then restores the
previously installed version. Use `PHPANEL_UPDATE_ROLLBACK_ROLLBACK_VERSION`
only when the host must roll back to a version other than the one currently
installed.

The node-ops smoke simulates the outage path by temporarily making the
validation account's `node_health.received_at` stale, then requiring a mutating
admin account request to fail with the write-gate `503`. It restores the
heartbeat timestamp on exit. The orphan half requires a disposable
`orphan_detected` row whose agent-side resource is safe to adopt and a separate
disposable `orphan_detected` row whose agent-side resource is safe to delete.
The smoke posts the normal admin orphan-adopt API, verifies a second adopt is
rejected after event resolution, then posts the orphan-delete API and verifies a
second delete is rejected after that event is resolved.

Migrations must be written to tolerate old agents during rolling upgrades unless
the release notes declare a coordinated upgrade.
