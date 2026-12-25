# cPanel Migration Assistant

Importing a cPanel account into PH Panel. The panel drives the whole thing from
the browser: you point it at the source account, review what the backup
contains, and it provisions the account and moves the data. `phpanelctl` is
still there for an archive you already hold and for scripted runs.

## What you need

- **A cPanel API token for the account being moved**, created on the source
  under Security, Manage API Tokens. It is the account's own token, not a WHM
  or root credential. The panel stores it encrypted and wipes it when the job
  finishes.
- **The Backup feature enabled on the source account.** Without it cPanel will
  not build the archive, so there is nothing to migrate.
- **Network reachability from the destination node to the source**, on the
  cPanel port (2083 by default; 443 and 2087 are also accepted, no other) for
  the API and on FTP for the archive. The
  node pulls the backup over explicit-TLS FTPS using a short-lived credential
  the panel mints and revokes; nothing is pushed from the source, and no SSH
  access to either machine is involved.
- **A public source address.** The panel refuses a source that resolves to a
  private, loopback, link-local, or other non-public address, or to the panel
  host or a fleet node. If any configured fleet hostname cannot be resolved,
  source connections are refused until the fleet address list can be rebuilt.
- **Outbound access from the destination node to the source's passive FTP port
  range**, typically 49152-65534. This is the requirement that catches people.
  FTPS opens a second connection for the data itself, to a high port the source
  picks per transfer, and a node firewall that allows only the FTP control port
  refuses it. The control connection succeeds, the transfer does not, and the
  error names a port nobody configured. A stateful firewall cannot infer the
  port either: the connection tracker learns it by reading the server's reply
  in cleartext, and under FTPS that reply is encrypted.

  On a node running CSM this is not the default. CSM's shipped egress
  allowlist is written for a host that *serves* FTP, so it admits the passive
  range inbound and not outbound; a node acting as an FTP client needs the
  range permitted outbound to the source, which CSM expresses as a
  destination-scoped `firewall.tcp_out_allow` entry. Confirm the installed CSM
  understands that key before writing it: an unknown key fails the whole
  configuration load rather than being ignored.
- **Room on the destination node** for the archive plus what it expands to. The
  panel checks the node's free staging space before it starts the transfer.

cPanel password hashes are not portable. The account, every database and every
mailbox is given a new password, shown once when the import finishes.

## Run a migration from the panel

Open **Migrations** in the owner panel and pick the **From cPanel** tab, or
**cPanel migrations** in the reseller panel, and start a new one.
The wizard asks where the account is, checks the source before anything is
committed, shows what the backup contains, and then reports progress until the
account is live. Closing the page does not stop the job: it is a durable row a
panel replica works under a lease, so reopening it lands on whatever step the
import has reached.

New migration stays disabled until all destination and owner choices load.
If any page fails, use Retry to reload the choices. Existing jobs remain
accessible while choices are loading or unavailable.

Failed apply and cancel requests show an error beside the current step.
Retrying clears the previous action error. A refused cancellation leaves the
review or progress view available.

The two source kinds are a live cPanel host, which the panel reaches with the
account's API token, and an archive you upload through the browser. An upload
is streamed straight through the panel into the destination node's staging
area, resumes from wherever it was interrupted, and is never written to the
panel's own disk.

Keep the original file unchanged when resuming. The browser checks its size
against the total saved with the first slice; it cannot identify a different
archive of the same size. Closing the upload page stops sending further slices.
Reopen the job and select the same file to continue.

Under the wizard is a plain API, which the sections below document for scripted
use: the panel drives the source's UAPI with the per-account token, the
destination node pulls the backup over FTPS, and each phase advances once per
runner tick.

The same routes are served under `/api/admin/cpanel-migrations` and
`/api/reseller/cpanel-migrations`. An owner may name any operator as the
imported account's owner and may act on any job; a reseller acts only for
themselves, on their own plans and their own node allocation. A reseller job
must name a plan (`422 plan_required` otherwise).

| Route | Purpose |
| --- | --- |
| `POST /probe` | check a source's credentials and report its main domain, Backup feature and quota headroom |
| `POST /` | create a job |
| `GET /`, `GET /{id}` | list and detail |
| `GET /{id}/plan` | the parsed plan, once the job has read the source metadata |
| `POST /{id}/apply` | confirm after reviewing the plan |
| `POST /{id}/cancel` | stop the job and release the node's staging slot |
| `GET /{id}/credentials` | one-time reveal of the generated passwords |
| `GET /{id}/archive` | read the node's staged byte offset and the saved total |
| `POST /{id}/archive` | stream a raw slice with `Content-Range: bytes start-last/total` (inclusive last byte) |
| `DELETE /{id}` | discard a finished job and its staging slot |

Upload ranges must keep the first accepted total and may not leave a gap.
Each request has a two-minute deadline; the browser sends one MiB per request.
A concurrent upload or runner claim returns `409 archive_upload_busy`; retry
after reading the offset again. Slices do not count against the per-user
mutation limit, but the per-IP limit can answer `429` with a `Retry-After`.
The browser waits out refusals of both offset reads and upload slices, then
resumes from the node's offset. It offers Resume after six refusals without
an accepted slice. Changed totals return `409 archive_total_mismatch`.
Only an accepted final range advances the job out of staging. A failed request
that left all bytes on the node still needs its final slice resent.

A failed probe answers with a fixed code and no text from the source:
`source_not_public`, `source_unreachable`, `source_timeout`,
`source_tls_failed`, `source_auth_failed` or `source_not_cpanel` (`502`), or
`source_invalid`, `source_port_not_allowed` or `source_username_invalid`
(`422`). The detail goes to the panel's log.

A source that answers but cannot produce a backup is a `200` with `ready`
false and a `reason` code: `backup_feature_off`, or `source_quota_too_small`
with `quota_free_mb` (quota left) and `backup_needed_mb` (room the backup
needs, built inside the account's home directory).

A refused create answers `422` with one of `source_incomplete` (a remote
source needs a host, a username and an API token), `source_username_invalid`
(the imported account takes the source account's name, so it must be a valid
account username), `source_port_not_allowed`, `source_kind_invalid` or
`encryption_not_configured`.

Probe first, then create. A job with `auto_apply` set skips the review step
and goes straight from the parsed plan to provisioning.
Confirmation only advances a job that is still awaiting review; a repeated
or delayed confirmation answers `409` once the job has moved on.

```bash
curl -sS -X POST https://panel.example.com/api/admin/cpanel-migrations/probe \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"source_host":"cpanel.example.net","source_username":"olduser","source_token":"..."}'
```

### How a job runs

Every panel replica runs a migration worker. It claims one job under a lease,
runs exactly one phase, and lets go; a replica that dies mid-phase strands the
job only until its lease lapses, and the replica that reclaims it repeats that
phase from the beginning. A worker that loses its lease cancels its phase.
Finished-job cleanup renews its own lease; cancellation still stops a running phase.
Released jobs rotate through the queue; jobs awaiting review are not claimed.
The phases are:

`validating -> preparing_source -> staging -> parsing -> awaiting_review ->
applying -> transferring -> completed`

Only an error with no recovery left fails a job. A backup cPanel is still
writing, an archive the operator has not uploaded, a node that is restarting,
and a tenant the destination has not finished provisioning all leave the job in
its phase to be looked at again. A staging slot the node has dropped -- which
every agent restart does on purpose -- sends the job back to fetch the archive
again rather than failing it. This rewind is atomic. After provisioning, a
restage keeps the approved plan and the existing account.

A job that fails, is canceled, completes or is deleted asks the node to release
its staging slot. A refused release is retried by the worker every five minutes
until the node reports the slot gone. The panel retains the slot id and refuses
job deletion until release is confirmed. Each release attempt has a 30-second
deadline so an unresponsive node does not stall the worker.

The same 30 seconds apply to every short question the worker asks a node, and
the job asks again later. Fetching, reading or applying the archive may take up
to 24 hours each. A step that reaches that limit fails the job.

A node whose agent predates the release
call keeps the archive until its 48-hour expiry, and the panel logs a warning
naming the job and slot.

The imported account's id is derived from the job id rather than generated.
The destination node labels its staging slot with the tenant id before the
fetch starts and refuses to apply that slot to any other tenant, but the
account itself cannot be created until the archive has been staged and parsed.
Deriving it settles the identity up front and keeps a reclaimed attempt
pointing at the same account. When no node was selected, placement is saved
before staging, within the operator's allocation. Placement considers the whole
fleet. Database imports stay on that node rather than being automatically
placed on a separate HA cluster.

The worker seals generated passwords before creating resources. Account creation
commits the login, account and main domain together. A reclaimed import resumes
only its own account and repeats provisioning with the same passwords. Agent
pushes run in resource order and must succeed before transfer can begin.

The temporary source FTP login is recorded before it is created and revoked
after fetching. A failed revoke keeps the source token available for cleanup.
Cancellation is recorded before node cleanup, so an unreachable node cannot
keep the job running. It stops phase advancement immediately; the worker cancels
an active phase when it next renews its lease. Cleanup waits until that phase releases its
lease or the lease expires, then retries source revocation before clearing the
token. A canceled job cannot be deleted while this cleanup remains pending.

The worker starts only when the panel has a CA and an `ENCRYPTION_KEY`: the
phases dial nodes over mTLS, and the job row seals both the operator's source
token and the passwords the import generates. Without them the API still
records jobs and they sit in `pending`, which is visible, rather than running
half-configured.

Two things are worth knowing before you rely on it:

- **The generated passwords are shown once.** cPanel password hashes are not
  portable, so every account, database and mailbox gets a new password on
  apply. They become available after provisioning is recorded, or when the job
  stops. `GET /{id}/credentials` hands them over exactly once and clears them
  in the same statement, including concurrent requests. While provisioning is
  incomplete, the route answers `409 credentials_not_ready` and keeps the
  prepared passwords for a later reveal. An unavailable or already consumed
  copy answers `410`. Credential responses, including errors, are never cached.
  Transfer can still recover database logins from the destination agent's sealed
  credential export after this reveal. Progress and errors redact those passwords.
  Blobs nobody comes back
  for are cleared seven days after the job finishes.
- **An uploaded archive needs no source credentials.** Choose the archive
  option in the wizard, select the destination, then upload the original
  cpmove file when the job reaches staging.

## Import an archive you already hold

The sections below are the escape hatch: a source you cannot reach from the
panel, or a scripted run. They work against a `cpmove-USER.tar.gz` on the panel
host. The browser flow above covers the same ground for a reachable source, and
you can also upload an archive through it.

## Inspect a cPanel archive

Run the importer in dry-run mode on the panel host (it is read-only: it opens
only the archive, never the panel database or an agent, and creates nothing):

```bash
phpanelctl import-cpanel --archive cpmove-USER.tar.gz        # human-readable plan
phpanelctl import-cpanel --archive cpmove-USER.tar.gz --json # machine-readable
```

The output is a migration plan: the account user, main domain, plan name, and
contact; every addon/parked/subdomain with its document root; databases and
database users; mailboxes with quotas; forwarders; and the DNS zones present in
the backup; and the `.htaccess` report described under [.htaccess rules](#htaccess-rules). Unsupported configuration is listed under `warnings`. Ambiguous
database dump names, or dump paths the destination node cannot match, fail parsing before
provisioning or transfer.

## Provision the account from the archive

`--apply` turns the plan into real resources. It creates the account, its
addon/parked domains, subdomains, databases, database users, mailboxes,
forwarders, and DNS records, and emits the agent push events so the owning node
provisions them:

```bash
phpanelctl import-cpanel --archive cpmove-USER.tar.gz --apply \
  --reseller-id <operator-uuid> [--node-id <node-uuid>] [--plan-id <plan-uuid>]
```

`--reseller-id` is required (the owning operator). `--node-id` pins the host —
omit it to let the panel auto-place. The apply is idempotent per resource and
refuses to touch a pre-existing account of the same username or an active domain
already owned by another account, so re-running after a partial failure is safe
(delete the account first to start clean). It also refuses the whole import,
before creating anything, when a domain in the backup fails the panel's domain
name rules (see "Domain names" in the Operator Guide), for example a reserved
name or a name under a domain another account hosts. Validation checks the
original spelling before canonicalization, including in dry runs.

Ownership checks include legacy case, trailing-dot, whitespace and Unicode
spellings before any account is created. Mailbox and forwarder address domains
use the same canonical names as hosted domains. Maildir transfers address the
canonical destination mailbox while keeping the archive's original path.
DNS owner names retain their relative or absolute meaning when converted to
ASCII; a relative name ending in the zone name is still a separate record.

The tenant keeps the cPanel account's username, so it must pass the tenant
username rules in [Security](security.md#tenant-usernames). The importer
refuses a name that fails them on the dry run, and a remote job whose source
username fails them is refused when it is created.

cPanel password hashes are not portable, so the importer generates fresh
account, database, and mailbox passwords and prints them once under "generated
credentials" — capture them and distribute or reset as needed. Imported
database credentials use the database name as the generated owner username.
Imported databases and users keep their cPanel names: the account prefix rule
does not apply to them, but the reserved names and the one-account-per-name
rule from the operator guide do. A database or user named after a reserved
name, or after a name another account holds, is reported as an error and not
created; the dry run reports it the same way.
Separate database users are created and granted ALL privileges on the databases
their cPanel database-level `GRANT ALL` statements named. Grants on databases
not in the backup, table-level grants, and narrower privilege sets are skipped
with warnings.
Forwarders with non-address cPanel targets such as `:blackhole:` or pipe
commands are skipped with warnings and must be recreated manually if still
needed. A forwarder with several destinations is imported as one forwarder
per destination, preserving the case of each recipient's local part. Every
address must pass validation or the whole list is skipped. If a plan limit or
database write prevents importing the complete list, none of its new rows are
saved or pushed; existing recipients remain unchanged. Mailboxes and forwarder
entries whose addresses fall outside the panel's address rules (see the operator
guide) are skipped one by one with a warning that names them; the rest of the
import continues. The steps below still apply for the parts `--apply` does not do: copying
files, importing SQL dumps, and moving Maildir contents.

## Provision by hand

Only needed if you are not using the panel flow and not using `--apply`. If you
used either, the account and its resources already exist; skip to Files /
Databases / Mailboxes for the data transfer. To provision manually:

1. Create the PH Panel account with the target primary domain and plan.
2. Add addon, parked, and subdomains in Account -> Domains.
3. Set each domain document root to match the desired cPanel path layout, for
   example `public_html`, `public_html/blog`, or `sites/shop`.
4. Lower DNS TTLs on the source zone before the final cutover.
5. Keep the cPanel backup archive read-only after extraction so repeated
   migration attempts start from the same source snapshot.

## Files

After the account exists, upload the archive to its node for local extraction:

```bash
phpanelctl import-cpanel --archive cpmove-USER.tar.gz --transfer-data
```

The CLI uploads the whole archive once in bounded chunks. The upload and
the node's data import each have a separate 24-hour limit. The node extracts the
plan's `homedir/<document-root>` trees under the tenant home; files outside the
requested roots stay out of the website. Archive links are not recreated.
Run it together with `--apply`, or on its own against an already-provisioned
account. A failed resource or a document root with no matching files produces
a nonzero exit status and a transfer result naming the problem.

For a manual copy from a trusted host instead, extract the backup and rsync each
document root:

```bash
mkdir cpanel-restore
tar -xzf cpmove-USER.tar.gz -C cpanel-restore
rsync -aH --delete cpanel-restore/homedir/public_html/ USER@NODE:/home/USER/public_html/
```

## Databases

The inventory includes MySQL dumps under `mysql/<db>.sql` and PostgreSQL dumps
under `psql/<db>.sql`. `--transfer-data` imports both on the destination node
using its local database clients. Dumps stream from the staged archive, so the
old unary RPC limit of just under 4 MiB does not apply.

```bash
phpanelctl import-cpanel --archive cpmove-USER.tar.gz --transfer-data
```

With `--apply`, the transfer uses the credentials generated by that import.
A transfer-only retry retrieves the destination databases' current credentials
from their owning agent over mTLS. It does not recreate the account or reset
passwords. Existing names reserved only on the other database engine, PostgreSQL
database names starting with `pg_`, and the panel's shared names remain usable
on retries. System databases on the destination engine are still refused.
Databases absent from the plan are left alone.

You can also import a single dump from Account -> Databases using the database
row's import action.

After import, update application config files in the copied document root with
the new database name, username, password, and host. PH Panel generated database
passwords are shown once; store them in the application config or your password
vault before closing the form.

Separate database users from the source account are recreated by `--apply` and
granted the databases their cPanel database-level `GRANT ALL` statements named,
so common application logins keep working after the dumps import. Grants are
engine-scoped: a MariaDB/MySQL user can only be granted MariaDB/MySQL databases.
Review the warnings and recreate any table-level or narrower privilege grants
under Account -> Databases -> Database users.

## Mailboxes

`--transfer-data` also asks the node to move each provisioned mailbox's Maildir
from the staged archive. Additional mailboxes use
`homedir/mail/<domain>/<local>`. If the plan includes the primary account
mailbox, it uses `homedir/mail` directly.

```bash
phpanelctl import-cpanel --archive cpmove-USER.tar.gz --transfer-data
```

Mailbox repacking and import run on the node. A mailbox with no Maildir in the
archive is recorded as skipped.

Mail for an imported domain works only once the panel verifies the account owns
the domain. An import the owner starts, from the panel or with `phpanelctl`,
verifies every domain it creates. A reseller's import does not: each domain's
mail starts when its delegation reaches the fleet nameservers or its TXT record
is published (see [Domain ownership](operator-guide.md#domain-ownership)). Its
mailboxes and their mail are imported either way. Existing messages with the same path are
replaced; other messages stay in place.

To move a single mailbox by hand instead, use Account -> Email to export it as a
`.maildir.tar.gz` archive and import it into the destination mailbox; the panel
streams the archive through the destination account's hosting agent.

For live external mailboxes or final deltas after a bulk copy, use IMAP sync:

```bash
imapsync \
  --host1 old-mail.example.com --user1 user@example.com --password1 "$OLD_PASS" \
  --host2 mail.example.com --user2 user@example.com --password2 "$NEW_PASS"
```

For large fleets, run archive imports or `imapsync` per mailbox and keep a
retry log. PH Panel's mailbox usage reporter will update the account UI after
the next collection cycle.

Forwarders can be recreated in Account -> Email. For cPanel default-address
routes, create a catch-all forwarder; PH Panel stores these as `@domain.tld`
aliases and pushes them through the normal agent forwarder path.

## DNS zones

`--apply` parses each `dnszones/<zone>.db` BIND file in the backup and recreates
its records on the matching imported domain. Records the panel manages itself are
deliberately skipped so the import does not fight the panel's DNS automation: the
zone SOA, apex `NS`, every `MX`, the `mail.<domain>` host, the apex SPF `TXT`,
`_dmarc`, `*._domainkey` DKIM records, and `_acme-challenge`. Everything else
(web `A`/`AAAA`, `CNAME`, `SRV`, `CAA`, custom `TXT`, and subdomain records) is
imported, except a `CAA` record the node could not read, which is skipped with
the reason. An apex `CAA` from the backup replaces the panel's own CAA records
(see the operator guide).

Review imported records before cutover and remove or replace any source-host
records that still point to the cPanel server. For a manual export instead, dump
the zone in BIND format and import it through DNS-manager:

```bash
whmapi1 dumpzone domain=example.com > example.com.zone
```

## .htaccess rules

PH Panel serves sites with nginx. The importer reports `.htaccess` rules
without running them. The review step and `phpanelctl import-cpanel` show the
report. Use `--json` to read the `htaccess` list. An applied import creates
the panel rows of exact equivalents on main and addon domains and lists each
one in its result; a dry run lists what it would create.

Each file belongs to the sites with the closest enclosing document root.
Sites below its folder inherit it. A missing root defaults to `public_html`.

- **Covered by default**: every PH Panel site already behaves this way. This
  includes the WordPress and Laravel front controllers at the document root,
  passing the `Authorization` header to PHP, HTTP to HTTPS redirects once the
  certificate is ready, `Options -Indexes`, `DirectoryIndex index.php
  index.html`, and blocking dot files.
- **Exact equivalent** means a domain setting does the same, and the import
  creates it: a site-wide list of blocked addresses, a fixed path that always
  redirects to the same absolute URL regardless of the incoming query string,
  a `Header always set` header (or `Header set Cache-Control`), a subfolder
  application such as WordPress in `/blog`, and a 301 to HTTPS on the www or
  bare name. Rules inside `<IfModule>` for `mod_rewrite`, `mod_headers` or
  `mod_alias` count, since cPanel always loads them. Folder headers apply
  after their parent settings regardless of archive order.
- **Set up by hand** means you need to choose how to handle the rule.
  Check redirects that depend on the host, preserve query strings, use
  relative targets or match a path prefix, and headers sent only on
  successful answers. Error pages need their content
  and protected directories need new passwords. `AddHandler` for a cPanel PHP version
  becomes the domain's PHP version, and `php_value`/`php_flag` move to a
  `.user.ini` file in the same folder, which PHP-FPM reads.
- **Unsupported**: there is no equivalent. Each domain with unsupported rules
  gets a line under `warnings`.

The import skips existing entries and domains with static hosting enabled.
It skips redirects that conflict with protected folders, PHP apps inside
protected folders and address blocks that overlap an existing allow entry.
A preferred name requires a free www name. Any uploaded certificate must
cover both names.

Inherited rules never count as exact equivalents. Review conditional changes,
competing header values and redirects affected by earlier exceptions by hand.
The report groups caching plugin blocks into one finding each. It shortens
long previews and hides environment values, PHP settings, private headers
and redirect queries. Check the source file for the full text.

The node sends up to 256 KiB per file for the first 2,000 files. Larger
files and binary files appear as unchecked. A warning counts files past
the limit. The report reads up to 10,000 lines per file and shows up to
200 findings per file per site, including any truncation notice. A warning
appears if the report exceeds 5,000 findings across all sites.

Redirects are recreated under Account -> Domains -> Redirects: source path,
target, status code, and whether to preserve the path. A source ending in `/*`
covers a folder, with `:splat` in the target for the rest of the path. Headers,
blocked paths, subfolder applications, browser caching and the preferred www
or bare name are under the domain's Site rules tab.
The panel stores them as tenant-owned rows and pushes them to the agent, which
renders the matching nginx rules. Custom 403/404/500 error pages migrate the
same way under the domain's Error pages tab.

## Site controls

The domain's **Site controls** tab covers three cPanel parity features, all
rendered into the tenant's nginx vhost:

- **Hotlink protection** — gate the listed media extensions by `Referer`
  (`valid_referers`), with optional extra allowed hosts, a toggle for direct
  (no-referer) requests, and an optional redirect for blocked requests.
  Executable extensions are refused so the gate never shadows PHP handling.
- **IP access rules** — ordered allow/deny rules by IP or CIDR, applied at the
  server level (first match wins). The ACME challenge path stays reachable so a
  deny rule never blocks certificate renewal. This is per-site, application-layer
  access control; host-wide abuse blocking remains CSM's nftables job.
- **Directory listing** — whole-site `autoindex` control plus per-folder
  overrides: server default, hidden (recommended), or shown.

These map to cPanel's Hotlink Protection, IP Blocker, and Index Manager.

The hotlink editor appears after the current domain's settings load. A failed
load shows Retry instead of editable defaults. Saving other domain settings
does not discard hotlink edits. Fields stay disabled during a hotlink save;
a failed save keeps your edits for retry. Opening another domain loads that
domain's settings, and late saves from a previous visit cannot replace them.

## Cutover checklist

1. Re-run file and mailbox sync for the final delta.
2. Import final database dumps or run application-level maintenance mode and
   dump once.
3. Verify HTTP, HTTPS, database login, IMAP login, SMTP submission, and webmail.
4. Switch authoritative DNS to PH Panel managed records.
5. Watch Account -> Usage, Admin -> Events, and Admin -> Mail ops for the first
   delivery and runtime errors.
