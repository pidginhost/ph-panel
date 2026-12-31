# API Reference

<!-- Generated from the panel router by core/internal/api/apiref. Do not edit;
run make apiref in core/ after changing a route. -->

This page lists the panel API routes, including optional agent downloads
and installation. Routes are grouped by who may call them. The same data
is published as an OpenAPI 3.1 document,
[openapi.json](api/openapi.json), which loads into Swagger UI, Redoc or a
client generator.

Most routes use JSON. File transfers, mail configuration and installer
downloads use other formats. Health and info return plain JSON objects.
In the usual JSON envelope, `data` holds the result, `error` a stable error
code, `detail` an optional human-readable reason and `meta` the paging of a
list (`page`, `per_page`, `total`).

Only the account routes accept API tokens (`phpt_`). A token passes a route
when it holds any one of the scopes listed for it. `*` passes every route a
token may call. Routes marked "session only" refuse every token. A scope
such as `dns:domain:{domainID}` must name the domain in the URL, and
`dns:domain:<id>` stands for any one domain. The zone list only includes
domains the caller can read. See [Security](security.md#api-tokens)
for scope and IP restrictions. In OpenAPI, `x-token-scopes`
lists these alternatives. An empty list means session only.

## Public

Caller: Anyone. Authentication: None. The sign-in routes take credentials or a one-time code in the body.

| Method | Path | Summary |
|---|---|---|
| GET | `/.well-known/autoconfig/mail/config-v1.1.xml` | - |
| POST | `/api/auth/impersonation-handoff` | Exchanges a one-time impersonation code for a tenant session. |
| POST | `/api/auth/login` | Authenticates a user with username and password. |
| POST | `/api/auth/logout` | Ends the browser session of the refresh token in the body and of the access token in the Authorization header: the refresh token stops working and every access token the session issued is refused. |
| POST | `/api/auth/refresh` | Rotates a refresh token, returning new access + refresh tokens. |
| POST | `/api/auth/verify-2fa` | Completes login by validating a TOTP code against a challenge token. |
| GET | `/api/branding` | Returns branding for the current hostname. |
| GET | `/api/branding/logo/{brand}/{version}` | - |
| GET | `/api/downloads/agent-tool/linux-amd64` | - |
| GET | `/api/downloads/agent/linux-amd64` | - |
| GET | `/api/downloads/cgexec/linux-amd64` | - |
| GET | `/api/health` | Returns the API health status. |
| GET | `/api/info` | Returns the application name and version. |
| GET | `/autodiscover/autodiscover.xml` | - |
| POST | `/autodiscover/autodiscover.xml` | - |
| GET | `/mail/config-v1.1.xml` | - |

## Signed-in user

Caller: Any signed-in owner, reseller or account user. Authentication: Session JWT.

| Method | Path | Summary |
|---|---|---|
| GET | `/api/apps/ping` | - |
| POST | `/api/auth/2fa/backup-codes` | Generates new backup codes (requires current TOTP code). |
| POST | `/api/auth/2fa/disable` | Verifies a TOTP code and disables 2FA. |
| POST | `/api/auth/2fa/enable` | Verifies a TOTP code and enables 2FA for the user. |
| POST | `/api/auth/2fa/setup` | Generates a new TOTP secret and QR code for the user. |
| GET | `/api/auth/2fa/status` | Returns the current 2FA status for the authenticated user. |
| GET | `/api/auth/me/` | - |
| PUT | `/api/auth/me/` | Changes the caller's own profile. |
| GET | `/api/auth/me/preferences/{app}` | Returns the caller's preferences for an app as a key-value map. |
| PUT | `/api/auth/me/preferences/{app}` | Saves the caller's preferences for an app. |
| GET | `/api/auth/me/sessions` | Returns every session of the caller that can still refresh, with a `current` flag for the caller's own session. |
| DELETE | `/api/auth/me/sessions/{id}` | Ends the session: its refresh token stops working and every access token it issued is refused. |
| GET | `/api/whitelabel/effective` | Returns the effective whitelabel settings for the current user. |

## Whitelabel settings

Caller: Owner or reseller. Authentication: Session JWT.

| Method | Path | Summary |
|---|---|---|
| GET | `/api/whitelabel/` | Returns the current user's own whitelabel settings (for editing). |
| PUT | `/api/whitelabel/` | Creates or updates the current user's whitelabel settings. |

## Owner

Caller: Owner. Authentication: Session JWT.

| Method | Path | Summary |
|---|---|---|
| GET | `/api/admin/account-migrations` | - |
| GET | `/api/admin/accounts` | Returns a paginated list of all accounts with user details. |
| POST | `/api/admin/accounts` | Creates a new hosting account. |
| GET | `/api/admin/accounts/{id}` | Returns a single account by ID with enriched info. |
| PUT | `/api/admin/accounts/{id}` | Updates an account's details. |
| DELETE | `/api/admin/accounts/{id}` | Tears the tenant down: agent deprovisions everything, panel soft-deletes account + user rows. |
| POST | `/api/admin/accounts/{id}/activate` | Reverses Suspend: php-fpm restarts, nginx serves the normal vhost again, mail resumes. |
| POST | `/api/admin/accounts/{id}/db-cluster-migrate` | Accepts a move of an account's PostgreSQL databases onto a Patroni cluster and answers 202 once the migration row is claimed. |
| POST | `/api/admin/accounts/{id}/migrate` | Accepts a suspended backup/restore move to a destination node with compatible backup repository access. |
| GET | `/api/admin/accounts/{id}/migrations` | - |
| GET | `/api/admin/accounts/{id}/move-dns` | Checks external DNS before a static tenant changes nodes. |
| PUT | `/api/admin/accounts/{id}/plan` | - |
| POST | `/api/admin/accounts/{id}/suspend` | Transitions the account to `suspended`. |
| GET | `/api/admin/apps` | Returns all app catalog entries sorted by name. |
| POST | `/api/admin/apps` | Inserts a new app catalog entry. |
| POST | `/api/admin/apps/push` | Triggers a synchronous fan-out of the app catalog to all nodes. |
| PUT | `/api/admin/apps/{id}` | Overwrites all mutable fields of an existing catalog entry. |
| DELETE | `/api/admin/apps/{id}` | Removes an app catalog entry. |
| GET | `/api/admin/audit-logs` | Returns a paginated, filterable list of audit log entries. |
| GET | `/api/admin/backups` | Returns the fleet-wide backup catalog. |
| GET | `/api/admin/backups/events` | Returns recent node_events rows scoped to backup resources. |
| POST | `/api/admin/backups/run-now` | Fires the scheduler's BackupNow off-band so the operator can trigger a snapshot pass without tying the fleet walk to the browser/proxy request lifetime. |
| DELETE | `/api/admin/backups/{id}` | Forgets the snapshot on the agent and drops the catalog row. |
| POST | `/api/admin/backups/{id}/restore` | Starts a full restore of a catalog snapshot on behalf of an admin and answers 202 once it is recorded; the restore runs as a background job. |
| GET | `/api/admin/connection-logs` | - |
| GET | `/api/admin/connection-logs/stats` | - |
| GET | `/api/admin/cpanel-migrations` | Returns the caller's jobs. |
| POST | `/api/admin/cpanel-migrations` | Records a new import job. |
| POST | `/api/admin/cpanel-migrations/probe` | Reports what a source would offer, before a job exists. |
| GET | `/api/admin/cpanel-migrations/{id}` | Returns one job. |
| DELETE | `/api/admin/cpanel-migrations/{id}` | Discards a finished job and whatever it still holds on the node. |
| POST | `/api/admin/cpanel-migrations/{id}/apply` | Records the operator's review so the job can carry on. |
| GET | `/api/admin/cpanel-migrations/{id}/archive` | Reports how much of the archive the node already holds, which is where an interrupted upload continues from. |
| POST | `/api/admin/cpanel-migrations/{id}/archive` | Accepts one slice of an operator-supplied archive and forwards it to the destination node. |
| POST | `/api/admin/cpanel-migrations/{id}/cancel` | Stops a job and releases the node's staging slot. |
| GET | `/api/admin/cpanel-migrations/{id}/credentials` | Hands the generated passwords over exactly once. |
| GET | `/api/admin/cpanel-migrations/{id}/plan` | Returns the parsed migration plan for the operator's review. |
| GET | `/api/admin/db-cluster-migrations` | Returns the migration history, most recent first. |
| GET | `/api/admin/db-cluster-migrations/{id}` | Returns one migration with its per-database progress. |
| GET | `/api/admin/db-clusters` | - |
| POST | `/api/admin/db-clusters` | - |
| GET | `/api/admin/db-clusters/{id}` | - |
| POST | `/api/admin/db-clusters/{id}/bootstrap` | Triggers agent-driven cluster bootstrap. |
| POST | `/api/admin/db-clusters/{id}/members` | - |
| GET | `/api/admin/dns/caa` | Returns the extra CAA issuers published next to the built-in ones. |
| PUT | `/api/admin/dns/caa` | Replaces the extra issuer list and republishes the CAA records of every domain in the background. |
| GET | `/api/admin/dns/dnssec` | Returns Knot's DNSSEC signing state and DS/key material for one agent-hosted zone. |
| PUT | `/api/admin/dns/dnssec` | Enables or disables automatic DNSSEC signing for one zone. |
| POST | `/api/admin/dns/dnssec/ksk-submitted` | Tells Knot that the parent DS has been published for a pending KSK rollover. |
| POST | `/api/admin/dns/dnssec/rollover` | Starts a Knot-managed KSK or ZSK rollover. |
| GET | `/api/admin/dns/health` | Returns the persisted DNS cluster health of every DNS-enabled node. |
| GET | `/api/admin/dns/nameservers` | Returns the fleet nameserver list with per-entry warnings. |
| PUT | `/api/admin/dns/nameservers` | Replaces the list. |
| GET | `/api/admin/dns/nameservers/apply` | Returns the latest job with its counts and up to service.NSApplyPendingListLimit zones its last check found wrong. |
| POST | `/api/admin/dns/nameservers/apply` | Starts the job that rewrites every zone's apex NS to the committed fleet nameservers and then checks what each node serves. |
| POST | `/api/admin/dns/nameservers/apply/cancel` | Stops the unfinished job. |
| GET | `/api/admin/dns/nameservers/stage` | Returns the latest fleet nameserver stage with its phase, blocking reason and zone progress. |
| POST | `/api/admin/dns/nameservers/stage` | Acts on the stage; {"action":"cancel"} withdraws an unpublished stage. |
| POST | `/api/admin/dns/promote` | Promotes one agent-reported secondary zone to primary. |
| GET | `/api/admin/domains` | - |
| GET | `/api/admin/domains/{domainID}/dns` | Returns the DNS zone for a domain (admin view). |
| POST | `/api/admin/domains/{domainID}/dns/enable` | Turns DNS on for one static site: the panel creates the site's zone, with the addresses of its names and of the fleet nameservers inside it, and sends it to the node. |
| GET | `/api/admin/domains/{domainID}/dns/records` | Returns all DNS records for a domain (admin view). |
| POST | `/api/admin/domains/{domainID}/ownership/verify` | Marks a domain as owned by its account on the owner's word, the only way to verify a name the automatic checks refuse, such as one under the panel's or the fleet's own names. |
| GET | `/api/admin/emails` | - |
| GET | `/api/admin/fleet/alert-channels` | Handles GET /api/admin/fleet/alert-channels. |
| POST | `/api/admin/fleet/alert-channels` | Handles POST /api/admin/fleet/alert-channels. |
| PATCH | `/api/admin/fleet/alert-channels/{id}` | Handles PATCH /api/admin/fleet/alert-channels/{id}. |
| DELETE | `/api/admin/fleet/alert-channels/{id}` | Handles DELETE /api/admin/fleet/alert-channels/{id}. |
| POST | `/api/admin/fleet/alert-channels/{id}/test` | Handles POST /api/admin/fleet/alert-channels/{id}/test. |
| GET | `/api/admin/fleet/alerts` | Handles GET /api/admin/fleet/alerts. |
| GET | `/api/admin/fleet/alerts/{id}/deliveries` | Handles GET /api/admin/fleet/alerts/{id}/deliveries -- used by the per-alert detail panel in the UI. |
| POST | `/api/admin/fleet/alerts/{id}/silence` | Handles POST /api/admin/fleet/alerts/{id}/silence. |
| GET | `/api/admin/fleet/events` | Returns a filtered slice of node_events for the admin event-drill-down UI. |
| GET | `/api/admin/fleet/health` | Lists every node with its latest heartbeat snapshot. |
| GET | `/api/admin/fleet/metrics` | Returns the latest sample per node for one metric type. |
| GET | `/api/admin/fleet/orphans` | Returns every orphan_detected / resource_missing event across the fleet, newest first. |
| POST | `/api/admin/fleet/orphans/adopt` | Creates the missing panel-side row for an agent-side resource. |
| POST | `/api/admin/fleet/orphans/delete` | Pushes a targeted ApplyChange DELETE against the owning agent for an agent-side resource the panel never authorised. |
| POST | `/api/admin/impersonate/{id}` | Begins an owner -&gt; tenant impersonation. |
| POST | `/api/admin/mail/queue/action` | Proxies a single-message Postfix queue action to the owning node. |
| POST | `/api/admin/mail/queue/learn` | Sends one queued message to rspamd learn_spam / learn_ham on the node that owns the sampled queue entry. |
| GET | `/api/admin/nodes` | - |
| POST | `/api/admin/nodes` | - |
| GET | `/api/admin/nodes/installer` | - |
| GET | `/api/admin/nodes/{id}` | - |
| PUT | `/api/admin/nodes/{id}` | - |
| DELETE | `/api/admin/nodes/{id}` | - |
| GET | `/api/admin/nodes/{id}/backup-config` | Returns the panel-stored backup config for a node. |
| PUT | `/api/admin/nodes/{id}/backup-config` | Upserts the per-node backup config and pushes the new effective settings to the agent before returning success. |
| POST | `/api/admin/nodes/{id}/backup-config/init` | Proxies to the agent's InitRepo RPC. |
| POST | `/api/admin/nodes/{id}/bootstrap` | Walks the Initiate to sign to Finalize handshake against the agent using an operator-supplied plaintext token. |
| POST | `/api/admin/nodes/{id}/bootstrap/token` | Mints a fresh bootstrap token for the target node and returns it along with the CA fingerprint and a ready-to- paste agent-config snippet. |
| GET | `/api/admin/nodes/{id}/csm/blocks` | Handles GET /api/admin/nodes/{id}/csm/blocks. |
| GET | `/api/admin/nodes/{id}/csm/blocks/check` | Handles GET /api/admin/nodes/{id}/csm/blocks/check?ip=. |
| POST | `/api/admin/nodes/{id}/csm/unban` | Handles POST /api/admin/nodes/{id}/csm/unban. |
| GET | `/api/admin/nodes/{id}/dns-cluster` | Returns the node's reported DNS identity and whether it meets the cluster prerequisites, with every reason it does not. |
| POST | `/api/admin/nodes/{id}/dns-cluster/approve-pin` | Makes the node's pending transfer identity the one its peers trust. |
| GET | `/api/admin/nodes/{id}/install-command` | Returns the in-memory install command for a node mid-provision. |
| POST | `/api/admin/nodes/{id}/install-command` | Mints a fresh bootstrap token for the node and returns the curl one-liner an operator pastes on the new VM. |
| GET | `/api/admin/nodes/{id}/ip-addresses` | Handles GET /api/admin/nodes/{id}/ip-addresses: the node's dedicated address pool, each address with whether the node carries it, its reverse DNS and its blocklist status. |
| POST | `/api/admin/nodes/{id}/ip-addresses` | Handles POST /api/admin/nodes/{id}/ip-addresses. |
| PUT | `/api/admin/nodes/{id}/ip-addresses/{ipID}` | Handles PUT /api/admin/nodes/{id}/ip-addresses/{ipID}: the reverse DNS name, which mail sent from the address announces. |
| DELETE | `/api/admin/nodes/{id}/ip-addresses/{ipID}` | Handles DELETE /api/admin/nodes/{id}/ip-addresses/{ipID}. |
| POST | `/api/admin/nodes/{id}/ip-addresses/{ipID}/ptr` | Handles POST /api/admin/nodes/{id}/ip-addresses/{ipID}/ptr: the node's provider sets the address's reverse DNS to its name. |
| PATCH | `/api/admin/nodes/{id}/labels` | Replaces the node's label set. |
| GET | `/api/admin/nodes/{id}/preflight` | Executes the readiness probes for a single node. |
| POST | `/api/admin/nodes/{id}/provision/retry` | Re-mints the bootstrap token and re-runs the state machine for a node stuck in `error`, where a panel restart mid-provision also leaves it. |
| POST | `/api/admin/nodes/{id}/ptr` | Maps an existing node's hostname to its IP at the provider's rDNS service. |
| POST | `/api/admin/nodes/{id}/push` | Manually triggers a config push to the node's agent. |
| POST | `/api/admin/nodes/{id}/services` | - |
| PUT | `/api/admin/nodes/{id}/services/{serviceID}` | - |
| DELETE | `/api/admin/nodes/{id}/services/{serviceID}` | - |
| GET | `/api/admin/operational-reports` | - |
| GET | `/api/admin/plans` | Returns a paginated list of plans. |
| POST | `/api/admin/plans` | Creates a new resource plan. |
| GET | `/api/admin/plans/{id}` | Returns a single plan by ID. |
| PUT | `/api/admin/plans/{id}` | Updates an existing plan. |
| DELETE | `/api/admin/plans/{id}` | Removes a plan. |
| GET | `/api/admin/providers` | Returns every configured provider, ordered by type then name. |
| POST | `/api/admin/providers` | Stores a new provider after validating the credentials work. |
| DELETE | `/api/admin/providers/{id}` | Removes a provider definition. |
| GET | `/api/admin/providers/{id}/images` | / ListProviderSizes / ListProviderRegions proxy the matching adapter calls so the SPA's "Add Node" wizard can show real options instead of free-text input. |
| POST | `/api/admin/providers/{id}/nodes` | Kicks off auto-provisioning. |
| GET | `/api/admin/providers/{id}/regions` | - |
| GET | `/api/admin/providers/{id}/sizes` | - |
| GET | `/api/admin/resellers` | Returns a paginated list of resellers. |
| POST | `/api/admin/resellers` | Creates a new reseller user. |
| GET | `/api/admin/resellers/{id}` | Returns a single reseller by ID. |
| PUT | `/api/admin/resellers/{id}` | Updates a reseller's details. |
| DELETE | `/api/admin/resellers/{id}` | Soft-deletes a reseller (sets status to deleted). |
| GET | `/api/admin/resellers/{id}/whitelabel` | Returns whitelabel settings for a reseller. |
| PUT | `/api/admin/resellers/{id}/whitelabel` | Updates whitelabel settings for a reseller. |
| GET | `/api/admin/runtimes` | Returns the operator catalog merged with the agent's built-in runtimes (php/node/python/static) as read-only entries, so the admin sees the same stacks tenants can already pick. |
| POST | `/api/admin/runtimes` | Inserts a new (name, version) row. |
| GET | `/api/admin/runtimes/labels` | Returns the distinct set of labels across every node -- used by the admin SPA's runtime-scope multi-select. |
| POST | `/api/admin/runtimes/push` | - |
| PUT | `/api/admin/runtimes/{id}` | Overwrites everything except the (name, version) identity. |
| DELETE | `/api/admin/runtimes/{id}` | Refuses to drop a runtime that's currently pinned by an active account (`accounts.runtime_name + runtime_version`). |
| POST | `/api/admin/runtimes/{id}/migrate` | Moves tenants pinned to one runtime tuple onto another valid runtime. |
| GET | `/api/admin/security/attackers` | Handles GET /api/admin/security/attackers: findings grouped by attacker across the fleet since a cutoff (default 24h ago). |
| GET | `/api/admin/security/findings` | Handles GET /api/admin/security/findings. |
| GET | `/api/admin/security/verdicts` | Handles GET /api/admin/security/verdicts. |
| GET | `/api/admin/service-clients` | Lists clients and the metadata of their credentials. |
| POST | `/api/admin/service-clients` | Binds a billing integration to a reseller or to the authenticated owner. |
| PATCH | `/api/admin/service-clients/{clientID}` | Pauses or resumes calls and changes hourly removal limits. |
| DELETE | `/api/admin/service-clients/{clientID}` | Removes a client with no account history. |
| POST | `/api/admin/service-clients/{clientID}/credentials` | Returns the plaintext once, limited to specific source networks. |
| DELETE | `/api/admin/service-clients/{clientID}/credentials/{credentialID}` | Disables future calls and can also cancel access issued since the incident. |
| GET | `/api/admin/settings` | Returns all settings matching a prefix (admin only). |
| PUT | `/api/admin/settings` | Upserts settings from a JSON object of key/value pairs (admin only). |
| GET | `/api/admin/stats` | Returns global usage statistics. |
| POST | `/api/admin/tenants/{id}/backups/restore` | Submits a granular restore job. |
| GET | `/api/admin/tenants/{id}/backups/snapshots` | Returns the agent's restic snapshot inventory for the tenant. |
| GET | `/api/admin/tenants/{id}/backups/snapshots/{snapshot_id}` | Returns the in-snapshot directory listing at the given path. |
| GET | `/api/admin/updates` | Returns the current pin, the cached available versions per channel, and per-node running versions. |
| GET | `/api/admin/users` | Returns all users for filtering/selection purposes. |
| GET | `/api/admin/webhook-events` | - |
| GET | `/api/admin/webhooks` | - |
| POST | `/api/admin/webhooks` | - |
| PUT | `/api/admin/webhooks/{webhookID}` | - |
| DELETE | `/api/admin/webhooks/{webhookID}` | - |
| GET | `/api/admin/webhooks/{webhookID}/deliveries` | - |

## Reseller

Caller: Owner or reseller. Authentication: Session JWT.

| Method | Path | Summary |
|---|---|---|
| GET | `/api/reseller/accounts` | Returns accounts managed by the authenticated reseller. |
| POST | `/api/reseller/accounts` | Creates a new hosting account under this reseller. |
| GET | `/api/reseller/accounts/{id}` | Returns a single account by ID (scoped to reseller). |
| PUT | `/api/reseller/accounts/{id}` | Updates an account's settings, plan, status and limit overrides. |
| POST | `/api/reseller/accounts/{id}/activate` | Re-activates a suspended account. |
| GET | `/api/reseller/accounts/{id}/apps` | Returns the app registry for an account. |
| PUT | `/api/reseller/accounts/{id}/apps/{app}` | Enables or disables an app for an account. |
| GET | `/api/reseller/accounts/{id}/connections` | Returns all app connections for an account. |
| PUT | `/api/reseller/accounts/{id}/connections/{app}` | Creates or updates an app connection for an account. |
| DELETE | `/api/reseller/accounts/{id}/connections/{app}` | Removes an app connection for an account. |
| POST | `/api/reseller/accounts/{id}/impersonate` | Begins a reseller -&gt; tenant impersonation. |
| PUT | `/api/reseller/accounts/{id}/plan` | Assigns a plan to an account. |
| POST | `/api/reseller/accounts/{id}/suspend` | Suspends an account and its user. |
| GET | `/api/reseller/audit-logs` | Returns audit logs scoped to the reseller and their child users. |
| GET | `/api/reseller/cpanel-migrations` | Returns the caller's jobs. |
| POST | `/api/reseller/cpanel-migrations` | Records a new import job. |
| POST | `/api/reseller/cpanel-migrations/probe` | Reports what a source would offer, before a job exists. |
| GET | `/api/reseller/cpanel-migrations/{id}` | Returns one job. |
| DELETE | `/api/reseller/cpanel-migrations/{id}` | Discards a finished job and whatever it still holds on the node. |
| POST | `/api/reseller/cpanel-migrations/{id}/apply` | Records the operator's review so the job can carry on. |
| GET | `/api/reseller/cpanel-migrations/{id}/archive` | Reports how much of the archive the node already holds, which is where an interrupted upload continues from. |
| POST | `/api/reseller/cpanel-migrations/{id}/archive` | Accepts one slice of an operator-supplied archive and forwards it to the destination node. |
| POST | `/api/reseller/cpanel-migrations/{id}/cancel` | Stops a job and releases the node's staging slot. |
| GET | `/api/reseller/cpanel-migrations/{id}/credentials` | Hands the generated passwords over exactly once. |
| GET | `/api/reseller/cpanel-migrations/{id}/plan` | Returns the parsed migration plan for the operator's review. |
| GET | `/api/reseller/domains` | - |
| GET | `/api/reseller/emails` | - |
| GET | `/api/reseller/plans` | - |
| POST | `/api/reseller/plans` | - |
| GET | `/api/reseller/plans/{id}` | - |
| PUT | `/api/reseller/plans/{id}` | - |
| DELETE | `/api/reseller/plans/{id}` | - |

## Account

Caller: Account user. Authentication: Session JWT, or an API token with one of the listed scopes.

| Method | Path | Token scopes | Summary |
|---|---|---|---|
| POST | `/api/account/agent-databases/columns` | `*`, `db:read`, `db:write` | - |
| POST | `/api/account/agent-databases/execute` | `*`, `db:write` | - |
| GET | `/api/account/agent-databases/list` | `*`, `db:read`, `db:write` | GET /agent-databases/list Returns the databases the calling tenant owns + can browse. |
| POST | `/api/account/agent-databases/slow-queries` | `*`, `db:read`, `db:write` | - |
| POST | `/api/account/agent-databases/table-data` | `*`, `db:read`, `db:write` | - |
| POST | `/api/account/agent-databases/tables` | `*`, `db:read`, `db:write` | - |
| POST | `/api/account/agent-files/archive` | `*`, `files:write` | - |
| POST | `/api/account/agent-files/chmod` | `*`, `files:write` | - |
| POST | `/api/account/agent-files/copy` | `*`, `files:write` | POST /agent-files/copy |
| POST | `/api/account/agent-files/delete` | `*`, `files:write` | - |
| GET | `/api/account/agent-files/directory-usage` | `*`, `files:read`, `files:write` | GET /agent-files/directory-usage?path=&lt;path&gt; Proxies to the agent's FileService.DirectoryUsage for a one-level, largest-first disk breakdown of a directory the tenant can drill into. |
| POST | `/api/account/agent-files/extract` | `*`, `files:write` | - |
| GET | `/api/account/agent-files/list` | `*`, `files:read`, `files:write` | GET /agent-files/list?path=&lt;path&gt; |
| POST | `/api/account/agent-files/mkdir` | `*`, `files:write` | - |
| POST | `/api/account/agent-files/move` | `*`, `files:write` | - |
| GET | `/api/account/agent-files/read` | `*`, `files:read`, `files:write` | GET /agent-files/read?path=&lt;path&gt; Streams the file body back to the client. |
| POST | `/api/account/agent-files/search` | `*`, `files:read`, `files:write` | - |
| GET | `/api/account/agent-files/stat` | `*`, `files:read`, `files:write` | GET /agent-files/stat?path=&lt;path&gt; |
| POST | `/api/account/agent-files/write` | `*`, `files:write` | POST /agent-files/write?path=&lt;path&gt; Body is the raw file bytes. |
| GET | `/api/account/api-tokens` | session only | Returns all API tokens for the authenticated user. |
| POST | `/api/account/api-tokens` | session only | Generates a new API token. |
| DELETE | `/api/account/api-tokens/{tokenID}` | session only | Removes an API token by ID. |
| POST | `/api/account/api-tokens/{tokenID}/rotate` | session only | Replaces the token_hash for an existing token while preserving id, name, scopes, allowed_ips, and expires_at. |
| GET | `/api/account/apps` | `*`, `account:read` | Returns the apps enabled for this account. |
| GET | `/api/account/apps/{app}/session` | session only | Generates a bootstrap token for launching an app. |
| GET | `/api/account/backups` | `*`, `account:read` | - |
| GET | `/api/account/backups/{id}/download` | `*` | Streams a successful snapshot back to the tenant as a tar archive. |
| POST | `/api/account/backups/{id}/restore` | `*` | Starts a full restore of the tenant's own snapshot and answers 202 once it is recorded. |
| GET | `/api/account/cron-jobs` | `*`, `account:read` | - |
| POST | `/api/account/cron-jobs` | `*` | - |
| PUT | `/api/account/cron-jobs/{jobID}` | `*` | - |
| DELETE | `/api/account/cron-jobs/{jobID}` | `*` | - |
| GET | `/api/account/database-users` | `*`, `db:read`, `db:write` | - |
| POST | `/api/account/database-users` | `*`, `db:write` | - |
| DELETE | `/api/account/database-users/{userID}` | `*`, `db:write` | - |
| PUT | `/api/account/database-users/{userID}/grants` | `*`, `db:write` | - |
| PATCH | `/api/account/database-users/{userID}/password` | `*`, `db:write` | - |
| GET | `/api/account/databases` | `*`, `db:read`, `db:write` | Returns every database owned by the calling account, sorted by name. |
| POST | `/api/account/databases` | `*`, `db:write` | Provisions a new database + user. |
| GET | `/api/account/databases/naming` | `*`, `db:read`, `db:write` | Tells the client which prefix new database and database-user names must start with, so the form can show it instead of deriving it from the username itself. |
| DELETE | `/api/account/databases/{databaseID}` | `*`, `db:write` | Drops the database + user on the agent and removes the panel row. |
| GET | `/api/account/databases/{databaseID}/export` | `*`, `db:read`, `db:write` | - |
| POST | `/api/account/databases/{databaseID}/import` | `*`, `db:write` | - |
| PATCH | `/api/account/databases/{databaseID}/password` | `*`, `db:write` | Sends a new transient database password to the owning agent. |
| DELETE | `/api/account/directory-index-rules/{ruleID}` | `*` | Removes one rule by id, scoped to the caller. |
| GET | `/api/account/dns/nameservers` | `*`, `dns:read`, `dns:write`, `dns:domain:<id>` | Returns the fleet nameserver names to set at the registrar and the delegation status of each of the account's domains. |
| GET | `/api/account/dns/zones` | `*`, `dns:read`, `dns:write`, `dns:domain:<id>` | Returns all DNS zones for the account's domains. |
| GET | `/api/account/domains` | `*`, `account:read` | Returns domains for the authenticated account. |
| POST | `/api/account/domains` | `*` | Adds a domain to the account. |
| GET | `/api/account/domains/{domainID}` | `*`, `account:read` | Returns a single domain with its subdomains, mailboxes, forwarders and redirects, whether its node serves DNS (dns_supported) and whether it has a DNS zone (has_dns_zone). |
| DELETE | `/api/account/domains/{domainID}` | `*` | Deletes a domain and cascades to all attached resources: its forwarders, mailboxes and subdomains, and, when no other live site of the account serves its document root, the document_root files on the agent and the databases linked via domain_id. |
| GET | `/api/account/domains/{domainID}/analytics` | `*`, `account:read` | Returns parsed visitor analytics for a domain by asking the tenant's node agent to aggregate its access log. |
| GET | `/api/account/domains/{domainID}/apps` | `*`, `account:read` | Returns the apps installed on a domain owned by the authenticated account. |
| GET | `/api/account/domains/{domainID}/apps/installs/{installID}` | `*`, `account:read` | Polls the agent for the current state of an async install and finalizes the panel row (ready+url+cron, or failed+db-rollback) on first terminal state. |
| DELETE | `/api/account/domains/{domainID}/apps/installs/{installID}` | `*` | Is the generic app uninstall endpoint. |
| POST | `/api/account/domains/{domainID}/apps/{slug}/install` | `*` | Is the generic one-click app installer. |
| PATCH | `/api/account/domains/{domainID}/caa` | `*` | Turns the panel's CAA records on or off for a domain and pushes the zone when its records change. |
| GET | `/api/account/domains/{domainID}/delegation` | `*`, `dns:read`, `dns:write`, `dns:domain:{domainID}` | Returns one domain's last delegation check. |
| POST | `/api/account/domains/{domainID}/delegation/check` | `*`, `dns:write`, `dns:domain:{domainID}` | Checks one domain now. |
| GET | `/api/account/domains/{domainID}/deliverability` | `*`, `dns:read`, `dns:write`, `dns:domain:{domainID}` | Checks whether the domain's published mail DNS records (MX, SPF, DKIM, DMARC, MTA-STS) are actually resolvable in public DNS and match what the panel wrote into the zone. |
| GET | `/api/account/domains/{domainID}/directory-index` | `*`, `account:read` | Returns the domain's whole-site autoindex mode. |
| PUT | `/api/account/domains/{domainID}/directory-index` | `*` | Sets the whole-site autoindex mode. |
| GET | `/api/account/domains/{domainID}/directory-index-rules` | `*`, `account:read` | Returns the domain's per-directory listing overrides ordered by path. |
| POST | `/api/account/domains/{domainID}/directory-index-rules` | `*` | Adds a per-directory listing override. |
| GET | `/api/account/domains/{domainID}/dns` | `*`, `dns:read`, `dns:write`, `dns:domain:{domainID}` | Returns the zone of a domain. |
| GET | `/api/account/domains/{domainID}/dns/` | `*`, `dns:read`, `dns:write`, `dns:domain:{domainID}` | Returns the zone of a domain. |
| GET | `/api/account/domains/{domainID}/dns/export` | `*`, `dns:read`, `dns:write`, `dns:domain:{domainID}` | Exports all records in BIND zone file format. |
| POST | `/api/account/domains/{domainID}/dns/import` | `*`, `dns:write`, `dns:domain:{domainID}` | Imports records from BIND zone file format. |
| POST | `/api/account/domains/{domainID}/dns/import/preview` | `*`, `dns:write`, `dns:domain:{domainID}` | Tells what an import would add, delete and skip, and changes nothing. |
| GET | `/api/account/domains/{domainID}/dns/records` | `*`, `dns:read`, `dns:write`, `dns:domain:{domainID}` | Returns all records in a domain's zone. |
| POST | `/api/account/domains/{domainID}/dns/records` | `*`, `dns:write`, `dns:domain:{domainID}` | Adds a new record to a domain's zone. |
| PUT | `/api/account/domains/{domainID}/dns/records/{recordID}` | `*`, `dns:write`, `dns:domain:{domainID}` | Modifies an existing record. |
| DELETE | `/api/account/domains/{domainID}/dns/records/{recordID}` | `*`, `dns:write`, `dns:domain:{domainID}` | Removes a record from a domain's zone. |
| PATCH | `/api/account/domains/{domainID}/document-root` | `*` | - |
| GET | `/api/account/domains/{domainID}/email-accounts` | `*`, `account:read` | Returns the mailboxes of a domain owned by the caller. |
| POST | `/api/account/domains/{domainID}/email-accounts` | `*` | Adds a mailbox under a domain owned by the caller. |
| GET | `/api/account/domains/{domainID}/email-forwarders` | `*`, `account:read` | - |
| POST | `/api/account/domains/{domainID}/email-forwarders` | `*` | - |
| GET | `/api/account/domains/{domainID}/error-pages` | `*`, `account:read` | Returns the custom error pages for a domain. |
| PUT | `/api/account/domains/{domainID}/error-pages/{code}` | `*` | Upserts the custom HTML for one status code. |
| DELETE | `/api/account/domains/{domainID}/error-pages/{code}` | `*` | Removes the override for one status code. |
| GET | `/api/account/domains/{domainID}/hotlink-protection` | `*`, `account:read` | Returns the domain's hotlink protection, or a disabled default when none is configured. |
| PUT | `/api/account/domains/{domainID}/hotlink-protection` | `*` | Upserts the domain's hotlink protection. |
| DELETE | `/api/account/domains/{domainID}/hotlink-protection` | `*` | Clears the domain's hotlink protection. |
| GET | `/api/account/domains/{domainID}/install/wordpress` | `*`, `account:read` | Reports every WordPress install present on the domain. |
| POST | `/api/account/domains/{domainID}/install/wordpress` | `*` | Provisions a database for the domain and drives the agent's AppInstallerService to lay down a fresh WordPress install. |
| DELETE | `/api/account/domains/{domainID}/install/wordpress` | `*` | Removes the WordPress recorded for the (domain, install_path) pair the caller names: its files on the node, then its database. |
| POST | `/api/account/domains/{domainID}/install/wordpress/update` | `*` | - |
| GET | `/api/account/domains/{domainID}/ip-rules` | `*`, `account:read` | Returns the domain's IP allow/deny rules in order. |
| POST | `/api/account/domains/{domainID}/ip-rules` | `*` | Adds an allow/deny rule to a domain. |
| GET | `/api/account/domains/{domainID}/logs/access/download` | `*`, `account:read` | - |
| GET | `/api/account/domains/{domainID}/logs/errors` | `*`, `account:read` | - |
| GET | `/api/account/domains/{domainID}/mail-client-settings` | `*`, `account:read` | Returns the IMAP and SMTP settings for a domain of the caller: the same values autoconfig and autodiscover serve. |
| PATCH | `/api/account/domains/{domainID}/mail-routing` | `*` | - |
| PATCH | `/api/account/domains/{domainID}/mta-sts` | `*` | Sets a domain's MTA-STS policy mode (none\|testing\|enforce). |
| GET | `/api/account/domains/{domainID}/ownership` | `*`, `dns:read`, `dns:write`, `dns:domain:{domainID}` | Returns whether the account's ownership of a domain is verified and the TXT record that verifies it. |
| POST | `/api/account/domains/{domainID}/ownership/check` | `*`, `dns:write`, `dns:domain:{domainID}` | Checks a domain's delegation and TXT record now. |
| GET | `/api/account/domains/{domainID}/php-version` | `*`, `account:read` | Returns the domain's PHP version override plus the context the SPA needs to render the selector (account default and catalog choices). |
| PUT | `/api/account/domains/{domainID}/php-version` | `*` | Sets or clears the domain's PHP version override (MultiPHP). |
| GET | `/api/account/domains/{domainID}/protected-directories` | `*`, `account:read` | Returns the domain's protected folders. |
| POST | `/api/account/domains/{domainID}/protected-directories` | `*` | - |
| GET | `/api/account/domains/{domainID}/redirects` | `*`, `account:read` | - |
| POST | `/api/account/domains/{domainID}/redirects` | `*` | - |
| GET | `/api/account/domains/{domainID}/site-rules` | `*`, `account:read` | Returns the domain's headers, denied paths and front controllers, and its asset caching and preferred name settings. |
| POST | `/api/account/domains/{domainID}/site-rules` | `*` | Adds a header, a denied path or a front controller. |
| PUT | `/api/account/domains/{domainID}/site-settings` | `*` | Turns asset caching on or off and sets the preferred name: "www", "apex" or "" to serve the domain's name only. |
| PATCH | `/api/account/domains/{domainID}/ssl` | `*` | Flips a domain's HTTPS state after creation. |
| PUT | `/api/account/domains/{domainID}/ssl/custom` | `*` | Pins a tenant cert/key to the domain (validates PEM, hostname coverage, key/cert match, not-before/after). |
| DELETE | `/api/account/domains/{domainID}/ssl/custom` | `*` | Reverts to ACME and drops the stored cert/key. |
| GET | `/api/account/domains/{domainID}/static-site` | `*`, `sites:read`, `sites:deploy`, `account:read`, `sites:domain:{domainID}` | Reports static hosting on a domain: whether the node can serve it, whether it is on, and what the node serves. |
| PUT | `/api/account/domains/{domainID}/static-site` | `*` | Turns static hosting on for a domain, or sets the client-side routing of a site that has it on. |
| DELETE | `/api/account/domains/{domainID}/static-site` | `*` | Turns static hosting off for a domain and gives it back the document root it had before its first deploy. |
| PUT | `/api/account/domains/{domainID}/static-site/canonical` | `*` | - |
| POST | `/api/account/domains/{domainID}/static-site/deploys` | `*`, `sites:deploy`, `sites:domain:{domainID}` | Opens a deploy of a domain that has static hosting on and answers its one-time ticket. |
| GET | `/api/account/domains/{domainID}/static-site/deploys/{id}` | `*`, `sites:read`, `sites:deploy`, `account:read`, `sites:domain:{domainID}` | Reports a deploy of the domain: the same state its ticket reads. |
| POST | `/api/account/domains/{domainID}/static-site/inventory` | `*`, `sites:deploy`, `sites:domain:{domainID}` | Lets a deploy-capable token compare a local build with the current site. |
| GET | `/api/account/domains/{domainID}/static-site/names` | `*`, `sites:read`, `sites:deploy`, `account:read`, `sites:domain:{domainID}` | Includes the node addresses for external DNS. |
| PUT | `/api/account/domains/{domainID}/static-site/names/{name}` | `*` | - |
| DELETE | `/api/account/domains/{domainID}/static-site/names/{name}` | `*` | - |
| GET | `/api/account/domains/{domainID}/static-site/releases` | `*`, `sites:read`, `sites:deploy`, `account:read`, `sites:domain:{domainID}` | Lists the versions of a static site that are on the node, newest first. |
| DELETE | `/api/account/domains/{domainID}/static-site/releases/{id}` | `*` | Deletes a version that is not live from the node. |
| POST | `/api/account/domains/{domainID}/static-site/releases/{id}/activate` | `*`, `sites:deploy`, `sites:domain:{domainID}` | Makes a version that is on the node the live one. |
| GET | `/api/account/domains/{domainID}/subdomains` | `*`, `account:read` | Returns subdomains for a domain owned by the caller. |
| POST | `/api/account/domains/{domainID}/subdomains` | `*` | Adds a subdomain under a domain owned by the caller. |
| GET | `/api/account/domains/{domainID}/waf` | `*`, `account:read` | Returns the domain's WAF mode. |
| PUT | `/api/account/domains/{domainID}/waf` | `*` | Sets the domain's WAF mode (off / on / detect). |
| GET | `/api/account/email-accounts` | `*`, `account:read` | Returns the caller's mailboxes on all of its live domains. |
| GET | `/api/account/email-accounts/{emailID}` | `*`, `account:read` | Returns one live mailbox of the caller on a live domain. |
| DELETE | `/api/account/email-accounts/{emailID}` | `*` | - |
| PATCH | `/api/account/email-accounts/{emailID}/autoresponder` | `*` | - |
| POST | `/api/account/email-accounts/{emailID}/cleanup` | `*` | - |
| GET | `/api/account/email-accounts/{emailID}/export` | `*` | - |
| PUT | `/api/account/email-accounts/{emailID}/filters` | `*` | - |
| POST | `/api/account/email-accounts/{emailID}/import` | `*` | - |
| PATCH | `/api/account/email-accounts/{emailID}/password` | `*` | - |
| PATCH | `/api/account/email-accounts/{emailID}/quota` | `*` | Changes a mailbox's quota. |
| PATCH | `/api/account/email-accounts/{emailID}/suspension` | `*` | Replaces a mailbox's suspension flags: its login, its incoming mail and its outgoing mail, each withdrawn on its own. |
| GET | `/api/account/email-accounts/{emailID}/usage` | `*`, `account:read` | - |
| GET | `/api/account/email-forwarders` | `*`, `account:read` | Returns the caller's forwarders on all of its live domains. |
| PATCH | `/api/account/email-forwarders/{forwarderID}` | `*` | Changes a forwarder's source or destination on its own domain. |
| DELETE | `/api/account/email-forwarders/{forwarderID}` | `*` | - |
| GET | `/api/account/git/repositories` | `*`, `account:read` | Returns the account's stored repositories. |
| POST | `/api/account/git/repositories` | `*` | Clones or initialises a repo on the tenant's node, then persists the metadata. |
| DELETE | `/api/account/git/repositories/{repoID}` | `*` | Removes the repo on the node and the stored row. |
| POST | `/api/account/git/repositories/{repoID}/deploy` | `*` | Checks out the working tree into the deploy path. |
| POST | `/api/account/git/repositories/{repoID}/pull` | `*` | Fast-forwards a repo on the tenant's node. |
| GET | `/api/account/installable-apps` | `*`, `account:read` | Returns the enabled app catalog entries in their tenant-safe projection (setup/fetch/env fields omitted). |
| DELETE | `/api/account/ip-rules/{ruleID}` | `*` | Removes one IP rule by id, scoped to the caller. |
| GET | `/api/account/mail/spam-policy` | `*`, `account:read` | - |
| PUT | `/api/account/mail/spam-policy` | `*` | - |
| GET | `/api/account/onboarding` | `*`, `account:read` | - |
| POST | `/api/account/onboarding/complete` | `*` | - |
| POST | `/api/account/onboarding/resume` | `*` | - |
| POST | `/api/account/onboarding/skip` | `*` | - |
| GET | `/api/account/preferences/{app}` | `*`, `account:read` | Returns preferences for an app. |
| PUT | `/api/account/preferences/{app}` | `*` | Sets preferences for an app. |
| GET | `/api/account/profile` | `*`, `account:read` | Returns the authenticated user's profile. |
| PUT | `/api/account/profile` | session only | Updates the authenticated user's profile. |
| PUT | `/api/account/protected-directories/{protectedID}` | `*` | - |
| DELETE | `/api/account/protected-directories/{protectedID}` | `*` | - |
| DELETE | `/api/account/redirects/{redirectID}` | `*` | - |
| GET | `/api/account/runtime` | `*`, `account:read` | Returns the account's current runtime + the panel's supported (name, version) choices. |
| PUT | `/api/account/runtime` | `*` | Sets the tenant's runtime + version. |
| GET | `/api/account/runtime/ini-overrides` | `*`, `account:read` | Returns current overrides + allowed-directive map. |
| PUT | `/api/account/runtime/ini-overrides` | `*` | Replaces the map. |
| GET | `/api/account/sessions` | session only | - |
| DELETE | `/api/account/sessions/{id}` | session only | - |
| DELETE | `/api/account/site-rules/{ruleID}` | `*` | Removes one rule by id, scoped to the caller. |
| GET | `/api/account/static-revisions` | `*` | Reports whether the account keeps earlier versions of its static sites, and what they take. |
| PUT | `/api/account/static-revisions` | `*` | Stores whether the account keeps earlier versions of its static sites. |
| DELETE | `/api/account/subdomains/{subdomainID}` | `*` | Deletes a subdomain owned by the caller. |
| POST | `/api/account/subdomains/{subdomainID}/apps/{slug}/install` | `*` | Is the generic one-click installer scoped to a subdomain. |
| GET | `/api/account/usage` | `*`, `account:read` | Returns the account's resource usage vs plan limits. |
| GET | `/api/account/webhook-events` | `*`, `account:read` | - |
| GET | `/api/account/webhooks` | `*`, `account:read` | - |
| POST | `/api/account/webhooks` | `*` | - |
| PUT | `/api/account/webhooks/{webhookID}` | `*` | - |
| DELETE | `/api/account/webhooks/{webhookID}` | `*` | - |
| GET | `/api/account/webhooks/{webhookID}/deliveries` | `*`, `account:read` | - |

## Billing

Caller: Service client. Authentication: Service credential (phsv_) from an allowed address.

| Method | Path | Summary |
|---|---|---|
| GET | `/api/service/v1/accounts/{ref}` | Reads one billing reference, including any outstanding operation. |
| PUT | `/api/service/v1/accounts/{ref}` | Provisions a static account or returns the original one. |
| DELETE | `/api/service/v1/accounts/{ref}` | Queues permanent removal of this service account. |
| POST | `/api/service/v1/accounts/{ref}/activate` | Lifts only the billing hold. |
| PUT | `/api/service/v1/accounts/{ref}/limits` | Replaces the domain, storage and transfer limits. |
| GET | `/api/service/v1/accounts/{ref}/revisions` | Reports whether an account keeps earlier versions of its sites. |
| PUT | `/api/service/v1/accounts/{ref}/revisions` | Stores whether an account keeps earlier versions of its sites. |
| GET | `/api/service/v1/accounts/{ref}/sites` | - |
| GET | `/api/service/v1/accounts/{ref}/sites/{domain}` | - |
| PUT | `/api/service/v1/accounts/{ref}/sites/{domain}` | - |
| DELETE | `/api/service/v1/accounts/{ref}/sites/{domain}` | - |
| GET | `/api/service/v1/accounts/{ref}/sites/{domain}/deploys` | - |
| POST | `/api/service/v1/accounts/{ref}/sites/{domain}/deploys` | - |
| GET | `/api/service/v1/accounts/{ref}/sites/{domain}/deploys/{id}` | - |
| POST | `/api/service/v1/accounts/{ref}/sites/{domain}/inventory` | - |
| PUT | `/api/service/v1/accounts/{ref}/sites/{domain}/names/{name}` | - |
| DELETE | `/api/service/v1/accounts/{ref}/sites/{domain}/names/{name}` | - |
| GET | `/api/service/v1/accounts/{ref}/sites/{domain}/releases` | - |
| DELETE | `/api/service/v1/accounts/{ref}/sites/{domain}/releases/{id}` | - |
| POST | `/api/service/v1/accounts/{ref}/sites/{domain}/releases/{id}/activate` | - |
| GET | `/api/service/v1/accounts/{ref}/sites/{domain}/tokens` | - |
| POST | `/api/service/v1/accounts/{ref}/sites/{domain}/tokens` | - |
| DELETE | `/api/service/v1/accounts/{ref}/sites/{domain}/tokens/{id}` | - |
| POST | `/api/service/v1/accounts/{ref}/suspend` | Places a billing hold on an account. |
| POST | `/api/service/v1/accounts/{ref}/transfer` | Changes the customer's identifier and revokes existing access. |
| POST | `/api/service/v1/capacity` | Checks a prospective purchase without exposing node telemetry. |
| GET | `/api/service/v1/nodes` | Lists current and retired addresses of eligible static nodes. |
| GET | `/api/service/v1/plans` | Lists the static plans granted to this direct billing integration. |

## Static site deploy

Caller: Holder of a deploy ticket. Authentication: Deploy ticket (phsd_) as a bearer token.

| Method | Path | Summary |
|---|---|---|
| GET | `/api/static-deploys/{id}` | Reports a deploy's state. |
| PUT | `/api/static-deploys/{id}/archive` | Takes one slice of the archive, at most 16 MiB, named by its Content-Range, and sends it to the node. |
| POST | `/api/static-deploys/{id}/finish` | Starts the deploy once its archive is uploaded whole. |

## Agent install

Caller: A node being enrolled. Authentication: Bootstrap token in the token query parameter. Bootstrap consumes the token. Downloading the script does not.

| Method | Path | Summary |
|---|---|---|
| GET | `/api/install/agent.sh` | - |

## CSM

Caller: The CSM security monitor on a node. Authentication: HMAC signature of the body in X-CSM-Signature.

| Method | Path | Summary |
|---|---|---|
| POST | `/api/csm/agents/{nodeID}/findings` | - |
| POST | `/api/csm/agents/{nodeID}/verdict` | Answers CSM's verdict callback (CSM's docs/src/verdict-callback-contract.md). |
| POST | `/api/csm/findings` | - |

## Internal

Caller: Panel services such as webmail. Authentication: Shared service token as a bearer token.

| Method | Path | Summary |
|---|---|---|
| GET | `/api/internal/email-accounts/{emailID}/filters` | Returns the account's current filter set. |
| PUT | `/api/internal/email-accounts/{emailID}/filters` | Validates and persists the filter set, then emits EventEmailUpdated so the agent reprovisions the managed Sieve script. |
