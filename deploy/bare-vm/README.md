# Bare-VM PH Panel deployment

One-shot install of the PH Panel control plane (panel + 4 per-tenant
apps + agent binaries) on a fresh Ubuntu 26.04, Ubuntu 24.04, or Debian 13
host. The installers are apt-only and refuse any other distro before
changing the host. AlmaLinux and other RHEL-family hosts are not
supported in 1.0.

## Build a deploy bundle

Production hosts take the bundle CI builds: every main pipeline runs the
`deploy-bundle` job after all component pipelines pass, and keeps
`dist/phpanel-deploy.tar.gz`, its `.sha256`, and `dist/BUILD-INFO` as job
artifacts for 30 days. Download them from the same job and check the sum
before copying the bundle to a host. On a merge request the job is manual.

Main builds also publish to the generic `phpanel` package registry. Read
`main/BUILD-INFO`, then download the tarball, checksum, and metadata from the
version named by `PACKAGE_VERSION` in that file. Each build job has its own
`build-<job-id>` version. Only the metadata pointer changes; there is no
moving tarball URL. Check the checksum and compare the downloaded metadata
with `BUILD-INFO` inside the archive before installing. A failed upload leaves
the last complete build available, and older pipelines cannot replace it.
`main/BUILD-INFO` is the only file that is uploaded again under the same
version. Configure the registry to allow duplicates for `main` only.
If a release upload is refused, check permissions and the files already
published. Delete a package version before retrying only if you confirmed
a partial upload. Never delete a complete release.
After publishing to main, cleanup keeps the current build and the four newest other
build versions. If cleanup fails, the published build stays available.

For non-tag builds, the agent revision comes from its latest successful main
pipeline where both `test` and `build` passed. The search follows older pages
when newer pipelines only ran documentation jobs. Set `AGENT_API_TOKEN` with
`read_api`, or grant the panel project `READ_PIPELINES` and `READ_JOBS` in
the agent project's
[fine-grained job token allowlist](https://docs.gitlab.com/ci/jobs/fine_grained_permissions/).
Clone access alone does not grant pipeline or job-list access. Release tags
use the matching agent tag and publish under that version without moving `main`.

For a local test build, from a checkout of this repo (host with Go 1.27.0 +
pnpm + agent binary or a published release tarball):

```bash
make dist-bundle                       # produces dist/phpanel-deploy.tar.gz
```

The bundle ships these directories side-by-side:

```
phpanel-deploy/
  BUILD-INFO                   # source revisions, schema, registry version
  bin/phpanel                  # core binary
  bin/phpanelctl               # ops CLI
  admin/dist/                  # admin SPA
  account/dist/                # account SPA
  agent/phpanel-agent-linux-amd64        # agent binaries the panel re-serves
  agent/phpanel-agent-tool-linux-amd64
  agent/phpanel-cgexec-linux-amd64
  apps/{file,db,dns}-manager/{<app>,dist/}
  apps/webmail/{webmail,dist/}
  deploy/bare-vm/install.sh
  deploy/bare-vm/install-apps.sh
  deploy/bare-vm/upgrade.sh
  deploy/bare-vm/README.md
```

`make dist-bundle` cross-builds for `linux/amd64`. It stages the three
binaries the agent package ships from the agent repo's `dist/` (run
`make build-linux` there first). To bundle binaries built elsewhere,
override `AGENT_BINARY`, `AGENT_TOOL_BINARY`, and `AGENT_CGEXEC_BINARY`
at make time. The bundle carries all three or none, and `install.sh`
points the panel at them with `AGENT_BINARY_PATH`,
`AGENT_TOOL_BINARY_PATH`, and `AGENT_CGEXEC_BINARY_PATH` in
`/etc/phpanel/env`. The node install script (`/api/install/agent.sh`)
answers 503 while any of the three is unset, because tenant cron runs
through `phpanel-cgexec`. A panel upgraded by binary swap needs the two
new lines added to `/etc/phpanel/env` by hand, then a panel restart.

The metadata records the revisions embedded in the staged agent binaries,
not the current agent checkout. All three binaries must carry the same clean
Git revision in their Go build settings; builds with missing settings,
uncommitted changes, or mixed revisions are rejected. Build them from a clean
checkout with VCS stamping enabled. A bundle without agent binaries records
`AGENT_COMMIT=none`.

## Install on a fresh VM

```bash
scp dist/phpanel-deploy.tar.gz user@vm:/tmp/
ssh user@vm
cd /tmp && tar xzf phpanel-deploy.tar.gz && cd phpanel-deploy

sudo deploy/bare-vm/install.sh http://<public-ip-or-host>:7980
sudo deploy/bare-vm/install-apps.sh <public-ip-or-host> [<mail-agent-host>]
```

`install.sh` provisions postgres + redis, generates random
`JWT_SECRET` / `ENCRYPTION_KEY` / `CORE_SERVICE_TOKEN` / DB password into
`/etc/phpanel/env`, issues the panel mTLS cert with the public IP/hostname
as a SAN, and starts `phpanel.service`. The secrets persist in
`/etc/phpanel/secrets.env` (mode 0600). A rerun reuses them, falling back
to the values in `/etc/phpanel/env`, so an upgrade never rotates a secret
webmail or Postgres already holds a copy of.
If the existing installation has lost its database password, JWT secret,
or encryption key from both files, the installer stops; restore the missing
secret before rerunning. URL-encoded database passwords are preserved.

Everything under `/opt/phpanel` belongs to root. The `phpanel` service user can
read and run it but not change it. A rerun corrects the owner on hosts installed
by an earlier release. The app installer also resets the owner and permissions
of the parent directory when run on its own.

Every run rewrites `/etc/phpanel/env`. Put your own panel settings, such
as `PHPANEL_CSM_AUTO_RESPONSE` or `PHPANEL_CSM_INFRA_IPS`, in
`/etc/phpanel/operator.env` (mode 0600). The installer creates it once and
never replaces it. The panel, CLI wrapper and scheduled database backup
load it after the panel env, so its values win. Use one `NAME=value`
assignment per line, with optional single or double quotes around the
value. Values are literal: shell expansion and commands are not evaluated.
Multiline values and shell statements are rejected by the installers and
CLI wrapper. Restart `phpanel` after editing it.

An overridden `DATABASE_URL` must name an existing database and role. The
installer uses that connection for owner setup and ACME settings without
changing database passwords. Run `install-apps.sh` after changing shared
credentials (`DATABASE_URL`, `JWT_SECRET`, `ENCRYPTION_KEY`,
`ENCRYPTION_KEY_PREVIOUS` or `CORE_SERVICE_TOKEN`) so the apps receive the
same values. Key rotation still requires the procedure in the Secret
Rotation page of the operator book; editing a key alone does not
re-encrypt stored data.

During upgrades, start the panel and let its database migrations finish
before starting webmail. Webmail login requires migration 000179 from the
matching panel bundle.

`install-apps.sh` stages the four per-tenant apps under
`/opt/phpanel/apps/<app>` with one systemd unit each. The file, database
and DNS managers read the panel's `JWT_SECRET` from
`/etc/phpanel/apps.env` (root:phpanel, mode 0640), which every run
rewrites from `/etc/phpanel/env` and `/etc/phpanel/operator.env`; the unit
files carry no secret.
If the bundle lacks an installed app's binary or assets, the installer
stops before changing configuration or services. Restore the complete
bundle and rerun it. It also rewrites
`APP_URLS` in the panel env to public URLs, writes webmail's default
agent DAV endpoint as `https://<mail-agent-host-or-public-host>:8843`,
keeps IMAP/SMTP and DAV certificate verification enabled, and restarts
the panel. For an IP-based mail/agent host whose managed certificate has
only DNS SANs, set `PHPANEL_MAIL_FQDN` to the certificate's host FQDN so
the services still dial the IP but verify that DNS name. Set
`PHPANEL_MAIL_CA_FILE` to trust an internal CA. The
`PHPANEL_DEV_INSECURE_TLS=true` escape hatch is for temporary development
or bootstrap use only. Existing custom DAV endpoints keep their explicit
TLS server-name override across installer reruns. On first install it
also generates the webmail Web Push (VAPID) key pair with `webmail
gen-vapid-keys` and sets `VAPID_SUBJECT` to `mailto:$PHPANEL_ADMIN_EMAIL`
(default `postmaster@<public-host>`; change it to a monitored address).
Reruns never replace existing VAPID keys, since browsers subscribe to the
public key. Webmail settings are replaced together only after key generation
succeeds; a failed generation leaves the previous settings intact.

After both complete, `install.sh` has created an owner account. Its
username and generated password are printed at the end of the install and
saved to `/etc/phpanel/secrets.env` (`ADMIN_USERNAME` / `ADMIN_PASSWORD`).
Log in at `http://<host>:7980/` and rotate the password immediately
(Settings → Profile). To control the credentials, export
`PHPANEL_ADMIN_USERNAME`, `PHPANEL_ADMIN_EMAIL`, and/or
`PHPANEL_ADMIN_PASSWORD` before running `install.sh`. A rerun on a host
that already has an owner leaves it unchanged and prints no password; it
prints the `phpanelctl create-owner --password-stdin --force` command to
reset one instead. Database and owner passwords reach `psql` and
`phpanelctl` on stdin, never on the command line. Passwords must be single-line;
spaces and shell punctuation are preserved. A failed owner lookup stops the
installer, and an owner created concurrently is left unchanged without
advertising an unused password.

`install.sh` also writes `/usr/local/sbin/phpanelctl`, a wrapper that
loads the panel and operator environment and runs the ops CLI, so operators run
`sudo phpanelctl <command>`.

Agents dial the panel's gRPC control port, 9090 by default. Agents serve
their own gRPC on 9090 too, so on a host that also runs a node export
`PHPANEL_GRPC_PORT` (for example `9091`) before the first run. Reruns keep
the port already in `/etc/phpanel/env`, because enrolled agents dial it.
An override that differs from the saved port stops the installer without
changing the configuration.
Without CSM, `install.sh` enables ufw with only the panel's ports open;
on such a host, also allow the node's service ports (HTTP, HTTPS, mail,
DNS, the agent's 9090 and DAV 8843).

When `/opt/csm/csm` is executable, `install.sh` requires CSM to report a
running daemon with its firewall enabled and managed. It uses
`csm status --json` and installs jq if needed to read that status.
An active ufw or an unreadable firewall status stops the installer before
panel changes. Verify CSM protection and disable ufw before rerunning;
the installer does not disable either firewall for you.

On these hosts, `install.sh` neither installs ufw nor changes its rules.
It prints the ports to allow through CSM's `firewall.tcp_in` or
`firewall.restricted_tcp`; restricted ports also need the intended client
addresses allowed. CSM filters outbound TCP too: allow the agent gRPC port
(9090 by default, or the port in a node's agent URL) in `firewall.tcp_out`,
because the panel dials every node's agent there. Without it a remote node
never bootstraps. Install and enable CSM before the first panel run.
For direct app access before HTTPS, also allow TCP 5177 and 8081-8083.

## Panel database backups

`install.sh` installs restic and enables `phpanel-panel-db-backup.timer`,
which runs `phpanelctl backup-panel-db` daily and keeps 14 days of
snapshots. Its settings live in `/etc/phpanel/panel-backup.env` (mode
0600), written once and never overwritten by a rerun. The default
repository is on this host under `/var/lib/phpanel/panel-db-backups`, so
it does not survive the loss of the host: point `RESTIC_REPOSITORY` at
off-host storage and keep `RESTIC_PASSWORD` out of band. See the Panel
Database Backup page of the operator book.

## Add HTTPS

Once DNS is in place for `panel.<base>`, `admin.<base>`,
`webmail.<base>`, `files.<base>`, `db.<base>`, `dns.<base>`:

```bash
sudo deploy/panel-https/install.sh <base-domain> <admin-email>
```

That puts nginx and a Let's Encrypt multi-SAN cert in front of every
subdomain. The panel and the apps still listen on all interfaces on
their plain-HTTP ports (7979, 7980, 5177, 8081-8083); nginx terminates
TLS on `:443` and proxies to them over loopback. With ufw active, the
overlay then closes those plain-HTTP ports, and later runs of
`install.sh` and `install-apps.sh` leave them closed while the overlay's
vhost is enabled. The gRPC control port (9090 unless `PHPANEL_GRPC_PORT`
moved it) stays open because agent nodes dial it. No node exists at
install time, so it is open to any address; replace it with per-node
`ufw allow from <node-ip> to any port <grpc-port> proto tcp` rules using
the saved port if you want it scoped. Reruns and upgrades leave a port alone
when an inbound ufw rule names it directly or through an application profile.
They open a port that has no such rule, so close one with
`ufw deny` instead of only deleting its rule. The installers stop if they
cannot read the active rules. The app installer skips ufw on CSM hosts.
Elsewhere it leaves the firewall alone if ufw is missing or inactive and
stops if it cannot read the status.

With CSM, allow TCP 80 and 443 before running the HTTPS installer. Once
HTTPS works, close public access to TCP 7979, 7980, 5177 and 8081-8083 in
CSM. The HTTPS installer only manages ufw rules; it cannot close CSM's
backend ports. Keep SSH and the saved gRPC control port reachable from
their intended clients. A panel installer rerun prints these CSM ports
when the HTTPS overlay is enabled.

Reruns of `install.sh` and `install-apps.sh` behind the overlay also keep
the https origins and `APP_URLS` it wrote to `/etc/phpanel/env`, and the
`PHPANEL_TRUSTED_PROXIES` line. If that line is missing behind the overlay,
`install.sh` adds it with `127.0.0.1/32`. The last assignment wins, including
an empty value. Webmail also keeps an explicitly empty `TRUSTED_PROXY_CIDRS`.

## Upgrades

`deploy/bare-vm/upgrade.sh` moves a panel host or an agent node to a newer
CI-built bundle from the GitLab package registry. Every main pipeline
publishes the bundle, its checksum and `BUILD-INFO` there; every release tag
publishes them under the tag. Install the script once, from any bundle:

```bash
sudo install -m 0755 deploy/bare-vm/upgrade.sh /usr/local/sbin/phpanel-upgrade
```

Configure it in `/etc/phpanel/upgrade.conf` (root, mode 0600). The file is
read as literal `KEY=VALUE` lines and never run as shell. Do not put quotes
or inline comments after values. Use `ROLE=node` on an agent node; the
last three settings are only required for `ROLE=panel`:

```
ROLE=panel
REGISTRY_URL=https://git.example.com/api/v4/projects/<id>/packages/generic/phpanel
TOKEN_FILE=/etc/phpanel/deploy-token
INSTALL_PUBLIC_URL=http://panel.example.com:7980
APPS_HOST=panel.example.com
MAIL_HOST=node.example.com
```

`TOKEN_FILE` holds a project deploy token with only the
`read_package_registry` scope, root-owned and mode 0600. The script sends
it in a header file, never on a command line. Object-storage redirects
are followed over HTTPS without forwarding the deploy token.

| Command | What it does |
|---------|--------------|
| `phpanel-upgrade check [--ref main\|vX.Y.Z]` | Prints the installed and the available build. Exit 0 when they match, 10 when they differ. |
| `phpanel-upgrade upgrade [--ref main\|vX.Y.Z]` | Installs the newest build of the ref, `main` by default. |
| `phpanel-upgrade rollback` | Restores the newest unused complete backup. |

On a panel host an upgrade stops the panel and its apps, dumps the
database, snapshots `/opt/phpanel`, `/etc/phpanel`, the installer-managed
systemd units and the CLI wrapper, and reruns the bundle's `install.sh`
and `install-apps.sh`. The panel starts first and runs its migrations.
The upgrade succeeds only when `/api/health` answers, every unit stays
active and the schema reaches the bundle's version. Otherwise
the script restores the dump and snapshots and checks the previous build's
health before reporting recovery. An older panel does not start on a newer
schema, so binaries alone cannot roll back. Only the installer's local
PostgreSQL database is supported: an upgrade refuses to start when
`/etc/phpanel/operator.env` sets `DATABASE_URL`. Settings in
`/etc/phpanel/env` come from the installer; keep your own in
`/etc/phpanel/operator.env`, which reruns leave alone. Existing
mail CA and TLS name settings are carried into the app installer through
its existing `PHPANEL_MAIL_CA_FILE` and `PHPANEL_MAIL_FQDN` options.

Run an upgrade so it outlives your ssh session, for example
`sudo systemd-run --wait --pty phpanel-upgrade upgrade` or inside tmux. A
dropped session no longer stops the restore, but the output is easier to
follow this way. If a run ends without finishing its restore (killed, power
loss, or exit 3), later upgrades refuse to start until `phpanel-upgrade
rollback` succeeds. That retry uses the backup recorded by the unfinished
run, even if the restore had already consumed it. If that backup is missing,
recovery stops instead of restoring an older snapshot.

On an agent node an upgrade runs the new agent's self-test, swaps the
agent, tool and cgexec binaries in `/var/lib/phpanel/bin`, and restarts the
agent. It succeeds only when the unit stays active without restarting on
its own, the installed binaries still match the bundle, and its metrics
endpoint answers over mTLS; otherwise the old binaries come back. The
probe uses the node identity in `/etc/phpanel/certs` and the default metrics
port, 9100. Agent state and `agent.yaml` are not touched. Agent-managed
service or package changes are outside this binary rollback.

Upgrade the panel first, then the nodes, unless the changelog of the release
says otherwise: a bundle's panel and agent were built and tested together. Exit codes: 1 error before any change, 2 failed
and restored, 3 restore failed (the message names the backup directory),
75 another upgrade is running. The script uses `flock` to serialize upgrades
and rollbacks. The newest three releases and completed backups are kept
under `/var/lib/phpanel-upgrade`, accessible only to root. Incomplete
snapshots are never selected for rollback. A successful rollback consumes
that backup so repeating it cannot erase later database writes. Manual
rollback restores the database to its pre-upgrade snapshot and discards
writes made since that snapshot; schedule it as a maintenance operation.

## Provisioning agent nodes

> **Set up panel HTTPS first.** The "Issue install command" step bakes the
> panel's current public URL into the agent's `/etc/phpanel/agent.yaml`
> (including the CSM `panel_base_url`/`webhook_url`/`verdict_url`). CSM
> accepts `http://` for the webhook and verdict URLs, so a node enrolled
> while the panel is still on plain HTTP starts, but its findings and
> verdict callbacks cross the network in clear: signed, not encrypted.
> Running the overlay later closes the plain-HTTP port those URLs name, and
> they stop reaching the panel. Run `deploy/panel-https/install.sh` before
> enrolling nodes. If you change the panel URL after a node is enrolled,
> rewrite the `csm_config` URLs in that node's `agent.yaml` to the new
> `https://` origin and `systemctl restart phpanel-agent` (the agent
> regenerates `/etc/csm/conf.d/` from `agent.yaml` on start).

After the panel is up, every fresh agent VM is bootstrapped via the
panel admin UI:

1. Admin → Nodes → Add Node (or POST `/api/admin/nodes` with the VM's
   `ip_address`; the panel derives `agent_url=https://<vm>:9090`).
2. Admin → Nodes → `<node>` → "Issue install command".
3. Paste the `curl … | sudo bash` line on the new VM.

The panel completes the handshake by itself: while the command is valid
(one hour) it dials the node every 15 seconds until the agent answers.
After a panel restart, or once the command has expired, issue a new
command and run it again, or run `sudo phpanelctl bootstrap <node-id>
--token <token>` with the token from the command's URL.
Reissuing a command lets an active handshake finish before trying the new
token. Handshake error text is omitted from automatic retry logs to keep
tokens out of them.

Panel request logs replace install URL tokens with `REDACTED`. If a query
is malformed, the log hides the whole query. This does not change the
request sent to the handler.

The script runs as root, so the panel renders it only when every value is
in its expected form: the node hostname is an RFC 1123 name,
`PHPANEL_GRPC_SERVER_ADDRS` starts with `host:port`, URLs are plain
http(s), and emails are plain addresses. Otherwise
`/api/install/agent.sh` answers 500 and names the field.
IPv6 zone identifiers accept letters, digits, underscores, dots and hyphens.
The script also checks the node's kernel hostname before writing its config,
and refuses a name that is not fully qualified: the node's host certificate
and webmail drafts use it.

The install script the panel emits writes `/etc/phpanel/agent.yaml`
with `control.enabled: true` + `control.panel_endpoint` so the agent
heartbeats home the moment it comes online; nsjail and CSM are
installed from the configured signed apt/dnf package mirrors, no build
toolchain required. Use your own mirror or the public project mirror published
with the release channel you deploy.

The generated `agent.yaml` also:

- sets `runtimes.require_nsjail: true`, so tenant runtimes never start
  outside the nsjail sandbox; the agent refuses to start if nsjail is
  missing after host bootstrap.
- enables the DAV listener (`dav.enabled`, port 8843) and the webmail
  draft route (`dav.draft.enabled`) that webmail calendars, contacts,
  drafts, and attachments use. Drafts verify Dovecot against the host's
  name, so give the node its FQDN as its hostname. Open 8843 to the
  webmail host.
- carries the panel's `ssl.acme.email` as `ssl.acme.email` when one is
  set, so ACME and the host certificate work from first boot. Set the
  email before enrolling nodes; a node enrolled earlier needs an agent
  restart after the email is saved.

The script installs the agent, `phpanel-agent-tool`, and
`phpanel-cgexec` under `/var/lib/phpanel/bin` (linked into `/usr/bin`)
and automatic failure rollback: when the agent fails
three starts within a minute, `phpanel-agent-rollback.service` restores
`/var/lib/phpanel/bin/phpanel-agent.prev`, the agent a re-run of the
install command replaced. The backup is consumed and one restart is queued;
if that version also fails, the service stays failed for operator recovery.
Re-running the installer clears an earlier start limit before restarting.
