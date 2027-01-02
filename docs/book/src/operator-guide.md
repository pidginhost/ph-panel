# Operator Guide

Day-to-day operations on a running panel. This page is the "how do I onboard a new server" walkthrough.

## Connect a billing system

1. Set `PHPANEL_ACCOUNT_PUBLIC_URL` to the externally reachable HTTPS account origin. Check that the account listener accepts uploads. Check the trusted proxy and firewall rules in [Security](security.md).
2. Choose who supplies the hosting. For direct sales, create a static plan as the panel owner and select one healthy static node. Set the plan limits to cover the packages on sale. For reseller sales, grant the reseller access to the intended nodes and have them create a static plan within their allocation.
3. As owner, open **Billing integrations** in admin, select the provider, choose the node or reseller and select the corresponding plan. Allow only the backend's outgoing IPs or CIDRs. Give the credential an expiry and copy the secret once into the billing system's encrypted settings.
4. Call [GET /nodes](service-api.md) from the billing backend. Confirm current addresses and capacity. Place a staff order through billing. Check the assigned node, issue a deployment, read the served file and roll back before accepting public orders.
5. Check pending operations after restarts. Deploy compatible static agents before reducing disk limits on held accounts. The panel waits for the node to confirm the new quota and serving state.

The same setup is available on the panel host. Set the UUIDs and the source address first. Run the issue command in a private terminal.

```sh
# Choose one of these two commands.
phpanelctl service-client create --name billing --owner "$OWNER" --node "$NODE" --plan "$PLAN"
# phpanelctl service-client create --name billing --reseller "$RESELLER" --plan "$PLAN"
phpanelctl service-client list
phpanelctl service-client issue --client "$CLIENT" --allow "$BILLING_IP" --expires "$EXPIRY_RFC3339"
```

Under **Accounts**, search by customer name, email, username or domain. On manual creation, enter the account email and optionally a first and last name. With an external billing integration, enable [contact sharing](service-api.md) only for the intended provider after upgrading the panel. The contact is a snapshot at creation or transfer. Existing accounts keep their current details. Use the username to distinguish two accounts with the same contact.

For direct sales, use **Additional static plans** on the integration card to grant more plans from the same owner. Save the list. The billing system can then read `GET /plans` and associate each product with its plan ID. Removing a grant leaves existing accounts on that plan. Subsequent limit changes require an available plan.

A billing hold appears in the signed-in account portal even during impersonation. The notice refreshes on focus and every minute while visible. Lift a billing hold in the originating billing system. **Activate** clears a separate manual suspension only. A site with both restrictions stays offline until both are lifted.

For routine rotation issue a second credential, verify a read from the backend using that credential, then revoke the old one. For compromise follow the [threat model](threat-model.md#compromised-service-credential).

## Browse panel lists

Accounts, nodes, resellers, domains, and mailboxes load all pages before showing
the table. If any page fails, an error replaces the table. Retry reloads the
whole list. A failed node refresh also replaces the table so old provisioning
status is not presented as current.

Account plan changes stay disabled until all plan choices load. A failed load
shows a retry action, and plan-based Redis quotas stay unknown until it succeeds.
Leaving a screen stops further page requests; a request already in flight may
finish. Switching users discards an unfinished list.

## Deployment layouts

**Evaluation: one server.** The panel and a hosting node can share one host.
Use it to try PH Panel or to host your own sites, not to sell hosting. Tenant
code would run next to the panel database, its secrets and the certificate
that controls every node, so one sandbox escape exposes all of them. Panel
upgrades and restarts also interrupt the sites.

On the shared host:

1. Install the panel with its gRPC port off 9090, which the agent uses. Set
   it on the first run: a rerun keeps the saved port because enrolled agents
   dial it.

   ```bash
   sudo PHPANEL_GRPC_PORT=9091 deploy/bare-vm/install.sh http://<host>:7980 <acme-email>
   ```

2. Run `deploy/bare-vm/install-apps.sh <host> <host>`. The second argument
   is the mail host webmail connects to, which is this host.
3. Optionally add HTTPS with `deploy/panel-https/install.sh`.
4. Open the agent's ports in the firewall: 9090 and the service ports in the
   agent's [deployment guide](https://github.com/pidginhost/ph-panel-agent/blob/main/docs/book/src/deployment.md).
   The panel installer opens only its own.
5. Add this host as a node with its own IP address and run its install
   command, as below.

**Production.** Run the panel on its own server with no tenant workloads,
and hosting on one or more nodes. A compromised node cannot command the
others: each agent accepts commands only from the panel's certificate.
Serve the published nameservers from at least two hosts (see
[Published nameservers](#published-nameservers)).

## Add a hosting server

1. **Create the node record** in the admin UI (Nodes → New). Supply:
   - A human-readable name.
   - The hostname the agent will be reachable on.
   - The node IP address. The panel derives `agent_url` as
     `https://<ip>:9090`; set an explicit URL only when the agent is
     reachable at a different address or port. The panel dials the agent
     there, so when CSM runs on the panel host its `firewall.tcp_out` must
     allow that port (9090 by default); otherwise the node never bootstraps.
   - Which services this node will run (DNS, mail, apps, Redis, Postgres, MySQL).

   The node appears in the list with `bootstrapped_at = null`.

2. **Issue a bootstrap token** on the panel host:

   ```bash
   phpanelctl issue-token <node-id>
   ```

   The CLI prints a 32-byte hex token, the CA fingerprint, and the exact YAML snippet the agent needs. The token is single-use and expires in 15 minutes — re-running `issue-token` invalidates any prior pending token for that node.

3. **Install the agent** on the hosting server. Copy the `bootstrap:` block from the previous step into `/etc/phpanel/agent.yaml`:

   ```yaml
   bootstrap:
     token: "a9...f1"
     core_ca_fingerprint: "sha256:7c4f...ae2b"
   ```

   Start the agent. It will listen for the panel's dial, using a self-signed bootstrap cert for the TLS handshake.

4. **Complete bootstrap** from the panel host:

   ```bash
   phpanelctl bootstrap <node-id> --token <plaintext-from-step-2>
   ```

   On success:
   - The panel signs the agent's CSR with the root CA.
   - The agent writes `agent-cert.pem` and `ca-cert.pem` under its `certs_dir` and swaps to mTLS mode.
   - The agent's config is scrubbed (the `bootstrap:` block is removed).
   - The panel marks `nodes.bootstrapped_at` and records the issued cert's fingerprint and expiry.

After that the agent dials the panel's `ControlService` over full mTLS; the panel dials the agent for `SyncState` / `ApplyChange` / `ListResources` the same way.

As a shortcut for steps 2 and 3, `POST /api/admin/nodes/<node-id>/install-command`
returns a `curl ... | sudo bash` one-liner carrying a one-hour bootstrap token.
The panel then runs step 4 itself: until the token expires it dials the node
every 15 seconds and completes the handshake once the agent answers. Only the
newest command per node is followed, and a panel restart forgets it; then run
step 4 by hand with the token from the command's URL.
Reissuing a command waits for any active handshake before trying the new
token. Automatic retry logs omit handshake error text, which may contain
the token.
The command runs as root on the new server, so its URL is built only from
`PHPANEL_PUBLIC_URL`, never from the request's `Host` or forwarding headers.
Provider provisioning (`POST /api/admin/providers/<id>/nodes`) and its retry
(`POST /api/admin/nodes/<node-id>/provision/retry`) hand out the same command.
If `PHPANEL_PUBLIC_URL` is unset all three answer `503 public_url_not_configured`
and mint no token, and provisioning creates no node; the installers in
`deploy/` set it.
A retry is accepted only after provisioning has failed. While it is running, or
once the node is ready, the retry answers `409 provision_not_retryable` and the
current install command stays valid. A run that ended without recording its
result, for example in a database outage, can be retried 43 minutes after
its last change. The panel checks for abandoned runs at startup and every
minute. Starting another replica leaves active runs alone.
If the provider confirmed creation just as the panel stopped, the panel
tries to save the VM ID before recording the failure. Retry polls a known
VM. If the ID is missing, check the provider for an existing VM before retrying.

The node preflight panel checks public DNS, reverse DNS, agent reachability, and
provider VM state. For mail-enabled nodes it also queries the configured DNSBL
zones for the node's IPv4 address and marks confirmed listings as failures.
Transient DNSBL lookup errors are warnings so a resolver outage does not block
bootstrap.

On mail-enabled nodes, preflight checks SPF on the node hostname used for
forwarded mail. Verify that this name matches Postfix's `myhostname` and that
the configured IPv4 and IPv6 addresses are the ones that send mail.
The check looks for one SPF record that authorizes each address in order
of first match. It checks bare `a` against the hostname's A or AAAA records,
bare `mx` against the mail exchangers' addresses, and `ip4` or `ip6` against
the listed addresses or ranges. It does not follow `include:` or `redirect=`.
Unsupported policies and DNS errors can cause warnings. SPF never blocks
bootstrap.

If the hostname has no SPF record and only its A and AAAA addresses send
mail, publish `v=spf1 a -all` as a TXT record. Otherwise, check the existing
policy and preserve other authorized senders. Never add a second SPF record.

## Edit a hosting server

Node details appear only after the node loads. A failed load shows a Retry
button instead of editable defaults. Backup settings load separately; their
Save and Test connection actions appear only after that load succeeds. A backup
load failure does not block edits to the node details.

Opening another node or New starts a separate form. Unsaved edits and late save
responses from the previous node cannot fill the new form.

## Dedicated IP addresses

A plan with **Dedicated IP address** turned on gives each of its accounts an
IPv4 address of its own, and an IPv6 address when the node has a free one. The
account's sites answer on that address, its main domain answers a request for
the bare address, and its DNS records point at it. Mail uses the node's shared
address until all dedicated addresses have the same reverse DNS name. For
dual-stack accounts, set the same name on both addresses. The mail server
announces one name for both.

Changing the setting on a plan updates its existing accounts together. If any
account lacks a node or cannot get an IPv4 address, enabling the setting fails
for the whole plan. A reseller cannot change this setting.

Each node keeps its own pool. A node's own addresses cannot be pool addresses.
If a provider assigns a pool address to a new server, provisioning stops.
Resolve the conflict and retry to continue with the same server.

To add an address:

1. Configure the address on the node's network interface. The panel asks the
   node's agent which addresses it carries and refuses one it does not.
2. Open the node in **Nodes**, find **Dedicated IP pool**, and add the address
   with its reverse DNS name.
3. When the node was created through a provider, use **Set PTR record** to set
   the reverse DNS at the provider. Otherwise set it at the hosting company.

The card shows the account that holds each address, whether the node still
carries it, and whether its reverse DNS and blocklist checks pass. An address an
account holds cannot be removed. Changing its reverse DNS name updates the
holder's mail at once.

Creating an account on such a plan, moving an account onto one, or moving an
account to another node is refused with `no_dedicated_ip_available` when the
node has no free IPv4 address. Automatic placement skips those nodes. A move
releases the address on the source and takes one on the destination. A rollback
or a return to the plan prefers the previous address if it is still free.
If the source has no free IPv4 address on rollback, the account uses the
shared address. Check the pool before retrying the move.
Deleting an account or moving it to a plan without a dedicated IP returns the
address to the pool.

Other outgoing connections, such as those of cron jobs and scripts, still leave
from the node's shared address. Accounts without a dedicated IP get no IPv6
address on their sites.

## Runtime catalog changes

Runtime rows in the admin UI are the panel-managed layer pushed to
`/etc/phpanel/runtimes/operator/` on each matching agent. A runtime with an
empty scope is fleet-wide; a runtime with labels is pushed only to nodes sharing
at least one of those labels.

New accounts start on PHP 8.5. Ubuntu 26.04 ships no other PHP, and every
other supported distro can install it. Existing accounts keep the version they
already run. Change an account's runtime from its edit page; panel-managed
runtime rows also offer a migrate action for batch changes.

Each node's heartbeat lists the runtime versions it can launch. Tenants and
operators are offered only those versions for accounts on that node, a switch
to another version is refused with `runtime_not_available_on_node`, and a
migrate action that would move an account to one is blocked with
`target_runtime_not_installed_on_node`. A node whose agent reports no runtime
versions is offered the full list. On a node that reports runtimes, versions
whose tokens cannot be reported are unavailable too.

Account selectors show an unavailable current runtime as a disabled choice.
Operators can still save unrelated edits while keeping that runtime on the
same node. Changing the node also checks the runtime, even if the request
omits the runtime fields. Per-domain PHP choices are an empty list when the
node reports no PHP version.

`GET /api/admin/runtimes?node_id=<uuid>` returns choices filtered by that
node's labels and reported runtimes. The admin account editor uses this
subset; omitting `node_id` returns the fleet catalog for runtime management.

The bundled Nextcloud catalog entry installs 33.0.9. Setup and background jobs
use an available PHP 8.5, 8.4 or 8.3 CLI, including Remi installs on RHEL-family
nodes. Catalog upgrades and rollbacks preserve operator-edited Nextcloud
manifests; update those manually. Installed sites are not upgraded.

A runtime's `env` entries follow the agent's rules: names match
`[A-Za-z_][A-Za-z0-9_]*` and are at most 128 bytes, and values may not contain
NUL, CR, or LF. Create and update answer `422` otherwise, naming the offending
variable but never echoing its value. The runtime catalog is operator-owned, so
loader variables such as `LD_PRELOAD` are allowed here; the agent refuses them
only in a tenant's own runtime env, which the panel does not expose.

Runtime rows have no socket path. The agent places each tenant's runtime
socket at `<socket_dir>/<username>/<username>.sock` (or the shared
`<socket_dir>/<username>.sock` on agents without per-tenant socket
directories) and refuses a definition that points anywhere else, so the panel
pushes `socket_path: "{{.SocketDir}}/{{.Username}}.sock"` for every
`unix`-socket runtime. A `socket_path` sent to the runtime API is ignored.
Rolling back the socket-path migration restores this template for Unix runtimes
so older panels can still push them. Former custom paths are not recovered;
runtimes without Unix sockets retain an empty path.

The agent binds every runtime socket itself and hands the listening socket to
the runtime as file descriptor 3, so a tenant cannot point its site at another
tenant's application. A runtime's `args` and `env` must therefore serve that
descriptor and never name the socket path: use `--bind fd://{{.ListenFD}}` for
gunicorn, and read `PHPANEL_LISTEN_FD` (always `3`) in any other server. PHP
pools and the built-in Node.js runtime need no change. An agent refuses the
whole runtime push while any row uses `{{.SocketPath}}` or `{{.SocketDir}}` in
its `args` or `env`; the panel logs `runtime push failed` with the runtime's
name and version. Fix the row and push again.

Before deleting a runtime version, use the runtime row's migrate action to move
all pinned accounts to a supported target version. Move per-domain PHP pins to
another version or back to the account default as well. The backend blocks the
delete while any active account or domain still uses the runtime.

Runtime migration preserves each account's limits, spam policy, and suspension
state. The panel prepares the full account updates before committing the batch;
if it cannot read those updates, the batch rolls back. Only accounts changed by
the batch receive update events.

When narrowing a runtime scope, first migrate any accounts on nodes that would
fall outside the proposed labels and move any per-domain PHP pins on those
nodes. The backend migration endpoint supports account moves with
`mode: "outside_scope"` and `candidate_scope`; the UI blocks unsafe scope edits
until the affected account and domain pins have been moved.

## Backup, restore, and migration jobs

The panel waits up to 10 seconds for a node to save backup settings.
Initializing the repository can take up to 6 hours, like listing snapshots.
If either call times out, check the node before retrying.

A running backup, full restore, node migration, or database cluster migration
row carries a heartbeat that the panel refreshes every minute while the work is
in progress. A row that goes five minutes without one was left by a panel
process that died mid-run. The panel marks such rows failed with an
`interrupted` error when it starts and every minute after that.

A full restore, a node migration, and a database cluster migration each suspend
the tenant and rewrite its data, so only one of them runs per account at a time.
A request for a second one gets `409` until the first finishes or is failed as
`interrupted`.

While one of them runs, other changes to the account get `409 account_busy`:
activation, suspension, termination, account edits and plan changes from the
owner and reseller routes, and the tenant's runtime, PHP settings and spam
policy, including through API tokens. An activation would let the source take
writes that the job then loses, and a termination after a node migration moved
the account would delete only one of its copies. A row left running by a panel
that died blocks these changes until it is failed as `interrupted`. The job
itself still suspends, moves, reactivates and rolls back the account.
Account edits queued before a job starts reach the agent with the current
account state, so a delayed update cannot undo the job's suspension.

A node migration provisions only the moved account on the destination, so
other tenants there are not replayed and their errors cannot fail it. When a
migration fails before the source copy is deleted, the account is pointed back
at the source and reactivated there if it was active before. Destination cleanup
follows source recovery, so a slow delete does not delay that recovery. If
destination activation was attempted, rollback first confirms its suspension.
If suspension cannot be confirmed, both copies are retained for operator
recovery and the source stays suspended. If the pointer cannot be restored,
both copies stay suspended for the operator.

The nightly pass backs up active and suspended tenants; suspension stops
serving a tenant, not its data. It skips a tenant that already has a successful
or live backup for the day. Liveness is checked when each tenant is reached,
even in a long pass. A running row with a lapsed heartbeat does not count, so a
crash does not cost the tenant that day's backup. A backup whose caller goes
away still records its outcome.

The pass visits nodes one after another. One tenant's backup may take up to 12
hours and one forget up to 6. A node that reaches a limit is marked as failed
for that tenant and left until the next pass, so it cannot stop the backups of
the other nodes.

The hourly retention sweep forgets expired snapshots, which prunes the whole
restic repository under an exclusive lock. It does not run during a backup
pass. It leaves a snapshot for the next sweep while a backup, full restore, or
node migration is running against the same repository, including from another
node that shares it. Forgetting a snapshot from the Backups page in that window
gets `409 backup_repository_busy`.
Backups and full restores that arrive during a prune wait before calling the
agent; this coordination also covers multiple panel processes.

The sweep always keeps each tenant's newest successful snapshots, as many as
the node's daily retention days (7 by default), whatever their age. A tenant
whose backups stopped or kept failing therefore keeps its last restore points.
A deleted tenant's snapshots expire by age.

A node's repository URL and passphrase stay fixed while the panel tracks any
snapshot in that repository for the node: a catalog row with a snapshot ID,
a queued forget, or a pending or running backup. Restic could not open those
snapshots under another URL or passphrase, so changing either setting gets
`409 backup_repo_has_snapshots`. An empty passphrase keeps the current one.
Concurrent first saves also keep the stored credentials when their credential
fields are empty. A save waits for a snapshot handoff and checks the snapshots
after it finishes. A node deletion that overlaps a config save can fail; retry
the deletion after the save finishes.

Terminating an account deletes its backup catalog but not its snapshots. They
are queued in `backup_pending_forgets`, and the next retention sweep forgets
each one through the agent of the node that took it. A failed attempt stays
queued with its error and is retried every sweep, so an unreachable node delays
the cleanup without blocking the termination or starving later queued snapshots.

Deleting a node moves its catalog and queued forgets to an active, configured
peer in the same transaction as deletion. The original retention deadlines
remain a minimum even if the peer has a shorter policy. A shared repository
without a usable peer blocks deletion, as do provider destruction failures;
the node and catalog stay available for retry. If no node shares the repository,
it stays in storage: the audit entry for the delete records
`orphaned_backup_snapshots`, and the operator removes the repository there.

On shutdown the panel cancels the backup pass and any running restore or
migration, then waits up to 30 seconds for them to record their outcome and
compensate. Anything still running after that is left to the stale sweep.
This includes admin-triggered backup passes; shutdown also refuses new passes.

## Database cluster migration

`POST /api/admin/accounts/{account_id}/db-cluster-migrate` with
`{"target_cluster_id": "..."}` moves the account's PostgreSQL databases onto a
database cluster. It answers `202 Accepted` with the `running` row and runs the
move as a background job with a 12 hour limit; `GET
/api/admin/db-cluster-migrations/{id}` follows it. The source agent must confirm
suspension before exports on every attempt, including when the panel already
marks the tenant suspended. A failure before the panel points the account at
the cluster reactivates the tenant if it was active, even when the job was
cancelled. Both rollback and final reactivation wait for the agent; the claim
stays alive during compensation and a failed reactivation is recorded on the
migration. A worker whose claim was replaced cannot reactivate the tenant or
overwrite the new run's progress. A failed or `interrupted` migration is
resumed by posting the same request again. Before the pointer moves, every
retry copies all databases again because the source may have accepted writes
after rollback. After the pointer moves, retrying only finishes reactivation
and completion.

## Full tenant restores

A full restore replaces a tenant's home directory and databases with a catalog
snapshot. Owners start one from the Backups page, which calls:

```http
POST /api/admin/backups/{backup_id}/restore
Content-Type: application/json

{"auto_suspend":true,"auto_resume":true}
```

Without `auto_suspend` an active tenant is refused with `409`. Tenants on a
plan with self-service restore start one from their own Backups page; that path
always suspends and resumes. Suspending the account also suspends its user, so
the tenant is signed out while the restore runs.

The API answers `202 Accepted` with the new `running` row from
`backup_restores` and runs the restore as a background job with a 6 hour limit.
A closed browser tab or a proxy timeout does not stop it. The owner follows
progress in the Backups page's Activity column. Each admin catalog entry includes
its latest restore as `last_restore`, including suspension and resumption errors
and interrupted jobs that have no agent progress event. The tenant sees the outcome as
the last restore on their Backups page when they sign back in. One restore runs
per tenant at a time, and a restore and a node migration of the same tenant
refuse each other with `409`.

Listing, browsing and restoring selected paths each have a 6 hour limit.
A restore during a node migration shares the migration's 12 hour limit.

The restore keeps its account claim through resumption and outcome recording,
including after cancellation. A worker whose claim was released cannot resume
the tenant or overwrite the recorded outcome. If recording the outcome fails,
the job reports an error; a row still marked running is handled by the stale sweep.

The suspend has to reach the agent before the restore starts, because the agent
refuses to restore a site it still serves. If the agent does not confirm, the
restore stops there and the tenant is put back online.

The agent restores into a staging directory and checks the snapshot manifest
before it reloads any database or replaces the home directory. A failure before
that point leaves live data untouched, so a tenant the restore suspended is
reactivated, account and user both. This covers an unreachable node, a snapshot
the node cannot read, and an agent that rejects the request. The tenant stays
suspended on purpose, with `left_suspended` set on the restore row, when:

- the restore failed while reloading databases or replacing files, so the site
  may be half restored;
- the call to the agent was cut, timed out, or hit the job's time limit, or the
  panel shut down mid-restore, so its effect on live data is unknown;
- the owner restored a tenant that was already suspended, or turned off
  `auto_resume`.

Check the site, then activate the account from the Accounts page.

## Tenant php.ini overrides

Tenants override a fixed set of php.ini directives from the account panel's
Runtime page. The agent writes each override into the tenant's php-fpm pool
file as a `php_admin_value` line, so the panel accepts only plain values of the
directive's kind and answers `422` for anything else:

| Directives | Accepted values |
|---|---|
| `memory_limit`, `post_max_size`, `upload_max_filesize` | a byte count with an optional `K`, `M` or `G` suffix, within the panel's cap |
| `max_execution_time`, `max_input_time`, `max_file_uploads`, `max_input_vars`, `error_reporting`, `default_socket_timeout`, `session.gc_maxlifetime` | an integer, within the panel's cap |
| `display_errors` | `on`, `off`, `true`, `false`, `1`, `0` |
| `date.timezone` | a time zone name such as `Europe/Bucharest`: letters, digits, `_`, `+`, `-` and `/`, starting with a letter, at most 128 characters |

All override values are limited to 128 characters after trimming surrounding
whitespace, including zero-padded numbers. Size caps apply to the exact byte
count, including values written in bytes or with a `K` suffix.

The directive list matches the agent's allowlist; a directive the agent does
not accept would fail the tenant's provisioning, so add new ones on both sides.
Earlier releases checked `date.timezone` only for length. Upgrading drops any
stored override that is outside the list or does not match its kind, so a
value saved before the check cannot inject a pool directive.

## Audit tenant usernames

Account creation refuses usernames the agent will not provision (see
[Security](security.md#tenant-usernames)), but accounts created before that
check can still hold one. Run this against the panel database to list them;
the reserved list matches `core/internal/service/tenant_username.go`:

```sql
SELECT u.username, a.id AS account_id, a.status
  FROM users u
  JOIN accounts a ON a.user_id = u.id
 WHERE u.role = 'account'
   AND u.status <> 'deleted'
   AND (u.username !~ '^[a-z][a-z0-9_-]{0,31}$'
        OR u.username LIKE 'systemd-%'
        OR u.username IN (
         'adm', 'amavis', 'apache', 'audio', 'avahi', 'backup', 'bin', 'bind',
         'cdrom', 'chrony', 'clamav', 'clamupdate', 'crontab', 'csm', 'daemon',
         'dbus', 'dialout', 'dip', 'disk', 'dnsmasq', 'docker', 'dovecot',
         'dovenull', 'etcd', 'fax', 'floppy', 'ftp', 'games', 'gnats', 'halt',
         'haproxy', 'httpd', 'input', 'irc', 'keepalived', 'kmem', 'knot',
         'kvm', 'list', 'lp', 'lxd', 'mail', 'man', 'mariadb', 'memcache',
         'memcached', 'messagebus', 'mysql', 'named', 'netdev', 'news', 'nginx',
         'nobody', 'nogroup', 'nsjail', 'ntp', 'opendkim', 'operator',
         'patroni', 'pgbouncer', 'plugdev', 'polkitd', 'postdrop', 'postfix',
         'postgres', 'proxy', 'redis', 'render', 'root', 'rpc', 'rpcuser',
         'rspamd', 'sasl', 'sgx', 'shadow', 'shutdown', 'spamd', 'src', 'ssh',
         'ssh_keys', 'sshd', 'ssl-cert', 'staff', 'statd', 'sudo', 'sync',
         'sys', 'syslog', 'tape', 'tcpdump', 'tss', 'tty', 'users', 'utempter',
         'utmp', 'uucp', 'uuidd', 'video', 'vmail', 'voice', 'wheel',
         'www-data'
        ))
 ORDER BY u.username;
```

Each row needs operator remediation. Before suspending, migrating or
terminating a flagged account, verify that its node's agent enforces the
reserved-name checks, including during deletion and tenant jobs. An older
agent can act on the host's system account instead of a tenant. Do not
disable those checks or delete the colliding system user or group.

Record the account ID and resource inventory, and take independent backups
of data verified to belong to the tenant. The panel cannot rename a tenant;
create a replacement under a valid name and restore its sites, mail and
databases under the new identity. Moving the old account between nodes
preserves its username and does not fix the collision.

Verify the replacement and complete manual cleanup of the old tenant's
resources on the node before terminating its panel account. Termination
hard-deletes the panel inventory without waiting for agent cleanup, and a
guarded agent can refuse cleanup for the old name. A successful panel
response therefore does not prove the old resources were removed. Preserve
host-owned files, services and identities throughout the cleanup.

## Account migration between nodes

Account migration uses the same restic backup pipeline as tenant restores. The
source and destination nodes must both have backups enabled and must point at the
same remote repository URL, S3 endpoint/bucket/region, and restic passphrase. The
destination may use different object-store credentials as long as they can read
and write the same repository.

Run from the panel host:

```bash
phpanelctl migrate-account <account-id> --to-node <destination-node-id>
```

The workflow records a row in `account_migrations`, suspends the tenant and
waits for the source agent to confirm even if the panel already marks it
suspended, takes a fresh source snapshot, moves the panel account pointer to
the destination while the tenant is still suspended,
pushes the destination desired state, restores the snapshot on the destination
agent, reactivates the account if it was active when the migration started, and
then deletes the tenant on the source node. Activation and deletion wait for
the agent's result before the migration releases its claim on the account.

Only one migration per account can run at a time. A second request is refused
until the first finishes or its row is failed as `interrupted`.

A node that a migration ran onto or off can be deleted once the migration has
finished; the migration history keeps the node's id. Deleting a node while a
migration that names it is still running gets `409 node_migration_in_progress`.
The same holds for cPanel imports: while a pending or running import targets
the node, delete gets `409 node_cpanel_migration_in_progress`.
Concurrent migration or import admission cannot bypass these deletion guards.

DNS follows a completed migration, an owner changing the node under Accounts,
or a plan change that assigns or releases dedicated addresses. The panel updates
site records pointing to the previous addresses and removes the old AAAA records
if the account loses its dedicated IPv6 address. Mail records follow separately.
Migration provisioning defers mail DNS until cutover. A rollback updates DNS if
the account returns with different addresses. The migration CLI waits for DNS
and agent pushes before exiting and reports their failures.

Records the tenant aimed elsewhere, such as a CDN, stay in place.
The default `@` and `www` A records, and the A record for a new
subdomain, are only created where the name has no A, AAAA or CNAME record yet,
so domain creation and Push config never add the node's address next to a record
the tenant published. These checks and writes hold the zone lock so concurrent
tenant edits are preserved. Delayed mail DNS results are discarded if the
account has moved since the agent was queried. Concurrent node changes reconcile
addresses to the latest committed placement.

The admin API exposes the same service with:

```http
POST /api/admin/accounts/{account_id}/migrate
Content-Type: application/json

{"to_node_id":"00000000-0000-0000-0000-000000000000"}
```

The API answers `202 Accepted` with the new `running` row once the move passes
validation, and runs the move as a background job with a 12 hour limit. The job
does not depend on the request: a closed browser tab or a proxy timeout does
not stop it. A second request for the same account gets `409` with
`account_migration_in_progress`.

A refused move answers with a code and no other text; the cause is in the
panel log. `409`: `restore_in_progress`, `account_already_on_node`,
`migration_node_unavailable` (the current or the chosen node is missing or
has no agent address), `node_dns_only`, `node_unsupported` (see
[static sites](#static-sites-in-moves-restores-and-imports)), and
`backup_repository_mismatch`, which also returns the failed row as
`data.migration`. `404`:
`account_not_found`. A destination without a free IPv4 address for a dedicated
plan returns `422 no_dedicated_ip_available`. Shutdown returns
`503 panel_shutting_down`. Anything else is
`500 account_migration_failed`.

A failure before the source delete is sent rolls the migration back. The panel
confirms suspension if destination activation was attempted, points the account
back at the source node, and reactivates it when it was active before. Only then
does it delete the destination copy, so slow cleanup cannot delay source
recovery. This covers the source agent not confirming the suspend, a failed
snapshot, restore, or activation, the job hitting its time limit, and a clean
panel shutdown during the move. The rollback runs even after the job is
cancelled and keeps heartbeating until it finishes. Agent or database failures
during rollback are recorded alongside the original error on the migration.
The tenant can stay suspended when:

- the destination agent does not confirm suspension after an activation
  attempt. The panel retains both copies and leaves the source suspended
  because the destination may still accept writes;
- the rollback cannot load or update the account row to point it back at the
  source. Neither copy is deleted, and the operator must restore placement
  before reactivation;
- the panel process dies mid-move. The stale sweep then fails the row as
  `interrupted` and leaves the phase it stopped in. Check the account's node
  and status against that phase before reactivating it or starting a new
  migration;
- the source agent rejects reactivation. The panel status may already say
  active; check the migration error and confirm the agent's actual state.

Once the source delete is sent the move is never rolled back, because that
could delete both copies. If deletion fails or cannot be confirmed, the row
fails at `deprovisioning_source` and the destination remains in place. Check
and clean up the source before migrating the account again. A run whose claim
was failed by the stale sweep stops without rollback, since another run may
already own the tenant.

Backup catalog rows keep the node that took the snapshot. Restoring a snapshot
taken before a migration runs on the node that hosts the account now, and only
when that node has backups enabled and its backup config names the same remote
repository, endpoint, bucket, region, and passphrase as the node that took it.
The settings must match exactly, including whitespace. Backups may be disabled
on the old node; its saved repository settings are still needed for this check.
Matching local paths on different nodes do not establish shared storage, so
local repositories only support same-node restores. Otherwise the panel refuses
the restore before it dials any agent.

Owners can inspect migration history and in-flight phases in the admin UI under
Migrations. The table is backed by `account_migrations` and refreshes
periodically while long-running moves are active. Each row shows the current
phase as a progress bar with the last update timestamp, so operators can tell
whether a migration is still advancing without opening raw database rows.

## Operational reports

The admin Reports page stores daily operational summaries derived from retained
fleet events. Opening the page generates or refreshes the selected range, then
persists event totals, severity totals, service-down counts, and backup failure
counts in `operational_reports` for later review.

## Orphans and drift

Every `PHPANEL_ORPHAN_SCAN_INTERVAL` (default `1h`, `0s` disables), the panel
asks each healthy agent for its resource list and compares it with what the panel
expects on the node: every live account homed there and its domains,
subdomains, mailboxes, forwarders, databases, database users, and cron jobs.
Resources are matched by the name the agent uses: the domain name, the
subdomain's full host name, the mailbox address, `<source>:<destination>` for
a forwarder, `<engine>:<username>` for a database user, and the cron job id.
Deleting a forwarder orphan removes only that destination of its source.
Forwarder ownership checks preserve the destination local part's case, and
adoption requires the agent to return the requested source and destination.
Soft-deleted rows do not count as panel resources. The scan expects
forwarders only for verified domains.

A resource only the agent holds becomes an `orphan_detected` event; one only
the panel holds becomes `resource_missing`. Both appear on the admin Drift &
orphans page. A scan that no longer finds a drift resolves its older event, so the
row leaves the page and stops feeding the `orphan_unresolved` alert. If the
same drift is found again after its event was resolved, the event is reopened.
Events received during a scan are left for the next scan to check.

The panel also re-sends what an agent is missing. When a change made in the
background cannot reach the agent, or a scan finds a `resource_missing`
resource, the panel replays the account's current state to its node one minute
later, then retries after 5, 15 and 30 minutes. The replay only sends changes
to the agent: it fires no webhooks and does not recreate DNS records the
tenant removed. It finishes pending mail DNS for verified domains after a
failed verification delivery or mailbox setup, including a mailbox the scan
finds missing. Once published, those records are not recreated by retries
for other resources. Each delivery
checks current state after waiting for live changes, so removed resources stay
removed and current account status is preserved. A background failure during
a repair queues another pass. An agent rejection stops that retry sequence.
A later scan or new failure can schedule another repair. Unfinished mail DNS
is remembered for that later repair until the panel restarts; it does not
extend the retry sequence. The scan cannot detect missing DNS for a mailbox
already on the agent, or an update or deletion that never reached it. Databases and database
users are not replayed, because the panel does not keep their passwords; a
missing one stays on the Drift & orphans page until it is recreated.

When a node's agent comes back, its first heartbeat after the heartbeat had
gone stale, or a positive uptime sample confirming an agent restart, makes
the panel replay every account on the node the same way, once for that return.
This is the state Push config sends, with the replay rules above, so a domain
added while the agent was offline reaches it without operator action. A node's first
heartbeat, and one whose previous heartbeat arrived before the panel process
started, do not count: the panel was away then, not the agent. At most four
nodes replay at once; the others wait their turn. A failed replay is logged;
the account repairs and the scan above still cover what it missed.

Delayed heartbeats cannot replace newer health snapshots. Zero uptime can
also mean sampling failed, so the panel retains the last known uptime until
a positive sample arrives; liveness still updates on every current heartbeat.

An `orphan_detected` row can be deleted from the agent or adopted into the
panel:

- Delete fails with 409 `resource_owned_by_panel` when a live panel row on any
  account owns the name, compared without case. Domains and subdomains share
  web-server names. Database owner logins also count as database users, and
  `mysql` and `mariadb` share that login namespace. Deleting an orphan database
  also checks its agent-reported owner login, since the agent drops both.
  The agent removes files, mail entries, and databases by name, so deleting a
  stray copy would also remove the live one. Tenant orphans cannot be deleted
  from this page. A live tenant must be homed on the reporting node; resources
  of missing or deleted tenants can still be cleaned up.
- Adopt creates the missing panel row without pushing anything back to the
  agent. The same ownership checks prevent adopting a name already in use.
  The tenant must exist, must not be deleted, and must be homed on the node
  that reported it, or adoption is refused. A foreign-node tenant returns
  409 `tenant_not_homed_on_node`. Database users and cron jobs cannot be adopted.

Removing a domain also removes its forwarders, mailboxes, and subdomains in
the panel. Node deletions are attempted with children before the domain; a
failed push is logged and does not stop the remaining attempts. A change may
already be applied when another tenant stage fails, including ACME for another
domain. Use Drift & orphans to clean up deletions that did not take effect.
A previously provisioned mailbox left on the node keeps working until removed.
Queued deletes skip names recreated before delivery. Earlier releases left
children in place.
The domain's document root and the databases of apps installed under it are
removed only when no other live domain or subdomain of the account serves that
directory or a directory inside it. A parked domain never removes files. The
delete response and its audit entry record `files` as `wiped`, `shared`,
`kept` (`keep_files=true`), or `failed` when cleanup could not be confirmed.
Domain removal commits before data cleanup. Cleanup checks the remaining
sites while blocking new domains, subdomains, and document-root changes for
that account until the wipe returns. Closing the browser does not cancel
committed cleanup or deletion delivery. Failed wipes retain linked databases;
check the panel logs and clean up remaining data manually. Repeating a delete
for a removed domain returns 404 and does not retry data removal.

A domain that had a static site also has its versions in `sites/<domain>`.
Without `keep_files=true` that folder is deleted too, also when static hosting
was turned off before and the versions were kept. The folder the domain used
before its first deploy stays, with the databases linked to it. For domains with
versions, `files` says `scheduled` for a deletion that
was queued, `shared` when another site of the account serves from the folder,
and `kept` when it was asked to stay or overlaps the folder from before. The
panel deletes a queued folder once the server has dropped the domain, and
tries again after 15 seconds up to every hour until it is gone, also after a
restart of the panel. While the account is suspended the deletion waits. It is
dropped, and the files stay, when the domain was added again, when another
site uses the folder by then, when `sites` is a link, and when a backup of the
account is restored first. `static_site_removals` holds what is still queued,
with the last error. Versions copied into the folder with the file manager,
on a domain whose static hosting is off, are not known to the panel and stay.
Forwarder deletes name both the source and destination. Deploy the companion
agent support before relying on destination-specific deletion; it also keeps
multiple recipients in one alias map entry. Queued forwarder creates are
discarded after the forwarder or its parent domain is removed.
Failed panel-side forwarder deletions return an error without publishing
deletion events or a successful deletion audit.
Migration 000173 retires those leftover panel rows, but a migration cannot
reach the nodes. With the orphan scan enabled, their copies on a node show up
as `orphan_detected` mailbox, subdomain, or forwarder rows; delete them from
the Drift & orphans page. Until then the node keeps serving them, and a node
that refuses mail on domains the tenant does not hold fails that tenant's mail
changes.

## CSM security monitoring

A node installed while the panel has an `ENCRYPTION_KEY` runs CSM, and CSM
reports to the panel: signed findings to `/api/csm/agents/<node-id>/findings`
and, before each automatic block, a verdict callback. The wire contract is in
[Panel-Agent Contract](panel-agent-contract.md#csm-http-surface). High and
critical findings alert through the `csm_finding` rule (see
[Alerting](alerting.md)).

The retention prune (`PHPANEL_RETENTION_PRUNE_INTERVAL`) also deletes CSM
findings CSM last reported, and verdict callbacks received, more than
`PHPANEL_CSM_RETENTION_DAYS` days ago (default `90`; `0` keeps them forever).
It deletes in batches of 5000 rows, so the first prune of a large backlog does
not hold one long transaction.

### Automatic blocking

The install script writes `provisioners.security.csm_config.auto_response`
into a new node's `/etc/phpanel/agent.yaml` from the panel's
`PHPANEL_CSM_AUTO_RESPONSE` (default `false`). This is the panel-side default
for the agent's existing switch, not a separate control.

- Off: CSM only reports. Findings reach the panel; nothing is blocked.
- On: the agent turns on CSM's firewall and automatic blocking. CSM blocks
  attacking addresses, escalates repeat offenders to subnet and permanent
  blocks, and asks the panel's verdict callback before each block. The agent
  declares the node's own ports to the firewall (SSH, the webmail DAV
  listener, the outbound control channel), so the node stays reachable; the
  panel reaches the agent through CSM's `infra_ips`. A database cluster
  member turns the firewall on only when CSM can pass keepalived VRRP and
  the agent knows the other members' addresses.

`PHPANEL_CSM_INFRA_IPS` (comma-separated IP addresses or CIDR ranges, default
empty) fills `csm_config.infra_ips` the same way: addresses CSM never blocks.
List the admin addresses there before you enable blocking. CSM blocks every
SSH login from an address outside `infra_ips`, and the agent adds only the
panel's own hosts. Without an admin address the agent keeps CSM's firewall
off and auto-response in visibility mode, and logs a warning. The panel
refuses to start with an entry that is not an IP address or CIDR range, or
with a range covering every address (`0.0.0.0/0`, `::/0`, including the
IPv4-mapped equivalent `::ffff:0:0/96`). The installer writes IPv4-mapped
addresses and ranges as IPv4 before the agent checks for a separate admin
address. Mapped ranges broader than `/96` are rejected; use IPv4 CIDRs
for IPv4 admin networks.

On a panel installed with `deploy/bare-vm`, set both variables in
`/etc/phpanel/operator.env`, not `/etc/phpanel/env`: every installer run
rewrites the panel env, and an upgrade would drop them.

The variables only change what new install scripts write. A node already
installed keeps the values in its `agent.yaml`: set `auto_response` and
`infra_ips` there and run `systemctl restart phpanel-agent`, which re-renders
CSM's configuration.
The node's blocks are listed, checked and lifted through
`/api/admin/nodes/<node-id>/csm/...` (see
[Panel-Agent Contract](panel-agent-contract.md#admin-api)), or from the
Security page below.

### Security page

The Security page in the admin panel reads the same API, in four tabs. Its node
selectors include the whole fleet:

- Findings: newest first, filtered by node, minimum severity, check,
  attacker, account and a start time. Click an attacker or an account to
  filter by it. Click a message for the finding's details and the payload CSM
  sent. Apply and Clear restart at the first page, even if the filters are
  unchanged.
- Attackers: findings grouped by attacker across the fleet over the last
  hour, 24 hours or 7 days, attackers seen on more nodes first. Click one to
  open its findings.
- Blocked IPs: one node's active CSM blocks. When the node's CSM firewall is
  off, the page says so: blocks are recorded but not enforced. An unban first
  lists every block that covers the address. If one of them is a subnet,
  lifting the address lifts the whole subnet. A subnet row's Unban sends the
  subnet's network address. Confirming an unban checks the covering blocks
  again, including on retries. If they changed, review the updated list and
  confirm again. Every unban is written to the audit log. A node without CSM
  shows "CSM is not enabled on this node".
- Verdicts: the verdict callbacks the panel answered, filtered by node.

Failed findings, attacker and verdict requests offer Retry. Rows from a previous
filter or page are hidden while loading and after a failed request. Previous
remains available if a later page is empty. If the node list fails to load, its
error offers Retry above the tabs.

## Quota enforcement

Agents report tenant disk, bandwidth, CPU, process, and error counters through
the `tenant_usage` event stream. The panel rolls those values into the account
row for dashboards and alerting.

Apply migration 211 before enabling exact reports on nodes. The panel stores
cumulative origin bytes in `account_traffic` by UTC calendar month. Lower replays
cannot decrease a month's total. Late previous-month corrections update history
only. A report without a month is ignored after the current month's exact
snapshot arrives. The service API exposes up to 12 months. Back up the agent
meter database and transfer it with the account if relocating mid-month.

Each exact reading rounds up to MiB in the legacy account column. This keeps
the account active at the cap and detects the first byte over it on the next
report. When an active account's reported
`bandwidth_used_mb` exceeds its effective cap, the panel suspends the account,
sets its `suspension_reason` to `bandwidth`, and emits the normal tenant status
change: the owning agent applies it and `tenant.status_changed` webhooks fire.
An agent with traffic-page support renders a branded, localized HTTP 503
page for a traffic-only suspension. The public page keeps the reason private.
A concurrent billing hold selects the generic page. Applying a package whose
traffic allowance covers usage can lift the traffic suspension while preserving
other holds. No volume is created or expanded by a package change.

The first report at or below the cap lifts that suspension the same way. That
happens when the agent's monthly counter resets, or on the next report after
the cap is raised. Only the enforcer's own suspension is lifted. An operator
suspension stays until an operator activates the account. An owner suspension
set over a bandwidth suspension takes it over; a reseller suspension does not.
Settings edits cannot
restore a cleared bandwidth reason, and queued bandwidth activations cannot
override a newer status. An overwrite restore takes ownership of a bandwidth suspension
and requires explicit activation after verification. Running restores and
migrations also block automatic activation. Suspensions set before `suspension_reason`
existed carry no reason and are not lifted automatically. Account-level
bandwidth overrides take precedence over the plan value. A bandwidth limit of
`0` means unlimited and never triggers automatic suspension.

Plan count limits cover domains, parked domains, subdomains, mailboxes,
forwarders, databases, and database users; an account override takes
precedence over the plan value where one exists, and `0` means unlimited. The
panel counts and inserts in one transaction that holds a lock on the account
row, so concurrent requests for the same account are checked one at a time and
a burst cannot create more than the limit. Requests over the limit fail with a
403 and a `<resource> limit reached (count/limit)` message. App and WordPress
installs that create a database count against the database limit. Concurrent
shared-database installs reuse one slot, including when it is the last slot.
The shared database and its install record commit together; a failed install
cannot remove a database another install uses.
Orphan adoption follows the same limits and leaves refused orphans unresolved.
cPanel imports report over-limit resources as errors without creating them;
choose a plan with enough capacity before importing.

Owners and resellers can change an account's plan from the account list or the
account edit flow. The plan change updates both the account metadata row and
linked login user in one transaction, then emits the normal account update event
so the owning agent receives the new resource limits.

A reseller works inside the ceiling plan the owner assigned to them. Every
account a reseller creates or imports needs one of the reseller's own plans,
since an account without a plan has no limits. Each limit on a reseller plan
and each limit override on a reseller's account must be within the ceiling.
Because `0` means unlimited, a field the ceiling limits cannot be `0`; a field
the ceiling leaves at `0` stays open. The memory check compares the enforced
value: `vmem_mb`, or `memory_mb` when `vmem_mb` is `0`.

A reseller can suspend and reactivate their own accounts, from the account list
or with the `status` field of the account edit, which accepts only `active` and
`suspended`. A reseller suspension is recorded with the `reseller` suspension
reason, and a reseller can lift only those. A suspension the owner, a restore
or migration, or the bandwidth enforcer set returns `403 suspension_not_owned`
to the reseller, and suspending such an account again leaves it unchanged.
A running restore or migration refuses every reseller change to the account
with `409 account_busy`, as described under Backup, restore, and migration
jobs. Settings, overrides, plan and status in one account edit are saved
together. A rejected edit leaves them unchanged.
Agent updates and webhooks carry the committed state. An explicit plan choice
is checked against the current account plan, including after a concurrent edit.
Resellers may keep an owner-assigned plan but cannot switch to one they do not own.
Owners using reseller routes retain owner suspension permissions.
Deleted accounts are not reachable through the reseller routes.

Reseller account forms wait for every plan page and the account details before
allowing edits. If either load fails, Retry reloads both. Leaving the form stops
further plan pages from loading.

Tenants can choose a document root while adding an addon domain. Parked domains
can point at an existing hosted domain's document root, which makes the parked
hostname serve the same site without duplicating files. Tenants can also edit a
domain's document root from the domain detail page. The panel accepts
tenant-relative paths only, rejects absolute paths and `..` traversal, stores
the normalized path, and emits a domain update so nginx/runtime state on the
agent is re-rendered.

The panel remembers which domain a parked domain shows. A parked domain added
on another domain, or pointed at one later with `alias_target_domain_id` on
`PATCH /domains/{id}/document-root`, follows that domain; a request that also
sends a `document_root` is refused with `alias_target_or_document_root`. Giving
the parked domain a folder of its own, removing the domain it shows, or moving
that domain to another folder ends the link and leaves the parked domain on
its folder. A cPanel import and an orphan adoption link a parked domain when
exactly one main or addon domain of the account serves its folder.

Subdomain document roots follow the same rules and are required. A subdomain
may also be given the absolute path of a directory inside the account's own
home (for example `/home/<user>/public_html/blog`); the panel stores it in the
same home-relative form. Any other absolute path, the home directory itself
(including `.` and `./`), and `..` traversal are rejected. The agent enforces
the same boundary again before it renders nginx, PHP-FPM, or ACME paths.
For scheduled commands, the panel resolves relative folders under the
account home. An empty domain root means `public_html`. Absolute roots
from imports keep their original paths. The panel saves the scheduled
jobs and the ready status together so uninstall can find every job.

Each app install records the folder it was sent to
(`installed_apps.document_root`): the domain's root at that moment plus the
install path, or the subdomain's root. Uninstall and the cron jobs added when
the install finishes use that folder, so changing a domain's root later, which
stays allowed, does not move them. API answers do not show it. A subdomain
install without a recorded folder uses the subdomain's root, which cannot
change.

Migration 000205 fills in the folder for older installs as follows.
Subdomain installs use the subdomain's nonempty root. Domain installs use
the current root only if the audit log shows no root change since one hour
before installation and either condition holds.

- The last recorded change set the current root.
- There is no recorded change and the root is an absolute path inside the
  account home or a default (`public_html`, `public_html/<domain>`, or empty).

Other folders stay unknown (NULL), including those of installs stored by
the previous panel version during an upgrade.

One risk remains: audit entries can be missing, so when a root was changed
after the install, the entry of that change was lost, and the current root is
`public_html`, `public_html/<domain>` or the root of the last recorded change,
the recorded folder is the new one. If you know of such a domain, set
`document_root` of its installs to NULL before anyone uninstalls them.

`DELETE /api/account/domains/{id}/apps/installs/{installID}` empties the folder
of the install, or removes it for an install on a path, but only when the node
has confirmed that the install finished and wrote its files (status `ready`
without `wrote_nothing`); for any other install it removes the record, the
app's own new database and its cron jobs and keeps the files. For an install
still marked `installing` with a job ID, the panel asks the node first. It answers 409
`app_install_in_progress` while the install runs and 502
`app_install_state_unknown` when the node does not answer, and changes nothing.

Without a job ID, the panel cannot ask the node. For the first 16 minutes
the status stays `installing` and uninstall returns 409 `install_in_progress`.
After that, the next status check or uninstall marks the install `unconfirmed`.
The files stay in place. Only uninstall removes the app's own database.

Uninstall also returns 409 when it must not empty the folder:

- `app_folder_unknown`: the panel does not know the folder.
- `app_folder_shared`: the folder is also the folder of another live domain or
  subdomain of the account or of another installed app, WordPress included, or
  contains one, or another app of the account is in an unknown folder.
  `data.blocked_by` names the first one found, when the panel is certain what
  it is: `kind` (`site`, `app` or `app_unknown_folder`), `name`, and `app`. An
  install inside another site's folder is normal and is not refused. Parked
  domains that show the same site and apps of deleted domains do not count.
  An unfinished install can reserve a folder before it appears in the app
  list. For imported subdomains the panel also checks the absolute folder
  recorded with the database.

After these two answers, `?keep_files=true` removes the record, the app's own
database and its cron jobs and leaves every file in place, for the tenant to
delete with the File Manager; for an install whose files the panel can delete
it answers 409 `app_keep_files_not_needed`. The domain page offers "Remove from
the panel, keep the files" after either answer.

Files that were kept must be deleted before the app is installed there again:
the node installs nothing where it finds an earlier install, and the record is
marked `wrote_nothing`. An install that got its own new database then ends as
failed. Cleanup removes only the database created for that install. If another
app now uses it, the account keeps it as an ordinary database. If the node
cannot confirm removal, retry by uninstalling the failed entry.
Earlier releases stored an install over existing files without the mark.
Uninstalling such an entry still deletes those files.

`GET` on the same address answers with the status of an install: `installing`,
or one of the final `ready`, `failed` and `unconfirmed`. Only a failure that the
node confirms removes the app's own new database. When the node no longer knows
the install, after a restart of its agent or about an hour after the end, or the
account has no node, the status is `unconfirmed`: the site may work, so the
panel deletes nothing. Uninstalling such an entry keeps its files and removes
its database. This protection holds only when every panel instance runs this
version: an instance of the previous one still drops the database of an
`installing` entry whose job the node does not know, and treats an
`unconfirmed` entry like any other at uninstall, so it may delete its files.

The account stays locked while the node removes the files, for at most 30
seconds. A removal that takes longer goes on at the node, but the panel no
longer waits: it answers 502 `uninstall_incomplete_retry` and keeps the record.
Until the uninstall has been repeated with success, do not create a site in
that folder. The audit entry of an uninstall has the folder sent to the node
(`document_root`) and `keep_files`.

Deleting a subdomain or a mailbox keeps its row, marked deleted, for history
and frees the name: a new subdomain with the same prefix, or a new mailbox with
the same address, can be created on the domain. A recreated mailbox is a new
row, so webmail settings and indexes from the deleted one do not carry over.
The node keeps a deleted mailbox's stored mail in the tenant's home, so a
mailbox recreated at the same address sees that mail again.
Delayed provisioning and DNS events for a deleted row cannot change its
replacement. Creating a resource may wait for an earlier operation on the
account to finish before the name can be reused. Mailbox and subdomain
deliveries, including subdomain DNS updates, share one queue: one delivery
per account and at most eight concurrent deliveries per panel process.
Queued deliveries do not hold database connections. A background delivery's
timeout starts when it leaves the queue; synchronous callers can cancel
their queue wait through their request context.

The same page exposes per-domain HTTP redirects. Redirects are stored as
tenant-owned rows and included on every domain push to the agent. A `/`
redirect with preserve-path enabled acts as a whole-domain redirect; other
entries with an absolute `http`/`https` target are exact path redirects unless
preserve-path is enabled. A source ending in `/*` redirects a whole folder, and
`:splat` in its target carries the rest of the path; a target may also be a
path on the same site. Folder and same-site redirects keep the query string
unless the target supplies one. Exact redirects take priority over folders.
Turn off preserve-path for folders and same-site targets. The panel refuses
`:splat` without a `/*` source and path targets that lead back into the source.

A protected folder may not contain spaces, quotes, `..` or any of `?#;${}`, and
may not have the same path as a redirect. A new path is typed as the folder is
named, without percent codes such as `%20`. A folder stored by an older version
that breaks the first rule is left out of the web server configuration, so it
does not hold up the account's other changes. The Protected folders tab shows it
as not protected.

The Site rules tab holds the domain's own rules, stored as rows in
`domain_site_rules` and sent on every domain push:

- Headers: a name and value sent on every answer under a path. A path ending
  in `/*` covers a folder and everything in it. Headers the server owns, such
  as `Set-Cookie`, `Content-Type` or `Location`, are refused. The server
  omits `Cache-Control` on errors.
- Blocked paths: answered with 403. The whole site cannot be blocked here.
- PHP app folders: a folder whose missing files go to its own PHP file, such
  as `/blog` to `/blog/index.php`. They apply to PHP sites only. The panel
  refuses one at or inside a password-protected folder, and one on a folder
  with a folder listing rule or a matching preserve-path redirect, in both
  orders. Empty path segments are invalid.
- Browser caching: one switch that lets browsers keep images, styles, scripts
  and fonts for 30 days. The server disables this default when the domain
  has IP access rules.
- Preferred name: `www` or the bare name, on a main or addon domain. The node
  serves both names and redirects the other one to it. The panel refuses it
  while `www.<domain>` exists as a domain or subdomain, refuses such a name
  while the setting is on, and requires an uploaded certificate to cover both
  names.

Static sites take headers and blocked paths from `pidgin.toml`; panel
redirects and the preferred name still apply to them. The routes are
`GET`/`POST /api/account/domains/{domainID}/site-rules`,
`DELETE /api/account/site-rules/{ruleID}` and
`PUT /api/account/domains/{domainID}/site-settings`. Only listed rules can
be deleted by ID. Use PUT to replace both settings together.

Tenants can also set custom error pages for HTTP 403, 404, and 500 on a domain.
Each override is stored as a tenant-owned row holding the raw HTML (one per
status code, capped at 64 KiB) and is included on every domain push. The agent
writes the HTML into an internal per-domain directory on the node and points
nginx `error_page` at it, so the custom page is served in place of the default
for that status. Clearing or deleting an override restores the default page. The
domain detail page has an Error pages tab to edit each override, backed by
`/api/account/domains/{domainID}/error-pages` (`GET` to list, `PUT /{code}` to
set, `DELETE /{code}` to remove).

WordPress installs listed on the domain Apps tab can be updated in place. The
panel first takes a normal account backup and records the backup catalog row;
only after that backup succeeds does it call the agent's WordPress update RPC.
If the pre-update backup fails or backups are disabled for the node, the update
is refused.

The page sends `{"path": "", "background": true}` and gets 202 with a
`backup_id` while the backup runs, for up to 12 hours. It repeats the request
with that `backup_id` until the answer is 200. Leaving the domain page while
the backup runs stops polling. The backup finishes without updating WordPress.
Leaving after the update starts does not undo it. A finished backup can
be used for one hour. An account has one such backup at a time: a second start
gets the id of the one that runs. A panel runs four of them at once and answers
503 `wordpress_update_busy` to more. Without `background` the backup must finish within the
request, in five minutes.

The same list shows the current plugin and theme inventory reported by the
agent through wp-cli, including available update versions. Inventory failures
are shown per install so one broken WordPress tree does not hide other installs
on the domain.

Each WordPress install also records the folder it was sent to
(`databases.document_root`), and uninstall, update and the list use that folder
after the domain's root changes. The links in the list still open the domain,
which may show another site by then. Migration 000206 filled in existing
installs by the rules of migration 000205 above, with the same remaining risk;
installs of deleted domains and those stored by a panel of the previous version
stay unknown (NULL). For an unknown folder, list and update look in the
domain's current root. An update first checks, like an uninstall below, that the
WordPress there is this one, and otherwise answers 409
`wordpress_update_not_found`.

`DELETE /api/account/domains/{id}/install/wordpress` works only on a WordPress
the panel has a record of. For any other, one uploaded by hand included, it
answers 404 `wordpress_install_not_found` and deletes nothing, so sending the
same uninstall twice never removes what is in the folder by then.

The panel locks the account and the WordPress database record while it checks
the folder and waits for the node to remove the files. A separate request to
delete the database waits for this check and removal to finish.

The following cases return 409 without deleting anything, with one exception
in the last case.

- `app_folder_unknown`: the panel does not know the folder.
- `app_folder_shared`: the folder is also the folder of another live site or
  install of the account, one of them is inside its `wp-admin`, `wp-content` or
  `wp-includes`, or another install of the account is in an unknown folder;
  `data.blocked_by` names the first one, as for apps. The node removes only
  WordPress's own files, so sites in other folders inside it do not count. In
  the same way a WordPress in an unknown folder blocks the removal of the files
  of the account's other apps.
- `wordpress_files_not_found`: the folder has no `wp-config.php`, or one that
  names another database. The site may have been moved and still use this one.
- `wordpress_files_unreadable`: the `wp-config.php` there cannot be opened, or
  does not say in plain text which database it uses (`DB_NAME` from the
  environment, from another file, or defined twice with different names).
- `app_install_in_progress`: the panel has no answer of the node to an install
  started less than 10 minutes ago.
- `wordpress_managed_as_app`: an installed app owns the database; uninstall that
  app instead.
- `wordpress_database_in_use`: an app on any live domain of the account was
  installed into this database; `data.blocked_by` names it. Uninstall it first.
  The panel checks this again right before it drops the database. If an app was
  installed into it while the node removed the files, only the database and the
  record are left; `data.files` is then `wiped`, and the next uninstall after
  that of the app finishes.

After one of the first four, and after a 502
`wordpress_uninstall_failed_on_agent` that left the WordPress in place, for
example because its folder is a link, `?keep_files=true` drops the database,
removes the record and leaves every file in place; for a WordPress the panel can
remove it answers 409 `app_keep_files_not_needed`. The domain page offers this
only after such an answer.

The panel makes up the database name for each install and only the node gets it,
so the name in `wp-config.php` also proves which files belong to installs from
before this release. Comments in that file do not count. Only the node's answer
that the file does not exist counts as missing. When the node cannot be asked or
fails to look, the answer is 502 and nothing changes: `app_install_state_unknown`
for an install whose result is not recorded, `wordpress_uninstall_failed` for any
other.

`databases.files_state` records what became of the files:

| Value | Meaning | Next uninstall |
|---|---|---|
| `written` | the node finished the install | removes the files, then the database |
| `failed` | the install did not finish | removes only the database and the record |
| `none` | the node found a WordPress already there | removes only the database and the record |
| `removing` | a removal was sent and did not end clearly | tries again while this WordPress is there; when its `wp-config.php` is gone, finishes within a day of the removal and asks after that; asks when another WordPress is there |
| `refused` | the node could not remove the install, which is still there | tries again; accepts `keep_files` |
| `removed` | the node removed the files, the database drop failed | drops the database |
| NULL | not known, as for older installs | as `written`, if the config names the database |

The answer says in `files` what happened: `wiped`, `kept`, or `partial` when an
earlier try may have deleted some of the files that `keep_files` left. When the
panel stops while the node is removing files, nothing is recorded; the next
uninstall then answers `wordpress_files_not_found`.

## Domain names

Every path that creates a domain checks the name the same way: a tenant adding
a domain or subdomain, an owner or reseller creating an account with a main
domain, and the cPanel importer.

- Names are stored in canonical form: lower case, internationalised names as
  punycode (`xn--` labels), no trailing dot.
- A name needs at least two labels made of letters, digits and hyphens, at most
  63 characters per label and 253 in total, and a top-level label that is not
  all digits.
- A domain is also a DNS zone, so it can have at most 234 characters: the
  longest name the panel writes under it, the DKIM key
  `phpanel._domainkey.<domain>`, must stay within the 253-character DNS limit.
  Subdomains, including cPanel imports, are checked against 253 only. Orphan
  adoption applies the zone limit. Length is measured after IDNA conversion,
  without a trailing dot. Existing longer domains and zones remain unchanged,
  but a new zone cannot be created for a domain over the limit.
- Names under a special-use or local-only top-level domain are refused:
  `localhost`, `localdomain`, `local`, `internal`, `invalid`, `onion`, `alt` and
  `arpa`. `test` and `example` stay allowed for lab installs.
- Public suffixes such as `co.uk`, `com.ro` or `github.io` are refused, so
  one account cannot block every other account from the names under them.
- The panel's own hostnames and every name under them are refused: the hosts in
  `PHPANEL_PUBLIC_URL`, `PHPANEL_ACCOUNT_PUBLIC_URL`, `PHPANEL_ADMIN_PUBLIC_URL`,
  `APP_URLS` and `PHPANEL_GRPC_SERVER_ADDRS`, every node hostname, every
  reseller's branded panel hostname, and every fleet nameserver name.
- Names compare case-insensitively. A name another account already hosts, as a
  domain or as a subdomain, is refused whatever its case, and so is a name under
  a domain another account hosts (`www.example.com` when another account has
  `example.com`). Claiming a parent of another account's hosted domain is also
  refused. An account may host names under its own domains. These ownership
  checks run again in the write transaction, so concurrent domain and subdomain
  requests cannot claim overlapping names.
- Legacy trailing-dot, surrounding-whitespace and Unicode spellings participate
  in ownership and infrastructure hostname checks. Subdomains of legacy domains
  still have to pass the current syntax and reserved-name rules.

The API answers `invalid_domain_name`, `reserved_domain_name` or
`domain_name_too_long` with 422, and `domain_already_exists` or
`domain_owned_by_another_account` with 409. Adding a domain answers
`domain_already_exists` only for a name conflict; other failures are 500
`create_domain_failed`.
Orphan adoption also returns 409 for conflicting hosted names or a subdomain
whose parent has been deleted; these refusals do not adopt the resource.

Upgrading to this release retires domains that differ from another live domain
only in case: the earliest created row keeps the name (the lowest id on a tie)
and the others get the same soft delete as the domain delete API. Stored names
are not rewritten. A migration cannot reach the nodes, so a retired domain's
site stays on its node until you delete it from the admin Orphans page, where
the orphan scan lists it. To pick the survivor yourself, list the duplicates
before upgrading and delete the unwanted domains through the panel:

```sql
SELECT lower(name) AS name, array_agg(id ORDER BY created_at, id) AS ids
FROM domains
WHERE status <> 'deleted'
GROUP BY lower(name)
HAVING count(*) > 1;
```

### Domain ownership

Anyone can add a domain they do not control. Its website, DNS zone and
certificate work at once, but its mail stays off until the panel has verified
that the account owns the domain: the node does not deliver mail for it, keeps
no forwarders for it, lets no mailbox send as it and does not sign for it, and
the panel publishes no mail DNS records for it. The
domain's mailboxes are created and kept; they start working when it verifies.

A domain verifies when one of these is true:

- Its delegation points at the fleet nameservers, fully or in part.
- It publishes the TXT record `_phpanel-verify.<domain>` with the value
  `phpanel-verify=<token>`. The account's domain page shows both, with a
  Check now button. The API is `GET /api/account/domains/{id}/ownership` and
  `POST /api/account/domains/{id}/ownership/check`, which shares the
  delegation check's rate limits.
- It is created under a verified domain of the same account. A parent marked
  `legacy` does not count.
- An owner-run cPanel import created it, or `phpanelctl import-cpanel` did.

A reseller's import and an owner or reseller creating an account do not verify
the domains they create. The panel checks unverified domains every 10 minutes
for their first 30 days and hourly afterwards.

Delegation and TXT records cannot verify a domain that equals or is a parent
of a panel, node, branded or fleet nameserver hostname. An owner can verify
an unverified domain with the Verify button on the admin Domains page.
The owner API, `POST /api/admin/domains/{id}/ownership/verify`, can also
confirm a domain still marked `legacy`. The action is audited.

After verification the panel updates the domain on the node, sends its
forwarders and publishes mail DNS. A failed delivery can be retried even
when the domain has no mailboxes.

The upgrade marks existing domains as `legacy`. At startup and hourly, the
panel withdraws only this verification for names that equal or are parents
of operator hostnames. It sends the domain to the node with mail disabled.
An owner can restore mail by confirming the domain. A failed lookup does
not prevent checks of other domains.

To review legacy domains whose delegation does not point at the fleet:

```sql
SELECT d.name, u.username, COALESCE(c.status, 'unchecked') AS delegation
FROM domains d
JOIN accounts a ON a.id = d.account_id
JOIN users u ON u.id = a.user_id
LEFT JOIN domain_delegation_checks c ON c.domain_id = d.id
WHERE d.status <> 'deleted'
  AND d.ownership_verified_via = 'legacy'
  AND COALESCE(c.status, 'unknown') <> 'pointed'
ORDER BY d.name;
```

To withdraw legacy verification manually, clear both columns. If the update
changes a row, push the node's state again with `POST /api/admin/nodes/{id}/push`.

```sql
UPDATE domains SET ownership_verified_at = NULL, ownership_verified_via = NULL
WHERE id = '<domain id>' AND status <> 'deleted' AND ownership_verified_via = 'legacy';
```

Registration expiry and delegation changes alone do not withdraw verification.

## DNS cluster health

Every five minutes one panel replica reads the complete zone health of every
nameserver (active and staged) and every node that is the primary of a zone,
page by page, and stores one row per zone copy. `GET /api/admin/dns/health`
and the admin DNS page show those stored rows; they do not call the agents.
Each copy has one state:

- `equal`: the copy has its primary's serial (RFC 1982 comparison).
- `behind`: an older serial than the primary.
- `ahead`: a newer serial than the primary, or serials exactly half the serial
  space apart. Either way the copies are inconsistent.
- `missing`: the primary does not serve its published zone, a nameserver
  that applied a configuration with the zone does not serve it, or a new
  copy is still empty 15 minutes after its first transfer was first seen
  pending.
- `expired`: a copy that previously held contents is now empty: Knot
  dropped it at its SOA expiry because transfers from the primary are
  failing. This holds even while the primary cannot be reached.
- `unknown`: the node, or the zone's primary, could not be read completely,
  the primary does not serve the zone, the nameserver has not applied a
  configuration with the zone yet, or a new copy is empty while its first
  transfer is pending (staging a nameserver or confirming a new zone). An
  unreachable primary never makes its zones missing elsewhere.

A copy with contents is always compared by serial, also when Knot has no
expiry scheduled for it.

Each row shows when it was checked, the serials and the remaining expiry seen
then, the last complete reading with contents and its serial and
expiry, when a lag was first seen, and the node's last cluster apply
generation and result. A failed read never overwrites that history or restarts
the first transfer wait. The page also shows each node's last apply result and
conflicts, deletions it has not confirmed, zones waiting for or failing their
publication on the primary,
and, after an operator approved a new transfer pin, which peers have not applied a
configuration carrying that approved pin since (transfers between them stay
interrupted until they do).

On the admin DNS page a node shows, worst first, Error when the panel has
not had a heartbeat from its agent within the heartbeat window, a copy is
missing or expired, its last apply failed, was rejected or blocked, or a
node with non-idle reconciliation state has an identity report older than
the heartbeat window or reports blocked, missing prerequisites or no valid
identity; Degraded when such a node reports degraded (for example a stopped
CSM), a copy is behind, ahead or unknown, the apply had conflicts, a zone
deletion keeps failing or transfers are interrupted after a key approval;
and Configuring while such a node reports configuring. Every status except
Healthy and Empty shows its reason: the agent's own when the agent reports
the problem, otherwise the failing part, such as "zone example.com unknown on
this node" or, for several zones, the count and the first three names. Idle nodes outside the cluster are judged
by heartbeat freshness and zone health, not cluster prerequisites. Open a
node's zones to see each copy's state, serial (with the primary's when they
differ), remaining expiry and reason. The page header shows when the last
sample was taken and why the latest poll failed, if it did, and lists zones
waiting to publish on their primary. A "Clustered" badge shows while two or
more nodes publish or are staged. A failed poll or
incomplete cluster report keeps the summary degraded even when retained
samples are healthy.

The edit page of a DNS-enabled node has a DNS cluster card: its reported
state and reason, Knot version, applied and desired generation, missing
prerequisites, CSM warnings (single-host entries that also admit port 853),
conflicts, pending deletions, the last apply result, the last health sample
and each zone copy with its last complete reading and remaining expiry.
The card shows report errors alongside retained samples. Refresh reloads
identity and health; approving a transfer key also reloads health so peers
awaiting the new key are visible.

A sample is written only from complete reads taken while the nameserver list
and every zone's primary stayed the same. If either changed during the
sample, the whole sample is read again; after three such changes the poll
records why and waits for the next one, and the previous rows stay.

Alerts, deduplicated per node, zone and condition, and resolved on recovery:

- `dns_cluster_zone_missing` (error): a copy is missing or expired, on the
  first poll that sees it.
- `dns_cluster_zone_lag` (warning): a copy has been behind or ahead for 15
  minutes since it was first seen. A copy that becomes unknown or missing
  starts the lag window again once it can be compared.
- `dns_cluster_zone_unknown` (error or warning) fires when completed polls
  at least 15 minutes apart still find a copy unknown, with no known state
  in between. A stalled poll cannot start this alert. Each node has one
  alert with the zone count, the longest affected zone and its reason.
  An affected primary raises an error. Secondary copies alone raise a
  warning. Filter by this rule on the fleet alerts page. Scope key
  `node:<uuid>:dns_cluster:node:unknown`.
- `dns_cluster_apply_failed` (error): the node could not apply its cluster
  configuration, applied it with conflicts, reports degraded, or keeps
  failing a zone deletion, for one five-minute poll interval. A rejected
  configuration alerts at once.
- `dns_cluster_blocked` (error): the agent reports missing prerequisites or a
  block such as port 853 open to everyone, the agent blocked the
  configuration, or the panel cannot send it (prerequisites, capacity, node
  unreachable), for one poll interval with the agent's reason; an agent
  version without cluster support alerts at once. A node reporting a new
  transfer key that waits for approval alerts at once (scope
  `node:<uuid>:dns_cluster:node:pin_pending`) and clears when the key is
  approved or the node reports the approved key again. Alternating between
  keys can reopen the alert.

- `dns_cluster_health_stale` (error): the health poll has not completed for
  15 minutes while its last sample found a cluster, so the alerts above are
  not current. It clears on the next complete poll. Scope key
  `dns_cluster:health_poll:stale`.

The node alerts cover the nodes the latest poll found in the cluster:
nameservers, staged nameservers and zone primaries. A node that left, such
as a candidate of a canceled stage or every node after the cluster shrank to
one nameserver, raises only `dns_cluster_apply_failed` when the configuration
that removes its cluster role keeps failing or is rejected; its
prerequisites and other states no longer alert.
Scope keys are `node:<node id>:dns_cluster:<zone or node>:<condition>`. A
single heartbeat, such as the prerequisite timeout an agent may report right
after it starts, never raises an alert.

The drill-down lists the zones the panel manages. A zone's copy on another
nameserver is marked "Cluster copy" and offers no actions: it follows its
primary. Zones the panel does not manage can be promoted from secondary to
primary through the API, `POST /api/admin/dns/promote`, which requires the Knot
transfer ACL ID and accepts the remote IDs that should receive NOTIFY after
promotion. The panel validates those identifiers, confirms the target is an
active DNS-enabled node, and then calls the agent `DNSService.PromoteZone`
RPC; the agent repeats the validation before confirming Knot currently reports
the zone as secondary and starting a Knot configuration transaction.

The same drill-down exposes DNSSEC lifecycle actions for each zone on its
primary. Operators
can read the live signing state, copy DS records for the parent zone, enable or
disable automatic signing, start KSK/ZSK rollovers, and mark parent DS
publication complete during a KSK rollover. These actions call the agent's
DNSSEC RPCs and the agent reads DS/key material back from `keymgr` after
changes instead of trusting a cached panel view.

## Published nameservers

`GET`/`PUT /api/admin/dns/nameservers` hold the panel's published nameserver
list: one to four names, each bound to an active DNS-enabled node. New zones
publish it as their NS records and SOA primary. Saving a new list does not
touch existing zones.

To move existing zones, `POST /api/admin/dns/nameservers/apply` starts a
background job for the list and zones present at that moment. Zones created
later keep their own nameservers and are outside that job. It rewrites each
included zone's apex NS records and NS list, bumps the serial and pushes the zone to its node,
leaving all other records alone. It then asks each zone's node, on its IPv4
and IPv6 address, what it serves for the zone's SOA and NS. A zone counts as
verified when the SOA primary is the first published name and the NS set
matches the list. Zones that do not match stay pending and are checked again
until they do. A missing or stale zone gets one successful recovery push;
failed recovery pushes are retried, including after a panel restart.
A node with neither address set as an IP literal is never
queried, and its zones stay pending until it has one. A zone whose SOA
was edited by hand on the node can keep a foreign primary and stay pending
for that reason. Zones whose account is on a node with DNS turned off, or on
no node, are not checked, since nothing answers for them: the job counts
them in `not_served` and they do not hold it back.

`GET /api/admin/dns/nameservers/apply` shows the latest job: its phase
(`apply`, `verify`, `done`, `canceled`), counts, and up to 200 pending zones
with what their node served. The job reaches `done` only when no zone is
pending. `POST /api/admin/dns/nameservers/apply/cancel` stops it; zones it
already rewrote stay rewritten. Only one job runs at a time, and a job keeps
the list it started with: after saving another list, cancel or let the job
finish, then start a new one. Starts and cancels are audited.

### Upgrading and first setup

On its first start with this feature the panel tries once to fill in the list
from the DNS-enabled nodes: each node's hostname becomes a name, in node ID
order. It does so only when there are one to four DNS-enabled nodes and every
hostname is a valid nameserver name. With no DNS-enabled node (every fresh
install), more than four, or a hostname that is not a valid name, it skips,
logs a warning and never tries again; nodes added later are not picked up, so
set the list by hand.

While no list is saved, no domain gets a DNS zone: a domain added in that
window has no zone and no default records, and the admin dashboard and the
Nameservers card say so. Saving a list, and starting an apply job, gives every
such domain, static sites excepted, the zone and records it would have got when it was added (the
published NS records, `@` and `www` A records for the account's node, live
subdomains' default A records, and the mail records) and pushes them to its
node. Existing address records and aliases are kept. Running either again
adds nothing.

The SOA primary and the 14-day SOA expire are written by the agent. Upgrade
the agent on every node before starting an apply job: zones on a node that
still runs an older agent keep their old SOA primary and stay pending until
that node is upgraded. If they are still pending after the upgrade, cancel the
job and start a new one.

### Setting the nameservers from the admin panel

A static node needs more before it can serve a name; see
[DNS on static nodes](#dns-on-static-nodes).

Until a list is saved, the panel refuses to create a new zone with
`dns_setup_required`. To set the list and move every zone onto it:

1. Prepare the nodes. In Nodes, edit each node that will answer for a name:
   turn on "DNS server", and set its IPv4 address and, if it has one, its
   IPv6 address. A node can be a "DNS only" node: it serves zones and never
   hosts accounts. Type and IPv6 edits survive completion of an ongoing
   provisioning run. Changing a node to "DNS only" is refused with the reason
   shown under the form while the node has accounts, is in a reseller's
   allow-list, or has an account migration in flight. The Nodes list has a
   type column and a type filter.
2. Point each name's A and AAAA records at its node, at your DNS provider or
   registrar (glue records when the names are under your own domain).
3. Open Settings, Fleet, Nameservers. Enter one to four names and pick the
   node for each; the picker lists only active, DNS-enabled nodes. Save. The
   card then shows a warning under any name whose node is not active or not
   DNS-enabled, or whose A/AAAA records do not match the node's addresses.
   If another operator saved the list after you opened it, the save is
   refused; reload, check their change, and edit again. A save that adds a
   node is staged instead of written; see "Adding nameservers" below. A
   refused save shows the panel's reason under the form.
4. New zones use the saved names at once. To rewrite existing zones, click
   "Apply to all zones". The card shows the job phase (rewriting zones,
   verifying, done or canceled), how many zones were changed, unchanged,
   failed and verified, "zones not yet verified" (zones not yet seen serving
   the new names), "zones serving old names" with up to 200 of them and
   what their node served, and "zones on nodes without DNS" (zones it does
   not check because their account's node has DNS turned off or the account
   has no node). The job shows done only when every checked zone is
   verified.
5. A zone that keeps failing stays pending, so the job does not reach done.
   Fix the cause (the node offline, no IP literal on the node, a hand-edited
   SOA), then cancel the job and start a new one.

Customers see the published names, each with a copy button, on both account
dashboards, on the add-domain page and at the top of a domain's DNS tab. The
dashboards also count how many of the account's domains point there and list
the ones that do not yet. The domains list has a nameserver status column. A
domain is "Pointed here" when its parent zone lists exactly the published set,
"Partly pointed" when it lists only some of them or adds other names, "Not
pointed here" when it lists none, "Not delegated" when the parent has no
delegation for it, and "Unknown" when the check failed or has not run yet;
unknown never counts as not pointed. Child zone answers and incomplete responses
do not establish parent delegation. Results are cached for five minutes and show when
they were checked; an outdated result shows "checking..." while a
new check runs. Account pages refresh pending results automatically until the
check finishes. Queued refreshes reuse a fresh result if another check finishes
before they start. The DNS tab's "Check now" runs a check at once, at most once a
minute per domain and ten times a minute per account. Until nameservers are
set, the dashboards and domains list hide all of this and the DNS tab says so.
The add-domain page never looks up the name being added. The DNS tab of a
domain whose node does not serve DNS shows only the "not served" warning, with
no nameserver section.

## Certificate authority (CAA) records

By default the panel adds these apex records to each zone, including zones
created from the DNS tab.

```
@ 3600 CAA 0 issue "letsencrypt.org"
@ 3600 CAA 0 issue "sectigo.com"
```

`letsencrypt.org` covers the `letsencrypt` and `letsencrypt-staging`
providers, and `sectigo.com` covers `zerossl`, which issues through Sectigo.
Both are published whatever a node's `ssl.acme.provider` is, so switching
provider or moving an account to another node never breaks renewals. An
`issue` record also allows wildcard certificates, so there is no `issuewild`
record, and subdomains inherit the apex records. There is no `iodef` record.

The rows are panel-managed, like the mail records: the panel only adds or
removes its own rows, and a customer who edits one takes it over. When the
zone has a CAA record of the customer's own at the apex, the panel publishes
none, since its issuers would loosen the customer's policy. Adding, editing or
removing a CAA record re-applies this: a customer's own apex record removes the
panel's rows, and they come back once the customer has none. Adding or
importing a matching issuer also transfers ownership to the customer. A
panel row the customer deletes stays deleted until the setting is turned
off and on again.
Importing a zone file removes the panel's rows with the other records and
then applies the setting again, so they come back unless the imported zone has
its own apex CAA. A cPanel migration that brings an apex CAA
removes them the same way.

Customers turn the records off or on per domain with the "Restrict
certificate issuers (CAA)" switch on the domain page, or with
`PATCH /api/account/domains/{domainID}/caa`, body `{"enabled": false}`. The
switch says when the customer's own apex records are in use instead. The
change is audited, removes or adds the panel's rows, bumps the serial and
pushes the zone. Turn it off (or add the CA's own record) before ordering a
certificate from another CA.

The DNS tab checks CAA data the way the node reads it and refuses a record
the node would reject with `422 invalid_caa_record`, naming the problem: flags
0 to 255, a tag of 1 to 15 letters and digits, and a value that is quoted or a
single word. Use `\DDD` for a decimal byte or a backslash before a printable
non-digit. Quoted values may contain tabs and spaces. Quote or escape
semicolons and parentheses. Line breaks are invalid. A zone import and a cPanel
migration skip such records and list them. Records stored before this check are left as they are.

The same holds for every other record type, because the nameserver refuses a
whole zone update over one record it cannot read:

- `422 invalid_record_name`: the name is outside the domain, is not a DNS name,
  or is the domain itself for a CNAME. A name that ends in the domain's own
  name is taken as a full name, so `www.example.com` becomes `www`.
- `422 invalid_record_content`: the value does not fit the type.
- `422 invalid_record_ttl`: the TTL is above 2147483647 seconds.

An edit is checked only in the parts it changes. Omitting the comment or
priority keeps it. Send an empty comment to clear it. Changing the TTL leaves
relative targets as written. A CNAME next to other records of the same name
is still accepted and the nameserver refuses it.

Zone import accepts `$TTL`, `$ORIGIN`, lines that repeat the last name, values
in parentheses, escaped spaces and several quoted strings. It replaces the
domain's records and lists each skipped record with a reason. A zone export
can be imported again. Use `@` alone for the apex. Imports skip malformed
owners such as `@.example.com.` or `www.example.com..`. A relative name or
target must not end with an unfinished escape.
A file with no usable record is refused with
`422 no_importable_records` and changes nothing.

DNS Manager first asks `POST .../dns/import/preview` with the same body. The
answer tells how many records the import adds and deletes and which it skips,
and nothing changes. DNS Manager shows this and asks before it replaces the
records. If the number to delete changes before import, the panel refuses
the import. Preview it again. With an older panel DNS Manager asks without
the numbers. Other DNS providers only add records, so there is nothing to
confirm.

### Extra CAA issuers

Nodes on `ssl.acme.provider: custom` order from a CA the panel does not know.
Add that CA under Settings, Fleet, Certificate issuers (CAA), one domain
name per line, or with `PUT /api/admin/dns/caa`, body
`{"issuers": ["ca.example.net"]}`. Each value is the CA's domain name, as the CA
documents it for CAA, up to 10 of them; `GET /api/admin/dns/caa` returns the
list and the built-in issuers. Every domain with CAA records on gets one more
`0 issue "<value>"` row for each value. Saving the list is audited and
republishes the rows on every domain in the background, adding new values and
removing the ones taken off the list, and pushes each changed zone.

### Upgrading

Agents before 1.3.0 reject CAA records. The panel waits for a heartbeat
reporting a compatible version before sending CAA. Other records still sync.
An unassigned domain can have CAA records before it has an address.

At startup and after issuer changes the panel checks existing zones. It
retries failed updates every minute and resumes unfinished work on restart.
HTTP-only panels update local records and leave delivery pending for a
panel with agent TLS.

## DNS transfer identity

Each DNS node reports its zone transfer identity on every heartbeat: a pin of
its persistent Knot TLS key, the Knot version, whether Knot has TLS support,
the CSM firewall state, and its cluster status with a reason. The panel
replaces the stored report on every beat. A node whose agent sends no report
shows `unavailable`; a report the panel rejects shows `invalid_identity` with
the cause, for example a pin that is not 32 bytes or a listen address that is
not one of the node's entered addresses. Neither keeps earlier readiness, and
neither affects the node's heartbeat liveness.

`GET /api/admin/nodes/{id}/dns-cluster` returns the stored report and whether
the node meets the cluster prerequisites, with every reason it does not:
Knot 3.4 or newer with TLS, a current report with an approved pin and no pin
waiting for approval, a fresh heartbeat, CSM with `firewall.tcp_in_allow.v1`
and its firewall enabled, IPv6 filtering when the node has an IPv6 address,
an IPv4 or IPv6 literal without a zone qualifier on the node, and the
`dns_cluster_v1` capability. When the agent itself reports missing
prerequisites, its reason is shown as the agent wrote it. A block the agent
finds while applying the cluster configuration, such as the CSM fix for port
853 being open to everyone, is
shown the same way in the node's state and reason but does not fail the
prerequisites: the panel keeps sending the configuration so the agent can
repair it, and the block holds back activation instead.

Prerequisites use the current report's fields. A previous apply failure,
including a prerequisite probe timeout, stays visible in the status but does
not block reconciliation after the prerequisites recover.

The first pin a node reports is trusted at once: it arrives over the node's
authenticated agent channel. A different pin reported later is held as
pending, peers keep trusting the approved one, and the node does not meet the
prerequisites until an admin decides. If the old pin comes back, the pending
one is dropped. If the node really lost its key, check the new pin on the
node (`knotc status cert-key` prints it in base64), then approve it with
`POST /api/admin/nodes/{id}/dns-cluster/approve-pin` and body
`{"pin": "<base64 pin>"}`. The DNS cluster card on the node's edit page
shows the current and the new pin; "Approve new key" asks for confirmation
and then approves the pin it showed. The approval is refused with 409
`dns_pin_not_pending` when that pin is no longer the pending one, because a
later heartbeat replaced it or nothing is pending. Approvals are audited with
the old and new pin. Transfers to and from the node stay interrupted until
its peers are reconfigured with the new pin.

## DNS transfer keys

Each DNS primary signs zone transfers and NOTIFY to its publishers with its
own TSIG key (`hmac-sha256`, 32 random bytes), so a leaked key exposes one
primary's zones, not the cluster's. The panel creates the key the first time
it builds cluster configuration for the primary and names it
`phc-<node id without dashes>-g<generation>`; the first key is generation 1.

Keys are stored in the panel database encrypted with `ENCRYPTION_KEY`, and
`phpanelctl rotate-encryption-key` re-encrypts them with the other panel
secrets. A panel database backup holds them, so back up `ENCRYPTION_KEY` out
of band with it: a restore without the key leaves the transfer keys
unreadable. A key is generated once per primary and kept; changing a
primary's key is not available yet, and a node that is or was a primary
cannot be deleted while its keys exist.

## DNS publication

When two or more nodes publish fleet nameserver names, every publisher holds
a copy of every managed zone. A zone reaches the other nameservers in two
steps. First its primary, the node that hosts the account, is allowed to send
transfers and NOTIFY to every publisher. Then, once the primary has been seen
serving the zone, the publishers start copying it. Until then the zone is
pending: only its primary serves it, and it does not count as available on
two nameservers. The relationship itself does not wait for a zone: from its
first cluster configuration every publisher pulls from every eligible zone
primary (transfer key, peer and port 853 firewall rules on both ends), so the
nodes open their TLS listeners and probe each other before the first
transfer. Zones that existed before the upgrade also start pending and
are published as their primaries are confirmed. The cluster lists zone
names in lowercase and excludes deleted domains from publication and health checks.

A zone primary is eligible when its agent reports `dns_cluster_v1`, is not
marked incompatible, and the node has a usable address and an approved pin.
An offline primary stays eligible. Eligibility is checked again before a
first publication is confirmed; previously applied permissions alone do not
admit a primary that no longer qualifies. A primary that is not eligible,
such as a hosting node still on agent 1.1.0, is left out: no publisher pulls
from it, it gets no cluster configuration, and the other nodes keep working. It is
shown as blocked, not skipped. Its cluster state names the cause as the
reason (`dns_cluster_blocked` alerts with it), and on the health page its
zones count as missing on every publisher, with the cause, until it
qualifies. Staging does not count these zones as replicated, even if a node
reports an old or manually installed copy. Once the primary qualifies,
the publishers pull from it on their next configuration and its zones are
published as usual. A primary whose zones are already
published is never left out this way: the publishers keep copying them.

A published zone stays published. When a later change has not been confirmed
on the primary yet, the publishers keep serving their last copy and the zone
counts as pending until the change is confirmed. Suspending an account, a
node going offline, turning DNS off on its primary or a failed read never
removes a published zone from the other nameservers; only deleting the
domain does.

Every node that takes part needs a literal IPv4 or IPv6 address and an
approved transfer identity. If one lacks either, cluster configuration that
depends on it is held back and the error names the node; nothing is sent
with that node left out.

If a published zone's account loses or changes its node before the new
primary is confirmed, configuration is held back rather than removing the
zone or directing transfers to an unverified primary.

Each node receives its whole cluster configuration in one message of at most
3 MiB. Before a new domain or zone, a fleet nameserver change, a node
address edit or turning DNS on for a node (which brings in the zones of its
accounts) is saved, the panel checks that every node's configuration still
fits, counting pending zones as published. A change that would not fit is
refused with 409 `dns_cluster_capacity` ("DNS cluster snapshot capacity
exceeded; reduce the proposed change") and nothing is written, the domain
included. These changes are checked one at
a time, so two changes that each fit cannot together go over the limit. The
limit is a message size, not a supported zone count: leave room for growth.
With nameservers configured, adding a domain also creates its DNS zone in
the same transaction, reserving capacity before another domain can be added.
A [static site](#dns-on-static-nodes) gets a zone only when an owner turns DNS
on for it.

Tested scale, from the 1.2.0 lab acceptance with one hosting primary and one
DNS-only nameserver:

- Up to 2,120 published zones, a new zone reached both nameservers in about
  4 s, an edit in under 1 s and a deletion in about 3.5 s.
- "Apply to all zones" over about 2,100 zones took about 30 minutes. New
  zones did not reach the second nameserver until it finished; edits did.
  Run it in a quiet period on large fleets. The primary's agent peaked at
  about 5 GB of memory during that run.
- A zone added while the primary's agent restarts reaches every nameserver
  in about 30 s, most of it the agent's own start-up.
- The 3 MiB limit is reached at about 12,000 zones with long names.

### Retries, pending publication and recovery

The panel keeps each node's DNS cluster configuration in its database and
applies it one node at a time, also when several panel replicas run. Every
change that affects it (a zone added or removed, a zone published, a fleet
nameserver edit, a node address or DNS setting, an approved transfer
identity, or a primary becoming incompatible) is recorded in the same
transaction as the change itself, so a panel restart never loses it. Changes
made within two seconds of each other are sent together, and every node is checked again every five minutes.

A failed or interrupted apply is retried after 1, 2, 4, 8, 16 and 32
seconds, then every minute. The panel stores the exact configuration it sent
and retries with the same content: when an apply timed out, it first asks
the node how that apply ended and only sends again if the node never
received it. This also applies when a retry is interrupted. Newer
configuration waits until the earlier apply has an answer. Oversized
configuration stays pending without sending a request. The panel records each
node's last result: applied, applied with conflicts (with every conflicting
zone and the reason), failed or blocked
(with the node's reason), or waiting (with what it waits for). A node that
reports conflicts or failures keeps being retried; a waiting or failed node
keeps serving what it already has.

Invalid conflict pages stop the current read. The panel retains valid
diagnostics already read and retries the pending configuration later.
The same applies when a node keeps sending pages past the size or time limit of
one read. A zone health read past its limits fails instead, because a partial
one would look like missing zones.

A node whose agent stops sending heartbeats, or no longer reports DNS
cluster support, gets nothing new until it reports again. A node that fails
its firewall prerequisites still receives configuration that removes access
or repairs what it already has, but nothing that grants access beyond what
the node last applied. If a newer cluster view adds access while a removal
is being prepared, the panel keeps the wait reason and sends nothing until
prerequisites allow that view. An agent
that does not implement the cluster calls is marked incompatible and is only
tried again after a heartbeat with DNS cluster support reports a different
agent version or a restarted agent (its uptime went back). The recorded
version comes from the last heartbeat, which can predate the agent that
answered, so returning to that version after a restart is enough. If a node
rejects a configuration as invalid, it is not retried until the configuration
changes or such a heartbeat arrives. When only the agent changes, the panel
resends the stored configuration with the same generation. If it rejects it
again, retries stop again.

A zone is copied to the other nameservers only after its primary has applied
the permissions for its publishers, the primary applied the zone itself, and
every address of the primary answered the zone's SOA authoritatively, all for
the zone's current revision. While the primary has not applied permissions
for the current publishers, its zones wait with that reason recorded and are
not counted as failed; they continue as soon as the primary applies them.
Zones of a primary whose agent is offline wait the same way and continue with
the first heartbeat after the agent returns, or a positive uptime sample
confirming its restart. A zone whose attempt failed because the primary's
agent did not answer, for example during a restart too short for its
heartbeat to go stale, continues at that point too instead of waiting out its
retry delay; its failure count is unchanged. A zone
that fails a later step stays pending with the reason and is retried on the
same schedule; the panel records the last error with the zone, including
the agent's reason when it rejects the zone, for example a domain it does not
have yet. Zones that existed before the cluster was formed go through the
same live check.

### Adding nameservers

Saving a nameserver list that adds a node does not publish its name at
once. The save is staged: the saved list stays the one customers, new zones
and certificate checks use, and the new node becomes a candidate that copies
every published zone. The candidate and every eligible zone primary are
configured as peers from the first configuration, before any zone is copied.
A primary that is not eligible holds the stage back as a blocked
prerequisite until it qualifies. A node that
cannot reach a peer's port 853 for a few minutes fails its apply with the
peer and address in the reason; the stage keeps waiting and the next attempt
retries. The first save of two or more names is staged the same
way, with no names in use until it is verified. Saving a single first name,
renaming, or reordering names on the same nodes is written at once. In a
cluster, a renamed name must first pass the address check below.

The panel needs at least one DNS zone before a second nameserver can join.
Without one the servers have nothing to copy, and the stage waits with "agent
reports standalone" for each node. Cancel it, create a zone, then save the
list again.

Every 15 seconds the panel checks the stage and records what it waits for.
It activates the new list only when all of these hold:

- Every publisher, candidate and zone primary meets the cluster
  prerequisites, reports ready, has no transfer identity waiting for
  approval, and has applied its current cluster configuration without
  conflicts or failed zones. A blocked or degraded node shows its own
  reason, for example the CSM fix for port 853.
- Every zone's latest revision is verified on its primary. Pending zone
  creation or record updates block activation, including zones of suspended
  accounts.
- Every candidate reports every zone at its primary's serial. The stage
  shows how many zones are copied.
- Every name in the new list resolves to exactly the IPv4 and IPv6
  addresses entered on its node, is not a CNAME, and, when the name is
  under a domain delegated to it, the parent zone publishes glue with the
  same addresses. Each entered address must answer DNS over UDP and TCP on
  port 53. A lookup that fails or times out blocks with its reason. Parent
  responses must agree on this name's glue, not unrelated address records.

The checks run without holding up other work; the activation then re-reads
the zones, nodes, transfer identities and configurations under the same
lock zone creation, publication and "Apply to all zones" use, and checks
every node's state, heartbeat and last apply again. If anything changed in
between, including a zone revision, the check starts over and the stage
shows what changed. Record edits wait while activation commits.
Activation writes the new list, marks the stage active and records an audit
entry in one transaction. If the saved list was changed by other means
since the stage started, the stage shows "the active nameserver list
changed; cancel this stage and save again".

After activation every node receives configuration with the new publisher
address set, which certificate checks then wait on. The stage stays visible
until every node has applied it. Existing zones keep their old NS records
until you run "Apply to all zones".

While a stage is staging or being canceled, other nameserver edits are
refused with 409 `nameserver_stage_in_progress`. Removing a name, or binding
a name to a different node, is refused with 409
`publisher_retirement_unavailable`: removing a nameserver requires the later
publisher retirement feature.

The Nameservers card shows `Staging <names>: <n> of <total> zones copied`,
what the stage is waiting for and a **Cancel staging** button. After
activation it shows the names as published until every node has applied the
new list. Unsaved edits stay visible; reload the published list before saving
again. A refused cancellation keeps its explanation after status refreshes.

To cancel a stage that is not active yet, cancel it from the nameserver
card. The card shows `Canceling <names>` until the cleanup below is
confirmed, then `Staging of <names> canceled`. The active list and its zones
stay unchanged. The candidate loses its copies and peers stop trusting it.
The card keeps showing `Canceling <names>`
until the candidate has applied the removal and reports standalone, and
peers have acknowledged revoking its access. A lost apply reply also keeps
the stage canceling until the peer's state is known and access is revoked.
An offline candidate keeps the stage pending until it is back. An active
stage cannot be canceled. Configuration built before cancellation is
discarded if it would enroll the withdrawn candidate again.

### Changes refused while the cluster is active

The cluster is active while two or more nodes publish, are staged as
publishers, or are still being cleaned up after a canceled stage. Until
account moves, address replacement and publisher retirement ship, the panel
refuses the changes the cluster cannot follow yet with 409 and a reason:

- Moving an account to another node, by migration or by changing the node on
  the account form: `dns_cluster_move_unavailable`. The exception is a static
  account without a DNS zone, which can move while the cluster is active; a
  zone on any domain, a removed one included, counts, and an unconfirmed zone
  removal answers `dns_zone_deletion_pending`. For a refused account, a move
  that started before the cluster became active stops before it points the
  account at the new node. One that has already copied the account stops
  before it deletes the source, and a failure after that point does not roll
  back: both copies stay, the new one suspended, for you to resolve. Nothing
  is deleted on a node that may already serve the zones. To recover, the
  account stays suspended on the new node with its backup attached: run the
  restore onto that node again, or wait for the later account move feature.
  While a move or a restore is running, a nameserver stage waits with "account
  moves or restores in progress".
- Moving an account with a zone its primary published while the cluster was
  active, even after the cluster went back to one nameserver:
  `dns_cluster_move_unavailable`.
- Moving an account whose zones are DNSSEC-signed to another node, with or
  without a cluster: `dnssec_move_unavailable`. Signing stays on the
  current primary.
- Moving an account off a node that cannot report its zones' DNSSEC status,
  for example because it is offline: `dnssec_status_unreadable`, "cannot
  read DNSSEC status from the source node; bring it back or turn DNS off on
  it first". Bring the node back, or turn DNS off on it, then retry.
- Changing or removing the IPv4 or IPv6 address, turning DNS off, or
  changing the type of a publisher (active, staged or being canceled) or of
  a DNS-enabled node that is the primary of any zone: `dns_cluster_node_in_use`.
  A node whose zones were published by it keeps this protection without a
  cluster too. A node without DNS hosts no zone copies, so its address can
  change. Turning DNS on with the addresses and type unchanged is allowed
  while every nameserver has room for its zones, otherwise
  `dns_cluster_capacity`. Other edits, such as the name or notes, are allowed.
- Deleting a publisher, a staged or canceling candidate, or a node that was
  ever a zone primary (its transfer keys are kept): `dns_cluster_node_in_use`.
- Changing those settings of, or deleting, a node that has not confirmed a
  zone removal: `dns_zone_deletion_pending` until it does.
- Removing a nameserver or binding a name to a different node:
  `publisher_retirement_unavailable`.
- Promoting a zone the cluster manages: `dns_zone_managed`, "This zone is
  managed by the DNS cluster. Account moves require the later move feature."
  Promoting a zone outside the cluster works as before.

### Pending deletion

Once a fleet has used the cluster, deleting a domain or an account records
the removal of each zone for every node that may hold it: its primary, and
the active nameservers and the candidates of a stage that is staging or
still being canceled that were ever sent a cluster configuration, offline
ones included. A candidate that never received one holds no copy. Other
nodes are not waited for. The
record is written in the same transaction as the deletion, so it survives a
lost event or a restart. A fleet that never used the cluster deletes zones
as before. The reconciler then:

- sends the delete to the zone's primary until the agent applies it, and
  checks that the primary no longer answers for the zone;
- waits until every other node has applied, without failures, the latest
  configuration the panel built for it, which no longer lists the zone, and
  no longer answers for it. A conflict on another zone in that configuration
  does not hold the removal back once the panel has read every conflict. A
  conflict on the removed zone keeps deletion pending. If a newer
  configuration is built meanwhile, the node must apply that one.

A node that is offline or still answers keeps the deletion pending, and the
node's DNS cluster status shows how many deletions it has not confirmed. A
holder without a recent agent heartbeat stays pending even if its DNS server
answers. The reconciler skips that holder before locking the account or
contacting the node. It retries after backoff. A
node that will never come back keeps them pending for good; releasing it
needs the later publisher retirement feature.
Until every node has confirmed, adding the same domain again or moving the
account is refused with 409 `dns_zone_deletion_pending`, and the node cannot
be deleted. Restoring a backup of that account waits only until the zone's
primary has confirmed the removal. Suspending an
account removes nothing. After account deletion, its domain names stay
reserved until every zone removal for that account is confirmed.

After a backup is restored, the panel publishes the account's zones again
with a new serial, so every nameserver picks up the restored copy. If the
panel cannot save the new DNS revisions, the restore fails and leaves the
account suspended for operator recovery.

## Database credentials

Tenants create MariaDB/MySQL/PostgreSQL databases from Account → Databases. If
the panel generates the password, it is shown once and is not stored in the
panel database. The database list and the create response carry the `host`
an app must connect to, and a `port` when it is not the engine default:
`localhost` for a database on the node, the cluster endpoint for a PostgreSQL
database of an account placed on an HA cluster. If the cluster lookup fails,
the list reports an error and a create request leaves the database uncreated.

The agent creates databases and users as the database superuser on a server
the node's tenants share, so the panel restricts names:

- New database and database-user names must start with the account prefix,
  `<username>_`. Any username character other than a lowercase letter, digit
  or underscore becomes an underscore, so account `acct-7` gets `acct_7_`. The
  panel prepends `acct_` if that prefix starts with a nonletter or `pg_`, so
  accounts such as `_team` and `pg_team` can also create databases and users. The
  form shows the prefix in front of the name field; the API refuses a name
  without it (422). `GET /api/account/databases/naming` returns the prefix.
- A name is at most 64 characters on MariaDB/MySQL and 63 on PostgreSQL, the
  prefix included.
- New names must not use the servers' own names: `mysql`, `information_schema`,
  `performance_schema`, `sys`, `root`, `mariadb.sys`, `mysql.sys`,
  `mysql.session`, `mysql.infoschema`, `postgres`, `template0`, `template1`,
  `public`, anything starting with `pg_`, the PostgreSQL HA roles `replicator`,
  `patroni` and `pgbouncer`, or the shape of a panel-managed shared database
  (`shared_` and 12 hex digits). Case does not matter.
- A database name, and a user name, belongs to one account across the whole
  panel, compared without case. Another account asking for it gets 409
  `database_name_taken` or `database_user_taken`. An account keeps its names
  after deleting the database or user, so a name cannot pass to another
  account while the old object may still exist on a node; deleting the account
  releases them.

Databases that existed before these rules keep their names. Where two accounts
already shared a name, the account with the older row holds it and the other
cannot create anything new under it. The agent refuses reserved names and names
another tenant on the node already holds on its own, independent of the panel.
Orphan adoption checks reserved names against the engine in the agent's record,
so a legacy MariaDB database named `postgres` can be recovered. Names belonging
to that engine's system databases or roles remain blocked.
Existing PostgreSQL databases may start with `pg_`; that prefix remains blocked
for role names and for all newly created database and user names.

Tenants can rotate a database password from the same list. Rotation sends a
transient `Database` update to the owning agent; the panel records the metadata
change and audit entry but still does not persist the plaintext credential.

For applications that should not use the database owner's credential, tenants
can create separate database users on the same page. Each user is scoped to one
engine, can have its password generated or supplied, and receives explicit
grants only on databases with that same engine. Grant changes are pushed as
`DatabaseUser` updates; grants-only updates preserve the existing agent-side
password, while password rotations carry a transient credential just like
database-owner rotations.

## Add a dedicated static node

1. Deploy a panel with migrations 197 and 198 and a matching agent bundle.
   Check `GET /api/admin/nodes/installer` as an administrator. The response
   must include `data.static=true`. A missing, unstamped or older Linux
   amd64 agent blocks enrollment with `agent_too_old`. The minimum agent
   version is 1.6.0. Use a release that includes the static profile.
2. Start with a clean Debian or Ubuntu host and nginx 1.21.1 or later.
   In **Nodes**, choose **Static**. Use the generated one-time installer
   on that host. Provider provisioning also takes the selected node type.
   The generated agent configuration sets `profile: "static"`. Run
   `phpanel-agent --validate-bootstrap` on the node and check the result.
   The installer sets the root-owned `/var/lib/phpanel` directory to
   `0711`. Tenant workers must reach the agent in `bin/` and nginx must
   reach `static-acme/`. On an older static node with a worker permission
   error, check ownership and permissions first. Keep agent state and
   snapshots root-only (`0600`) and review any other private files before
   restoring `0711` on the parent directory alone.
3. Before placing an account, verify a recent heartbeat with both
   `node_profile_static_v1` and `static_sites_v1`. The node must be
   active, reachable by the panel, unrevoked and below its account limit.
   Start with one pilot account. The agent's `scripts/load-static-node.sh
   --dry-run 1000 2` previews the sizing fixture. Its live mode replaces
   all desired state. Reserve that test for an empty disposable host.
   No production capacity has been established.
4. Create a **Static** plan with finite site, disk and transfer limits.
   Create an account on the pilot node. For a reseller, include the node
   in its allocation. Leave the account on the same kind of plan when
   changing limits. Hosting and DNS-only nodes cannot receive this account.
5. Add a test domain and a second name under **Names**. Follow the
   [static site guide](static-sites.md) to set external DNS (or see
   [DNS on static nodes](#dns-on-static-nodes)), publish twice
   and activate the earlier version. Check the placeholder first, then
   HTTP and HTTPS, the redirect path and query, asset bytes and a nested
   route. Test restoration from a backup on a second compatible host.

If a load balancer fronts the pilot, send only the pilot names to that
site's owning node. Preserve the Host header and route ACME challenges
to that node. A second node does not share the release directory. Check
the origin directly before changing DNS or admitting customer traffic.

## DNS on static nodes

A static node can also serve DNS, so that it is one of the
[published nameservers](#published-nameservers). DNS is off on a static node
until you turn it on, and a static site has no DNS zone until an owner turns
one on for it. Without a zone the account sees no **DNS** tab.

### Turn DNS on for the node

Do the steps in this order.

1. Run a panel and an agent that support DNS on static nodes (newer than
   1.11.0). The node needs what every
   [cluster nameserver](https://github.com/pidginhost/ph-panel-agent/blob/main/docs/book/src/dns-clustering.md#prerequisites-and-heartbeat-identity)
   needs, Knot 3.4 or newer included.
2. On the node, set the CSM firewall ports. Keep a second SSH session open and
   a copy of the old `/etc/csm/csm.yaml`. `firewall.tcp_in`, and
   `firewall.tcp6_in` if you use it, must list every TCP port the node serves,
   such as your SSH port, 53, 80 and 443. Leave TCP 853 out: only the other
   cluster servers may reach it. Keep UDP 53 open and the firewall enabled.
3. Add to `/etc/phpanel/agent.yaml`, then restart the agent:

   ```yaml
   provisioners:
     dns: "knot"
   ```

4. Check from another host that Knot answers on UDP and TCP. A refusal is
   an answer: the node has no zone yet.

   ```sh
   dig @192.0.2.10 phost.example SOA
   dig @192.0.2.10 phost.example SOA +tcp
   ```

5. In **Nodes**, edit the node, turn on **DNS server** and save. The switch is
   there only when editing. While the agent is offline or does not report that
   it can serve DNS, the save is refused with "Update the agent installer before
   adding a static node. For DNS on a static node, set provisioners.dns: "knot"
   in its agent.yaml and restart the agent. The agent must be up to date and
   online." An install command issued after this writes the setting into
   `agent.yaml`, so a reinstall keeps it.
6. Name the node in [Settings, Fleet, Nameservers](#setting-the-nameservers-from-the-admin-panel).
   Read [Before you name a nameserver](#before-you-name-a-nameserver) first.

A hosting node with DNS on can be changed to static, and **DNS server** stays
on in the panel. Its agent, however, leaves DNS off under `profile: "static"`
until `agent.yaml` names `provisioners.dns`. Add the setting of step 3 when you
set the profile.

To turn DNS off again, follow the order in the agent's
[configuration guide](https://github.com/pidginhost/ph-panel-agent/blob/main/docs/book/src/configuration.md#dns-on-a-static-node).

### Before you name a nameserver

A nameserver is hard to take back, so decide first whether a node with
customers' sites should be one:

- The list cannot drop the node: removing its nameserver, or binding the name to
  another node, is refused.
- The node cannot be deleted.
- While the cluster is active, its IP addresses, its type and its **DNS server**
  switch cannot be changed. The same holds without a cluster once it has
  published zones.

See [Changes refused while the cluster is active](#changes-refused-while-the-cluster-is-active).
Then check the names:

- Check that no hosted domain equals a new nameserver name or is below it, such
  as `ns1.phost.example` itself. Once a name is in the list such a domain cannot
  be added, but one that is already there stays.
- Each name must already resolve in public DNS to exactly its node's IPv4 and
  IPv6 addresses. See [Adding nameservers](#adding-nameservers).
- If a hosting account is to hold the domain with the nameserver names, add the
  domain and the address records of those names before the names join the list.
  Afterwards nobody can add them, and nothing adds them by itself. A static site
  gets them when its zone is turned on.

### Turn on DNS for one site

Owners only. In the admin panel open **Domains**, open the site's domain and
select **Turn on DNS**, then confirm.

The panel creates the zone with the published nameservers and sends it to the
node. The zone gets:

- an A record for the domain and for each of its other names inside it;
- an AAAA record for those names only when the account has a dedicated IPv6
  address;
- an A record, and an AAAA record when the node has an IPv6 address, for each
  nameserver name inside the zone, with the address of that nameserver's node;
- the panel's [CAA records](#certificate-authority-caa-records).

No mail records are added. The account then has a **DNS** tab for this site and
edits the records there. Other sites of the account are not affected. DNS
cannot be turned off again for a site; removing the domain removes its zone.

**Complete the zone**, on the same page, adds the nameserver addresses the zone
lacks, for example after a nameserver joined the list, adds missing CAA records
except those the customer deleted, and sends the zone again. It changes no
address that is already there and adds none for the site or its other names.

| Message | What to do |
|---|---|
| "This name follows another site. Turn on DNS for the site's own domain." | Open the site's own domain. |
| "DNS can be turned on only for a registered domain, not for a name below one." | `phost.example` can have a zone, `shop.phost.example` cannot. |
| "DNS is off on the server of this account. Turn it on for the server first." | [Turn DNS on for the node](#turn-dns-on-for-the-node). |
| "DNS is not set up on this server yet" | Save the nameserver list, and check the IP addresses of the nodes. |
| "A CNAME record is at the name of one of the panel's nameservers. Delete the CNAME in the DNS tab of the account, then select 'Complete the zone'." | Do that. |
| "DNS zone deletion still pending" | A former zone of this name is still being removed. Try later. |
| "The DNS service has no room for this change" | See the capacity limit under [DNS publication](#dns-publication). |

While the account has a zone and the
[DNS cluster is active](#changes-refused-while-the-cluster-is-active), it
cannot move to another server.

### Records at the nameserver names

In every zone, for hosting and static accounts alike, the records at a current
nameserver name are protected, because every domain that uses the nameserver
depends on them:

- They cannot be created, changed or deleted: "This name is one of the panel's
  nameservers. Its records cannot be changed here." A zone import and a cPanel
  import leave them as they are and list what they skipped. The one exception:
  a CNAME there can be deleted.
- A domain or an account whose zone holds such a record cannot be deleted: "The
  DNS zone holds the panel's nameservers, so the domain and its account cannot
  be deleted". Move the nameservers to other names first.

Suspending the account leaves the zone served.

### Move the domain that holds the nameservers

This moves `phost.example`, with nameservers `ns1.phost.example` on a static
node (`192.0.2.10`) and `ns2.phost.example` on a second node (`192.0.2.20`),
from another DNS provider to these two.

1. Export the zone at the old provider and keep the file as the record of how
   it was. If the domain has DNSSEC there, remove its DS record at the registrar
   and wait for it to expire.
2. At the old provider add A records, and AAAA records where the node has an
   IPv6 address, for both nameserver names, with the exact node addresses and no
   proxy in front.
3. [Turn DNS on](#turn-dns-on-for-the-node) for both nodes, then save only
   `ns2.phost.example` in the nameserver list. `ns1.phost.example` joins in
   step 8: a second nameserver is activated only when the panel has a zone to
   copy.
4. Create the static site `phost.example` in an account on the static node, add
   `www.phost.example` under **Names**, publish it and check it on the node.
5. At the old provider point the site's records at the static node, with no
   proxy in front, and check that the certificate is issued.
6. [Turn on DNS](#turn-on-dns-for-one-site) for the site.
7. Bring over the other records. With few of them, add them by hand in the
   site's **DNS** tab: MX, TXT and other names. Step 6 already made the address
   records of the site.

   With many, import a zone file. Export the zone at the old provider again, now
   that step 5 repointed the site, and use that file: the one from step 1 still
   holds the old addresses. A provider that proxies a site may export the
   proxy's addresses or the origin's, so check every address in the file,
   `@` and `www` first: they must lead to `192.0.2.10`. Correct a wrong one in
   the file before you import.

   An import replaces the zone, it does not merge. It deletes every record,
   those of step 6 and those added by hand included, and adds those of the file.
   Only the apex NS and SOA records and the records at the nameserver names
   stay, and the panel then applies its CAA setting again. The preview gives how
   many records would be added and deleted and lists those it skips, not the
   addresses it would add.

   The **DNS** tab has no import, and DNS Manager does not work for a static
   account. Use the account API, signed in to that account: create a token with
   **Full access (all scopes)** under **API tokens** and revoke it afterwards.

   ```sh
   jq -Rs '{bind_data: .}' phost.example.zone > import.json
   api=https://panel.example.com/api/account/domains/$DOMAIN_ID/dns
   post() {
     printf 'Authorization: Bearer %s\n' "$TOKEN" |
       curl -fsS -H @- -H 'Content-Type: application/json' \
         --data-binary @import.json "$api/$1"
   }
   post import/preview   # changes nothing
   ```

   Read the preview, then import:

   ```sh
   post import
   ```

8. Add `ns1.phost.example` to the nameserver list and wait until the list is
   active. Then select **Complete the zone** on the domain's page, which adds
   the address of `ns1`, and run **Apply to all zones** on the Nameservers card,
   which adds `ns1` to the NS records.
9. In the **DNS** tab check that `@` and `www` still hold the node's address.
   Then compare every name on both nameservers with the old
   provider, for example `dig @192.0.2.20 www.phost.example A +norecurse`.
10. At the registrar set the nameservers to `ns1.phost.example` and
    `ns2.phost.example`, with glue records for both. The names are inside the
    zone they serve, so without glue nothing resolves. Check the glue at the
    servers of the parent zone.
11. Keep the old provider's zone, nameserver names included, unchanged for at
    least 48 hours. To go back, set the old nameservers at the registrar.

### Limits

- **A node's address changes.** The panel does not rewrite zone records when you
  change a node's IP address. While the cluster is active, or once it has
  published the node's zones, the change is refused. Otherwise you can change
  it, but the nameserver name's own record is protected. To correct it, rename
  the nameserver to a temporary name in **Settings, Fleet, Nameservers**, fix
  the record in the account's **DNS** tab, then restore the name. Add no domains
  in between: their zones would get the temporary name.
- **Other names of a site.** A name added after DNS was turned on gets no
  records; add them in the **DNS** tab. A removed name leaves its records in the
  zone.
- **IPv6.** Turning DNS on does not give a site IPv6 unless the account has a
  dedicated IPv6 address.
- **Account moves.** Do not turn DNS on while the account is being moved. With
  the cluster active the move then stops and rolls back, or ends as failed
  with both copies kept; if it fails after the destination was set up, the way
  back is refused and the account stays suspended until you repair it.

## Static sites in moves, restores and imports

An account with a live static site can move only to a server whose agent
supports static sites and has reported recently. Otherwise the move, and a
change of the account's server, answers `409 node_unsupported` before anything
is changed. The same is checked when the job starts and again right before the
account is switched to the new server; a refusal there ends the migration and
the account stays on its server. On a hosting plan, an unpublished site does not
stop a move. A dedicated static account always requires a ready static
destination, including before the first deployment. Check the names that
still resolve to the old node, verify unresolved names manually and update
external DNS or the load balancer after the move.

A static account without a DNS zone can move while the
[DNS cluster is active](#changes-refused-while-the-cluster-is-active). All
other accounts are refused then.

A full restore brings back the versions and the live one of the snapshot. The
panel then reads from the server which version is live. When the snapshot has
no version, the domain and its parked domains go back to their folder from
before the first deploy, and static hosting stays on. If the server does not
answer, the restore still succeeds, and the panel log names the account and
the domain.

A restore of single paths into `sites/<domain>` tells the panel nothing. Make
a version restored that way live at once, through the account API: the server's
hourly cleanup removes a version that is not among those a site keeps.

A cPanel import leaves out every document root of a domain whose static
hosting is on, and every one whose copy would write into that domain's
folders. Nothing is copied into them. The report lists each as an error with
the domain and the reason, and the rest is imported. To import the files, turn
static hosting off for the domain and run the transfer again.

## Publishing a static site

Open **Domains**, choose a main or addon domain, then **Static hosting**.
This tab only appears on a server that supports static sites. Turn hosting
on, add an optional version note and drop a ZIP or tar.gz archive onto the
upload area. Choosing a file starts the upload. Keep the tab open. The
first successful deploy switches the domain and any parked domains linked
to it. To link a parked domain, edit its document root and select its target.

The routing option comes from `pidgin.toml` when the archive sets it. Change
the file and deploy again to override that choice. **Versions** lets you
publish an earlier version or delete an inactive one. Which ones are kept is
the account's choice, see
[Earlier versions of static sites](#earlier-versions-of-static-sites). Turning off static
hosting restores the previous document root and offers to delete the versions.

For a CI job, open **API tokens**, select **Only one site** and pick the
site. The selector uses `GET /api/account/domains?static_sites=true`, which
includes a site waiting for its first deploy. **Deploy static sites** grants
access to all static sites of the account and includes read access.

For archive rules, automation and error handling see the
[static site guide](static-sites.md). Roll out the agent first and check
the node reports `static_sites_v1` before troubleshooting a missing tab.

### Earlier versions of static sites

On a node whose agent reports `static_revisions_v1`, each account chooses in
the site's **Versions** whether to keep earlier versions. The choice applies to
all sites of the account. On keeps up to five per site in the customer's own
disk quota, storing only the files that changed. Off keeps none. The billing
integration can change it too. The audit log records changes made in the panel
as `static_revisions`, and those of billing as `service.revisions.on` and
`service.revisions.off`.

The panel is the source of truth. It makes the first choice of each account
once the node reports the capability: on for an account with a live static
site, or with a site that was turned off and still has versions that were live,
and off for all others. It then sends the choice and repeats it until the node
confirms it. The wait between attempts grows to ten minutes. An account that is
suspended or on billing hold waits until it is active again. After a move or a
full restore the node has to confirm the choice again. The panel works on four
accounts at a time, at most two of them on one node, and takes changed choices
before first ones.

A publish and going back do not wait for the confirmation, but the node must
have the choice first, as it would otherwise delete the version that is
replaced. The panel sends a choice that is not confirmed right before them. If
the node does not take it, the publish is tried again like for a node that does
not answer, and going back fails with the node as unavailable.

**Upgrade order.** Upgrade the agent of a node with the panel or before it.
Until the agent reports the capability the setting is not shown, no choice is
stored and the node keeps one previous version as before.

**No downgrade.** Never install an older agent on a node that has reported the
capability. It does not know how the versions are stored. If it happened,
install the new agent again and delete nothing by hand. Going back to a panel
from before 1.11.0 is possible, see
[Rollback past migration 214](release-process.md#rollback-past-migration-214).
With containers the choices are kept for the next upgrade. `phpanel-upgrade
rollback` loses those made since the upgrade.

**Remove the release volume.** A dedicated static node with
`tenants.static_release_root` no longer needs that volume. The agent moves the
versions into the homes. If the files that differ do not fit in an account's
quota, that site stays on the volume and works as before. Take the volume out
of use only in this order:

1. Check that the volume is mounted: `findmnt --mountpoint <root>` must print
   it. If instead each account has a mount of its own below the root, check each
   one with `findmnt --mountpoint <root>/<tenant-id>`. The tenant ID is the
   account's ID in the panel. The root itself can then be a plain folder. Stop
   if one that the node's configuration has is missing: a volume that is not
   mounted looks empty, and so would its backup. An account that never had a
   mount has none to check.
2. Back up the homes and the volume together, outside the node.
3. Upgrade the panel and the agent. The panel then sends the choice of every
   account, and no longer asks for room on the volume when it checks the
   capacity of this node. Check the sites and that you can go back to an earlier
   version. While a site is moved, turning earlier versions off deletes the
   version before the live one for good.
4. Wait until every account of the node is confirmed. This query on the panel's
   database lists those that are not:

   ```sql
   SELECT a.id, a.main_domain, a.status, a.billing_hold
     FROM accounts a LEFT JOIN static_revisions r ON r.account_id = a.id
    WHERE a.node_id = '<node id>' AND a.status <> 'deleted'
      AND (r.account_id IS NULL OR r.confirmed_version < r.version);
   ```

   An account that is suspended or on billing hold is never asked. It stays in
   the list until it is active again, so do not go on before that. For any other
   account that stays in the list, the panel's log has the last answer and the
   agent's log the reason, for example too little quota. Where the root
   is a plain folder with a mount for each account, an account that never had a
   mount there stays in the list for ever. You can leave it out if the node's
   configuration has no mount for it and no `current` or `previous` of its sites
   leads to `managed/`.
5. Check the mounts again as in step 1, and stop if one that the node's
   configuration has is missing. Right after
   that, run `find <root> -type f` as root. It must print nothing. Only an
   `aquota.user` file directly on the volume does not count, as it belongs to
   the volume's quotas. The query does not speak for domains that left their
   account, nor for accounts that are not on the node, so this check is needed
   too. If it prints anything else, stop and delete nothing. Follow "Files left
   on the volume" in the agent's provisioners guide.
6. Only then remove `static_release_root` and `static_release_quotas` from the
   agent's configuration and restart it. Without them the agent takes it that
   there is no volume, so versions that are still there can be lost. If they
   were removed too early, back up the volume before you put them back.
7. Before you unmount the volume, remove its mount from the requirements of the
   agent's systemd unit, or the agent may not start.
8. Keep the volume and its backup until the owner of the node decides about them.

"Move off the release volume" in the agent's provisioners guide has the details.

### Validate a static site

Use `scripts/smoke-test-static-sites.sh --help` for the environment. Run
this only on an isolated validation panel. It moves the entire disposable
account and removes its addon domain, including mail and subdomains.
Set the exact domain name in `PHPANEL_STATIC_CONFIRM_DELETE`. Use a fresh
addon with ACME enabled, two eligible nodes with working backups, and DNS
that follows the move. Configure HTTP-01 and arrange a renewal during
the test. The script waits for a new renewal event on the destination.
It does not force issuance.

The script publishes two archives and checks deep links, redirects and
headers before and after rollback. It uses the migration's own snapshot
and restore, checks the restored version and reads its file after
`keep_files=true` deletion. It leaves the account on the destination.
Revoke the test token and retire the disposable account after inspection.

## Static site upload limits

The owner can lower these limits in **Settings → Fleet → Static site upload
limits**. Sizes in this form are in bytes.

Static sites default to 512 MiB per archive, 2 GiB extracted and 50,000
entries. Owners can configure these limits through the
system settings API (`PUT /api/admin/settings`) with
`static_sites.max_archive_bytes`, `static_sites.max_extracted_bytes` and
`static_sites.max_entries`. Use positive whole numbers. The archive maximum
is 1,153,433,600 bytes (1,100 MiB). The other maxima equal their defaults.
Invalid settings return `422 invalid_setting_value`. Upgrade every receiving
node before raising the archive limit. Budget for concurrent staging slots,
full extracted releases, including per-account quotas.

A node whose agent reports `static_revisions_v1` keeps everything in the homes,
see [Earlier versions of static sites](#earlier-versions-of-static-sites). The
live version and its replacement have to fit in the account's quota together,
apart from the files they share.

An older agent also needs space for rollback copies. On dedicated nodes it can
use `tenants.static_release_root` on a separate filesystem. Prepare per-tenant directories and quotas there or
enable `tenants.static_release_quotas` on an agent with automatic quota
support and a dedicated ext4 mount with user quotas already enforced.
The agent sets a release cap of four times the plan disk allowance.
It never purchases additional capacity.
The live tree stays in the home. Back up the second volume to keep rollback
history across moves. See the agent guide on managed release storage.
Before upgrading, back up any additional history you want to keep. Such an
agent keeps one rollback for each live site and prunes surplus versions
on successful switches and hourly cleanup. Allow space for both versions
plus the incoming release until the switch succeeds.

With every agent, the opening answer and the state of each deploy show the
limits in force. To let a billing portal upload from the customer's browser, list its origin in
`PHPANEL_UPLOAD_ORIGINS` (see [Security](security.md)).

## Delete a Git repository

The account's Git page asks for confirmation before deleting a repository.
Cancel or Escape closes the dialog and returns keyboard focus to that row's
Delete button. A failed deletion shows an error and keeps the row available
for another confirmed attempt.

## File access policy

PH Panel's supported tenant file-management paths are:

- the panel-integrated file-manager app for browser-based browse/read/write,
  search, archive, extract, chmod, move, copy, and delete workflows;
- the account API with a `files:write` token limited to the caller's
  addresses, for scripted uploads (see [Developer access](developer-access.md));
- static site deploys and git deploys.

Tenant system accounts have a `nologin` shell, and the agent configures no
SSH, SFTP or FTP access for them. Keep FTP disabled on nodes.

## Mail client autoconfig

The panel serves public client-configuration XML for active locally-routed
hosted domains:

- `GET /mail/config-v1.1.xml?emailaddress=user@example.com`
- `GET /.well-known/autoconfig/mail/config-v1.1.xml?emailaddress=user@example.com`
- `GET /autodiscover/autodiscover.xml?email=user@example.com`
- `POST /autodiscover/autodiscover.xml` with an Outlook Autodiscover request body.

The response is domain scoped, not mailbox scoped. The panel validates that the
requested email domain is active in PH Panel and still uses local mail routing,
then returns IMAP and SMTP settings without checking whether the local part
exists. This avoids turning the endpoint into a mailbox enumeration oracle and
also covers aliases/forwarders. Domains switched to remote mail routing return
404 so clients do not auto-configure against the PH Panel mail stack by mistake.

Returned settings use the same convention as the mail DNS automation:

- incoming IMAP: `mail.<domain>`, port `993`, SSL/TLS
- outgoing SMTP submission: `mail.<domain>`, port `587`, STARTTLS
- username: the full email address

Tenants see the same values in the account panel, for apps that need them
entered by hand: in a mailbox's "Connect a mail app" section and in Account →
Email → Domain settings. Both read `GET /api/account/domains/:id/mail-client-settings`,
which takes them from the same place as the discovery endpoints
(`core/internal/mailclient`), so the two cannot disagree. A remotely routed
domain gets no servers there, only a pointer to its provider.

For locally routed mail, set `PHPANEL_PUBLIC_URL` to a public panel URL with a
DNS hostname. Mail DNS publishes `autoconfig.<domain>` and
`autodiscover.<domain>` CNAMEs to that host and
`_autodiscover._tcp SRV 0 0 443 <panel host>.`. Each name with a tenant record
is skipped independently. If the panel hostname changes, the next mail DNS
run updates the records the panel owns.

Serve `/autodiscover/autodiscover.xml` over HTTPS on port 443 of the panel
host. Outlook can use the SRV target and check that host's certificate even
when the certificate does not cover `autodiscover.<domain>`. Without a public
panel hostname, route the discovery hostnames or the domain's
`.well-known/autoconfig` path to the panel manually. IMAP and SMTP still use
`mail.<domain>`.

The same automation also publishes the RFC 6186 / RFC 6764 service-discovery
records so Apple Mail, Thunderbird, and similar clients can configure themselves
from DNS alone:

- TLS-RPT `_smtp._tls TXT "v=TLSRPTv1; rua=mailto:postmaster@<domain>"`.
- `_imaps._tcp SRV 0 1 993 mail.<domain>.` and
  `_submission._tcp SRV 0 1 587 mail.<domain>.` for the served IMAPS + 587
  STARTTLS submission endpoints.
- "Do-not-use" SRV (`SRV 0 0 0 .`) for `_imap._tcp`, `_submissions._tcp`,
  `_pop3s._tcp`, and `_pop3._tcp` so clients never probe plaintext IMAP/POP, the
  unserved implicit-TLS submission port (465), or POP3S.
- CalDAV/CardDAV autodiscovery: `_caldavs._tcp` / `_carddavs._tcp` SRV pointing at
  `mail.<domain>` on the agent's DAV port (8843) plus the RFC 6764 `path` TXT for
  `/.well-known/caldav` and `/.well-known/carddav`.
- MTA-STS: every mail domain defaults to `mta_sts_mode` `testing` (report-only,
  no delivery impact), so the policy rolls out automatically once the mail node
  has a known public IP. `mta-sts.<domain>` A/AAAA follows the mail node and
  `_mta-sts` TXT carries the `STSv1` policy id (the id changes whenever the
  policy changes, so senders refetch). The agent serves the policy host itself
  (see ACME & SSL, "MTA-STS policy host"), so deploy the agent release before or
  with the panel. Raise a domain to `enforce` only after confirming the policy
  host serves a valid cert; set `none` to opt out, which also retracts the
  panel-managed host and TXT records.

JMAP is not published because the stack exposes no JMAP endpoint.

Mail DNS starts when a domain verifies, including at creation. For verified
domains it also runs when a mailbox is added, when the MTA-STS mode changes
and on every Push config or account migration replay.
Each run only writes rows the panel owns. A row the automation creates is
marked managed; it is the only kind of row the automation updates (for example
when the node's mail IP changes) or removes (stale MTA-STS records). Any record
the tenant publishes keeps its slot: the panel does not rewrite it and does not
add a competing record next to it. That covers a custom MX, an SPF record with
extra includes, a stricter DMARC policy such as `p=reject`, a `mail` host
pointing elsewhere, and a tenant's own MTA-STS policy. Nothing is ever added at
a name that holds a CNAME. Editing a managed record in the DNS editor hands it
to the tenant for good. Deleting one puts the slot back in play: the next run
publishes the panel's record again.

Custom service-discovery targets, DAV paths and TLS reporting destinations
also reserve their protocol slots. TXT values split across quoted strings
are matched as one value. Each mail DNS pass commits all its changes together
and waits for concurrent DNS edits, so it cannot overwrite or delete a record
using stale ownership. Routing and MTA-STS settings are reloaded after the
agent call and remain stable until commit. A write failure rolls back the pass
and is reported to the caller.

Records that existed before ownership was tracked were classified once, on
upgrade: a row counts as managed only when it is exactly what the automation
writes for that domain (same name, type, content, priority, and a 3600 TTL).
For the `mail` and `mta-sts` address records that means the address matches
the zone's managed SPF record or the account's node. The DKIM key under the
`phpanel` selector is always the panel's. Everything else, including any
record whose TTL was changed, is treated as the tenant's.

Mail-enabled agents also emit Postfix queue and rspamd action metrics through
the normal node event stream every five minutes. Use the admin Mail ops page for
queue depth, deferred backlog, capped queued sender/recipient samples, and
rspamd scanned/learned/action counters. Owners can act on one reviewed queue
ID at a time from that page: hold, release, requeue, delete, or train rspamd as
spam/ham. These samples are kept out of the fleet event feed so periodic
telemetry does not bury operator-relevant events.

Plans also carry an optional outbound mail cap in messages per hour. A value of
`0` leaves the mail-enabled node's default rspamd authenticated-user cap in
effect; a positive value is sent in tenant desired state and rendered by the
agent into rspamd's ratelimit config for that tenant's mailboxes.

Tenants can tune inbound spam filtering from Account → Email → Spam filter. The panel
stores `standard`, `strict`, or `relaxed` plus a subject prefix, then emits a
tenant update so rspamd settings on the mail node match the selected policy.

Tenants manage mail from Account → Email. The Mailboxes and Forwarders tabs
load every live domain's mailboxes and forwarders at once; the domain filter
(`?domain=`) and the search box only narrow the loaded lists, so switching
domains never races a request. Each list shows loading progress or an error
with Retry. An empty list message appears only after a successful load.

Each mailbox has its own page (`/email/<id>/<section>`) for storage and
cleanup, its status, the autoresponder, filters, forwarding, export and
import, the password, and deletion. A section with unsaved edits asks before the tenant
navigates away. A password change stores the new hash, audit-logs the update,
and pushes an `EmailAccount` update to the owning agent so Dovecot/Postfix use
the new credential without recreating the mailbox. A domain's page shows only
an email summary that links to the hub.

A mailbox's quota can be changed from its "Manage storage" section. The new
quota must stay within the plan's per-mailbox limit and may not be lower than
the mailbox's last known usage (as the node last reported it or a storage check
refreshed it); the tenant cleans the mailbox up first. The panel then pushes an
`EmailAccount` update and the node rewrites the Dovecot quota for the mailbox.

A mailbox's Status section suspends parts of it without deleting it. The
three switches are independent and saved together
(`PATCH /api/account/email-accounts/:id/suspension` with `login`, `incoming`
and `outgoing`); stored mail is kept either way, and the list shows a badge
for each suspended part.

- Login refuses IMAP, POP3, webmail, calendar and contacts sign-ins and SMTP
  sending for the mailbox's own login. Saving it ends the mailbox's webmail
  sessions and pending logins, and the node ends its open IMAP and POP3
  sessions. Mail still arrives.
- Incoming refuses mail to the address at SMTP with a permanent error, and
  the node stops forwarders, of any tenant, from delivering into the mailbox.
  Any delivery that still reaches it, such as mail a script hands to
  sendmail on the node, bounces.
- Outgoing refuses sending from the mailbox and stops other mailboxes of the
  account from using its address as sender; its autoresponder and redirect
  filters pause until the switch is cleared.

The panel stores the flags on the mailbox row, audit-logs the change, and
pushes the normal `EmailAccount` update; the agent's contract and node
behaviour are in the agent book's "Mailbox suspension" section. A script that
hands mail to sendmail on the node can still use an outgoing-suspended address
as sender. Mailboxes
no longer have a `suspended` status: migration 192 turned any such row into
an active mailbox with all three parts suspended.

Mailbox autoresponders are managed from the mailbox page. The panel stores
the enabled flag, subject, and message on the mailbox row, then pushes the
normal `EmailAccount` update. Mail-enabled agents render that state as a
managed Dovecot Sieve `vacation` pre-script for the mailbox. Turning the
autoresponder off keeps the saved subject and message.

Mailbox filters are managed from the mailbox page. Tenants can match
From, To, Cc, Subject, or body text and then keep, discard, redirect, or move
the message into a folder. The panel stores validated structured filter rules
on the mailbox row and pushes the normal `EmailAccount` update; the agent
renders the rules into the mailbox's managed active Sieve script.

Per-domain mail routing is controlled from Account → Email → Domain settings,
which also holds the domain's MTA-STS mode and the deliverability check. `local`
routing keeps the domain in the agent's Postfix virtual mailbox domain map;
`remote` routing leaves the panel rows intact but removes the domain from that
map on the next domain push, so inbound mail follows external MX routing rather
than being accepted locally. For a remote-routed domain the mail DNS automation
publishes only the panel's DKIM key. It never adds, changes or removes the MX,
SPF, DMARC, `mail` host, client discovery or TLS-RPT records there; point them
at the external provider in the DNS editor. The panel's own MTA-STS records are
retracted because the node no longer serves that policy.

Forwarders support both explicit source addresses and per-domain catch-all
aliases. Catch-all rows are stored and pushed as `@domain.tld` Postfix virtual
alias entries, so mail for otherwise-unmatched local parts routes to the chosen
destination without creating individual mailbox rows. A source can have several
destinations; deleting one forwarder leaves its other recipients in place.
Editing a forwarder sends the node the new source and destination pair before
it removes the old one, so mail for the source is never left without a route
(for a moment both may deliver). The old pair is removed only after the node
accepts the new one; if it does not, the old route stays until the account is
resynced. Two edits racing on one forwarder each remove the pair they replaced.
The edit is an `email_forwarder.updated` webhook event, not a deletion and a
creation.
Failed database deletions leave node recipients untouched. Removing a domain
removes its forwarders too. The panel commits both changes together before
pushing the removals to the node. If database cleanup fails, neither change is
committed; a concurrent forwarder creation cannot leave an alias on the deleted
domain. Node pushes run asynchronously; failures appear in the panel logs.

Mailbox local parts and forwarder addresses follow the rules the mail node
enforces. A local part uses only letters, digits, and `.`, `_`, `-`, `+`, `=`,
with no leading, trailing, or doubled dot and at most 64 characters; mailbox
local parts are stored in lower case. A forwarder source is an address on the
domain it is created under, or that domain's catch-all. A destination is one
full address on a host name with at least two labels. The panel rejects
unsupported address syntax with a 422 before it stores the
row or pushes it to the node. Mail can only be added to a domain the account
owns under every spelling of its name: if another account holds the same
domain name in different letter case, the request fails with a 403
`mail_domain_not_owned`.
The ownership check includes surrounding Unicode whitespace in legacy names
and also applies to cPanel imports and mail orphan adoption. Adoption accepts
catch-all forwarders and resolves mixed-case parent domains, but never attaches
mail to a deleted domain.

## Changing the main domain

A new main domain must fit a DNS zone and pass the same name checks as
at account creation. You can select a domain the account already hosts.
If another account claims a conflicting domain before the edit is saved,
the panel returns a conflict and leaves all account settings unchanged.
Changing this setting alone does not create a site or DNS zone.

## Launching tenant apps

An app switched off for the account returns `403 app_disabled` even if a
saved connection is missing or invalid.

The account SPA launches the file, database and DNS managers with a
short-lived launch token. Every panel URL in that token comes from
`PHPANEL_ACCOUNT_PUBLIC_URL`, never from the request `Host` header: agent-backed
file and database sessions and every DNS session send a panel access token to
it on each call, and it is the app's "Back to Panel" link. Set it to the account SPA origin,
for example `https://panel.example.com`. When it is unset, app launches return
`503 account_url_not_configured`. Use an absolute HTTP(S) origin without
credentials, a path, query or fragment; a trailing slash is allowed. Invalid
nonempty values fail startup validation, and the launch handler refuses them
with `503 account_url_invalid`. Tenants who reach the panel through a reseller
client hostname are sent back to this origin as well.

## Impersonating a tenant

Owners (from the admin SPA) and resellers (from the account SPA) can
impersonate a tenant to troubleshoot as that user. The two SPAs are
served on different origins, so impersonation hands the session over with
a one-time, single-use code rather than a shared token: the impersonate
button mints the code, the browser is redirected to the account SPA,
which exchanges the code for the tenant session. Clicking the X in the
amber banner ends impersonation and returns the operator to their own
management UI. Owner sessions stay on the admin origin; reseller sessions
are restored from tab-scoped storage when the handoff stays on the account
origin.

The panel checks each operator on handoff, on every request and at refresh.
If an owner signs in as a reseller and then as a tenant, both operators must
remain active. Changing an operator password or suspending a reseller
invalidates pending handoffs and sessions. Reactivation does not restore them.
A reseller who loses the account loses access on the next request.
These checks cover app calls to the panel. During impersonation you can
open DNS Manager and use agent-backed file and database connections.
Only the tenant can launch an app with a saved FTP, database or IMAP
connection, or create and rotate API tokens. You can still list and revoke
tokens. Older tokens that an operator created stay valid until they are revoked.

For this to work the panel must know both external origins:

- `PHPANEL_ACCOUNT_PUBLIC_URL` — the account SPA origin (the `:7979`
  service, e.g. `https://panel.example.com`). The admin SPA redirects
  here to assume a tenant. App launches need it too (see above).
- `PHPANEL_ADMIN_PUBLIC_URL` — the admin SPA origin (the `:7980` service,
  e.g. `https://admin.example.com`). Owners are returned here on stop;
  falls back to `PHPANEL_PUBLIC_URL` when unset.

`deploy/bare-vm/install.sh` seeds host:port defaults and
`deploy/panel-https/install.sh` rewrites them to the TLS subdomains.
If `PHPANEL_ACCOUNT_PUBLIC_URL` is unset the impersonate endpoints return
`503 account_url_not_configured` instead of starting a broken redirect.
Owner impersonation also requires either `PHPANEL_ADMIN_PUBLIC_URL` or
`PHPANEL_PUBLIC_URL`; otherwise it returns `503 admin_url_not_configured`.
The codes live in Redis for 60 seconds and are consumed on first use.

## Reseller client hostnames

Save a public HTTPS logo URL to see its preview. Use a DNS hostname without
credentials or a custom port. Editing the URL hides the old preview until
the next save. For external logos, the browser loads the image from the
provider in a sandboxed frame with no referrer. The panel server never
downloads the image. Changing the saved URL invalidates the previous
preview. The browser may still have the old image cached.

A reseller's whitelabel settings can name a client hostname, such as
`panel.reseller.example`, that the reseller points at the panel. Anyone who
opens the panel on that name sees the reseller's branding on the login
page. Owners set it on the reseller's edit page; owners and resellers can
also set their own through `PUT /api/whitelabel`. Tenants cannot own
whitelabel settings (`403`).

The panel refuses a client hostname that:

- is not a plain DNS name of at least two labels (no scheme, port, path,
  wildcard, underscore, or IP address; enter an internationalized name in
  its `xn--` form): `422 invalid_client_hostname`;
- equals or falls under one of the panel's own hostnames, taken from
  `PHPANEL_PUBLIC_URL`, `PHPANEL_ACCOUNT_PUBLIC_URL`,
  `PHPANEL_ADMIN_PUBLIC_URL`, `APP_URLS`, and `PHPANEL_GRPC_SERVER_ADDRS`:
  `422 client_hostname_reserved`;
- is already claimed by another owner or reseller, in any letter case:
  `409 client_hostname_taken`.

Names are stored in lowercase without a trailing dot. The panel's own
configured hostnames are converted to ASCII IDNA form, so a Unicode panel
URL also reserves its `xn--` spelling. Scheme-less host:port values are
included in the reserved names.

The panel's own hostnames always get the installation branding, even when
a stored claim names one of them; that covers claims written before these
checks and a panel hostname added to the configuration after a reseller
claimed it.

Migration 000155 normalizes existing rows: it lowercases
every client hostname, drops the claims held by tenant accounts, and where
two claims now differ only in case keeps the owner's, otherwise the oldest,
and clears the rest. Check the whitelabel settings of affected resellers
after upgrading.

## Inspect state

```bash
phpanelctl info
# CA fingerprint : sha256:7c4f...ae2b
# CA not-after   : 2036-04-21T10:55:00Z
# CA subject     : PHPanel Root CA
```

Use this when the operator on the hosting-server side needs the fingerprint again (for a replacement install, for example).

## Recovery scenarios

### Bootstrap fails on the agent side

If `phpanelctl bootstrap` fails with "initiate: ... Unauthenticated", the agent rejected either the token or the CA fingerprint. Check:

- Did you copy the exact value the CLI printed (no trimming, no quotes-around-quotes)?
- Is the agent config using the panel's **current** CA fingerprint? A stale fingerprint will fail even if the token is fresh.

Correct the config and rerun `phpanelctl bootstrap <node-id> --token <plaintext>`. The token is still pending.

### Bootstrap succeeded on the agent but failed on the panel

The CLI surfaces this explicitly:

```
error: bootstrap: agent reports already finalized but panel has no record for node <id> —
the prior bootstrap committed on the agent but failed on the panel;
resolve by redeploying the agent with a fresh key or by manually
setting nodes.bootstrapped_at and nodes.agent_cert_fingerprint to the
leaf the agent holds
```

A failed re-bootstrap can leave an older `bootstrapped_at` on the panel.
Retries only report success when the agent presents a valid certificate for
that node which the panel still trusts, including a previous leaf within its
renewal overlap. Otherwise the CLI reports that the already-finalized agent's
certificate is not trusted; the old timestamp does not hide the failed write.

Options:

- **Redeploy the agent** from scratch: wipe `certs_dir`, re-install, and rerun `phpanelctl issue-token` + `phpanelctl bootstrap`. This is the clean path.
- **Manually mark the node bootstrapped** if you can verify the agent is holding a valid cert. The row needs that leaf's `sha256:<hex>` DER fingerprint in `agent_cert_fingerprint` too: the panel accepts only the recorded leaf. Requires a DB update — escalate to engineering.

### Token expired

```bash
phpanelctl issue-token <node-id>   # mint a new one; the old one is invalidated
```

No further action on the agent side — the pre-seeded config keys are overwritten on next `issue-token` if you paste the new values.

## Revoke a compromised agent

```bash
phpanelctl revoke <node-id>
```

Marks `nodes.revoked_at` so the panel's gRPC server refuses subsequent mTLS connections whose client-cert CN matches the node id. The check runs inside `VerifyPeerCertificate` on every inbound TLS handshake — one indexed DB lookup per connection. The same check refuses a node that no longer exists and any leaf other than the one recorded for the node, so re-bootstrapping a node also cuts off every earlier copy of its cert. Existing in-flight connections are **not** torn down; an already-handshaked agent continues until it reconnects.

If the revocation was a mistake or recovery completed:

```bash
phpanelctl unrevoke <node-id>
```

The agent's recorded cert is still trusted, so reconnection resumes immediately; no re-bootstrap is required.

Full CRL / OCSP is out of scope for a single-panel single-CA fleet — the `revoked_at` column is the authoritative source and the VerifyPeerCertificate hook is the only enforcement point.

## Renew certs

Agent-driven and automatic — operators do not run a renewal command.

Each agent's `control.Renewer` checks its on-disk cert every 6 hours and, when the cert is within 30 days of expiry, generates a fresh ECDSA P-256 key, builds a CSR with the node id as the CN, and calls the panel's `RenewCert` RPC over the existing mTLS channel. The panel signs the CSR (1-year validity by default), persists the new fingerprint + not-after + issued-at on the `nodes` row, and returns the new cert. The agent writes cert + key atomically (temp file → rename) and hot-swaps its `CertStore` so inbound panel calls see the new certificate. No agent restart is needed; see below for the outbound control connection.

Three events are emitted on the agent → panel control channel for observability:

- `cert_renewal_started` — info — the agent is within the renewal window and is about to call `RenewCert`.
- `cert_renewed` — info — the new cert is on disk and live in the `CertStore`.
- `cert_renewal_failed` — error — the panel rejected the renewal or the local write/load failed; the agent keeps serving the old cert and retries on the next 6h tick.

The panel's `RenewCert` handler enforces a per-node rate limit of one renewal per 24 hours (anchored on `agent_cert_issued_at`) and refuses renewals for revoked nodes. From the moment the panel records the new cert, the handshake accepts only the new leaf and, for 72 hours, the leaf that asked for the renewal; that overlap is what lets an agent whose renewal response was lost keep connecting and renew again. Retrying with the previous leaf keeps its original deadline. A renewal that races with a trust change is rejected and must be retried. If a load failure on the agent leaves the in-memory `CertStore` and on-disk cert out of sync, the renewer rolls back the on-disk pair to the previous generation so the next tick re-attempts cleanly.

The agent's outbound control connection reads its client certificate from the `CertStore` at every TLS handshake. An established connection keeps the leaf it connected with; any later reconnect presents the renewed leaf, so reconnects keep working after the overlap ends. No restart is needed after a renewal.

If you need to force-renew (e.g. immediately after a CA rotation), revoke the node and re-bootstrap — there is no operator-facing renew command, by design.
