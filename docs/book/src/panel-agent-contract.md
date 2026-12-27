# Panel ↔ Agent Contract

The wire-level gRPC contract lives in the agent repo under `api/proto/`. The panel side is in `core/internal/`:

- `agentclient/` — outbound client to each agent's `ProvisioningService`.
- `control/` — inbound `ControlService` handlers (Heartbeat, ReportEvents).
- `bootstrap/` — the one-time handshake (see [Operator Guide](operator-guide.md)).
- `grpcsrv/` — the gRPC server wrapper agents dial into.

## Dedicated static nodes

Static placement requires a fresh heartbeat with both `static_sites_v1`
and `node_profile_static_v1`. A hosting agent that advertises only the
first capability may still serve optional static sites on hosting plans.
The installer reads the Linux amd64 agent release stamp from Go build
metadata. It checks the binary again when computing the installer digest.

A dedicated tenant uses runtime `static` with an empty version. Each site
is one Domain with a StaticSite, root `sites/<domain>/current`, and the
site's extra names in `Domain.aliases`. For both placeholders and live
sites, `Domain.canonical_name` selects the primary name or an alias.
An empty value serves every name directly. During a rolling upgrade the
panel also sends a nonempty name in the legacy `StaticSite.canonical_name`
field (5) so v1.6.0 agents apply the same redirect. The current schema
reserves that field and uses `Domain.canonical_name` (23).

Until first publish, `placeholder=true` and the release ID is empty.
The panel checks `vhost_loaded` during the first switch.
A failed switch restores the placeholder. Reconciliation rebuilds the
same representation without a separate vhost for each parked name.

On a dedicated node, the inventory compares only the names of standalone
sites. Aliases still reserve their names for ownership checks. If a node
missed the removal of a site and its name is now an alias of another site
on that account, replay removes the old vhost before sending the new site.
A live standalone replacement keeps its vhost.

## Connections

The panel opens up to two connections per agent client. Short calls use one
that sends an HTTP/2 ping every 30 seconds. Calls that can stay quiet for
minutes use one that pings every six minutes and relies on TCP keepalive in
between. These include backups, restores, installs, copies, bulk state syncs
and Webmail imports. Agents without a ping
policy close a connection that pings more often than every five minutes, which
used to cut those calls after about two minutes.

## Services

### `ControlService` (hosted by the panel)

Agents dial this for the life of the process.

| RPC | Direction | Purpose |
|---|---|---|
| `Heartbeat` | agent → panel | Liveness. Also carries `HostLoad` (CPU / mem / disk), capability tokens and the node's DNS cluster identity. Panel uses receive-time to gate mutations; DNS identity never affects liveness. |
| `ReportEvents` | agent → panel | Batch of runtime events (cert renewed, renewal failed, drift detected, etc.). Panel dedupes by `event_id`; unacknowledged events stay in the agent outbox. |

### `ProvisioningService` (hosted by each agent)

Panel dials each agent on demand.

| RPC | Purpose |
|---|---|
| `SyncState` | Full desired-state push. Used on node onboarding and for full reconciliation. |
| `ApplyChange` | Targeted mutation. Carries an `operation_id` UUID for idempotency — the agent serialises by id and the panel can retry safely. |
| `ListResources` | Read the agent's current resource inventory: tenants and their domains, subdomains, mailboxes, forwarders, databases, database users, and cron jobs, each keyed the way `ApplyChange` keys it. Used by the panel's orphan-reconciliation scanner. |

### `SiteService` (hosted by each agent)

Roll out the agent first. A recent heartbeat with `static_sites_v1` makes
the account tab available for eligible domains. All calls go from the panel
to the account's node over mTLS. The panel authenticates the
[upload ticket](security.md#static-site-deploy-tickets) and sends the
tenant ID to the agent. The agent never needs the ticket.

| RPC | Contract |
|---|---|
| `UploadArchive`, `GetUploadStatus` | Stream from the accepted offset in a tenant-bound staging slot. A missing slot ends the upload with `upload_lost`. |
| `Deploy` | Verify digest, apply limits, extract and switch. Reuse the deploy UUID for retries. |
| `ListSiteRouting` | Read the SPA source for up to 1,000 published domains of one account per call. The panel uses a source only if the domain and release match its snapshot. Older agents return `Unimplemented`, so the panel uses `GetSite` under the same deadline. Missing results leave the source unknown. |
| `GetSite`, `ListReleases` | Report the loaded vhost, effective rules and versions present on disk. A restore can change these independently of the panel. |
| `Activate`, `DeleteRelease`, `RemoveSite` | Recheck and activate kept rules, delete an inactive version, or remove all versions. `Activate` refuses a version that lacks files with `revision_incomplete`, unless `accept_incomplete` is set. |
| `GetRevisions` | Read how many earlier versions all sites of the account have and what they take. The panel waits two seconds and shows no numbers without an answer. |
| `ApplyRevisions` | Settle every site of the account with the stored setting. Safe to repeat. The panel allows 15 minutes, as only one call that gets through all sites answers `settled`. |

A successful RPC can carry a `SiteError`. Report its code, message and
optional configuration line to the customer, and for `revision_incomplete` the
`count` and up to 20 `paths`. Paths are the customer's file names. The panel
makes them valid UTF-8, and every surface that shows them has to escape them. A lost response requires
checking the node's state before repeating an operation.

#### Earlier versions of static sites

`Tenant.static_revisions.keep` is how many earlier versions of each site the
account keeps: 5 when its choice is on, 0 when it is off. The panel sends no
other number. Without the message the node keeps what it has stored, and an
account that never had it behaves as before.

- The panel stores a choice and sends the message only when the account's node
  reports `static_revisions_v1`. Without it the setting is not offered, and
  agent and panel can be upgraded in any order. The switch is usable once both are.
- The panel's row is the source of truth. The message goes only with account
  events, which are delivered under the account's lock, so the last message has
  the last choice.
- A choice is confirmed when `ApplyRevisions` answers `set`, the expected
  `keep` and `settled`. Until then the APIs show `pending` and the panel
  repeats the work. An answer to an earlier choice never confirms a later one.
- After a move or a full restore the choice has to be confirmed again.
- The capacity check asks for no release volume on such a node and ignores one
  that is still configured. Other nodes need it as before.
- An agent that has reported the capability must not be replaced by one that
  does not.

### `BootstrapService` (hosted by each agent, one-time)

Reached only between install and first `Finalize`.

| RPC | Purpose |
|---|---|
| `Initiate` | Token check + CA-fingerprint verification; agent returns a DER CSR plus hostname / OS. |
| `Finalize` | Panel delivers the signed agent cert and the CA PEM; agent swaps its TLS listener and scrubs the bootstrap block from its config. |

## Authentication

- Post-bootstrap: full mTLS, both sides present CA-signed leaves. The panel's interceptor extracts the node UUID from `PeerCertificates[0].Subject.CN`.
- During bootstrap: one-time token + pre-seeded CA fingerprint pin. See [Security → Pre-bootstrap dial](security.md#pre-bootstrap-dial).

## Idempotency

`ApplyChange.operation_id` is the contract. Retrying the same UUID yields the same response without re-executing the change. The agent stores the result in a bbolt idempotency cache (24-hour TTL by default).

## Change propagation (panel → agent)

Mutating panel handlers emit a `service.Event` (same dispatcher as `DNSHooks`). `service.AgentPushHooks` subscribes to those events and translates each one into a targeted `ApplyChange` call against the owning node, with a fresh `operation_id` per emit. The push runs in a detached goroutine with its own timeout so the HTTP response returns as soon as the panel-side DB write commits; a slow or unreachable agent does not block the request.

Today the hook covers:

- `EventDomainCreated` / `EventDomainDeleted` → `ChangeRequest.Domain`.
- `EventEmailCreated` / `EventEmailDeleted` → `ChangeRequest.Email` (full RFC-style address reconstructed from local_part + domain).
- `EventSubdomainCreated` / `EventSubdomainDeleted` → `ChangeRequest.Subdomain`. The FQDN is assembled from `prefix + "." + parent_domain.name` via `DomainRepo.FindByID`; an empty prefix or unresolvable parent skips the push.
- `EventEmailForwarderCreated` / `EventEmailForwarderDeleted` → `ChangeRequest.Forwarder`. Source/destination pass through unchanged.
- `EventTenantStatusChanged` (suspend / activate) → `ChangeRequest.Tenant` UPDATE with id + username + status. The agent applies the status delta without having to diff a full tenant payload.

`EventDomainUpdated` (mail routing, redirects, protected directories, custom error pages) re-emits the full `ChangeRequest.Domain`, so each `Domain` push carries the domain's current redirects, protected directories, and `error_pages` (HTML for 403/404/500) loaded fresh from their tenant-owned tables.

Ordinary site edits and DNS publications do not wait for other pushes on
the account. When pushes for the same name overlap in one panel process,
the last to finish sends the stored state again after any account
transaction ends. The panel locks each former account while checking
for reuse and removing its copy. Only a missing domain or tenant counts
as a successful repeat removal. The panel then reloads the current site.
After a move it sends an idempotent CREATE because the old copy may have
blocked the first one. A dedicated alias travels on its target site.

An edit that overtakes this correction starts another pass. If the
caller runs out of time while more work is pending, it receives an
error and a background worker finishes the corrections.

Each domain keeps its own `site_rules` on every push. The agent ignores them while serving a static site. On hosting plans the domain's preferred name still sets `canonical_name` and adds the www alias. On dedicated static plans the site's names and canonical name take precedence, even when no preferred name is set.

Every `Domain` push also carries the current DNS records and SSL config, including the custom certificate when one is set. The agent replaces a stored `Domain` on UPDATE, so if any of these reads fails, or custom SSL material cannot be decrypted, the panel drops the push and logs the error rather than send a partial `Domain` that would clear live records or rules. A missing encryption key or custom certificate also blocks the push; it never substitutes ACME. After correcting the failure, Push config on the node re-sends it.

Until the account's ownership of a domain is verified, every `Domain` push sets `mail_unverified` and sends `mail_routing` as remote, whatever the tenant chose, and the panel sends none of the domain's forwarders. An agent that predates the field still stops local delivery. The verification (`EventDomainOwnershipVerified`) sends a `Domain` UPDATE with the domain's own routing, then each forwarder of the domain as a CREATE, then publishes its mail DNS. The panel reads the verification from the domain row for every push, since events carry partial domains.

A domain whose static site has a live version also carries `static_site`: the client-side routing choice, the live release and the site, which for a parked domain is the domain it shows. The node refuses the account's whole message when a static domain's root, or its site's, is not `sites/<site>/current`, so the panel sends `static_site` only when both are, compared as stored (relative, or absolute in the home), and only for a live site of the same account. A failed read of the static site drops the push like the reads above. A Tenant CREATE for a parked domain that names a site carries the site first, so the message is valid whether it creates the account or adds to it.

Push config and the account repair send one message per domain, and stop an account at its first refused message. The node may still hold an earlier state, so for an account that has or had a static site the domains go in this order: parked domains that name no site, the static sites, the parked domains that name them, then the other domains. Other accounts keep the type order (main, addon, parked), because on a node that lacks the account the PHP pool takes its directory from the first ordinary domain it gets.

A node that missed the removal of a domain still holds it, and a parked domain held like that names its site for good, so the site could never be turned off there. For an account that has or had a static site the panel therefore reads `ListResources` before the replay, and sends a Domain DELETE for each domain that the node holds for the account, that the panel removed from it, and whose name the account does not have again: parked ones before every other domain, main and addon ones after the parked domains. A domain the panel never had is left to Drift & orphans. When the list cannot be read, or one of these removals is refused, the rest is sent all the same, and the replay fails at its end so that it is repeated.

Turning static hosting off for a site that has been switched sends the parked domains that followed it first, without `static_site`, then the site: the node refuses a site that stops being static while a parked domain it holds still names it. Changing the client-side routing of a live site sends the site first, then its parked domains. A failed push leaves the stored change in place and schedules a repair of the account. A push is built once and retried for up to 45 seconds, so it can arrive behind the pushes of a later change. After each of these batches, and after those of a first version and its undoing, the panel therefore reads the site again and, when it changed meanwhile, sends what is stored now, up to three times. Deleting the versions (`SiteService.RemoveSite`) comes only after those pushes, and not at all once the site has been turned on again.

Removing a domain with a switched site sends its parked domains first, without `static_site`, then the Domain DELETE, and then deletes `sites/<domain>`. `RemoveSite` does not know the site of a domain the node has dropped, so it serves as the check: the panel calls it, and only `NotFound` shows that nothing on the node serves the folder or works in it. Then the panel reads that `sites` is a folder and not a link, and asks `FileService.Delete` for `sites/<domain>`. Success or `FAILED_PRECONDITION` means the node still has the domain: the account is repaired and the folder is tried again later, as after any other error, such as the `UNAVAILABLE` of an agent that has just started. The panel holds the account row over the checks and the calls, and after a lost answer until the time limit of the call has passed, so no domain can get the folder while the node may still be deleting it.

A finished deploy is applied with `SiteService.Deploy`, whose release id is the deploy's id, so the call can be repeated. The panel then reads `ListReleases`, and calls `Activate` unless the list shows the version as live: a repeated `Deploy` does not make live again a version that another one has replaced. An answer that names another version counts as no answer and is retried, like a gRPC error; `Unimplemented` and a `SiteError` end the deploy. Only the first version of a site changes its domains: the panel pushes the site, then its parked domains, and asks `GetSite` every two seconds for up to a minute until `vhost_loaded` is true and `live` is the version. The result of those pushes does not count, since a push also fails for a stage unrelated to the site. Without the confirmation the previous roots are sent back in the order of turning off. Those pushes count: until they succeed and `GetSite` answers `vhost_loaded` false for the site and its parked domains, the panel sends the roots again every ten minutes. `vhost_loaded` alone does not show it, as it is false from the moment a vhost is written otherwise, also when nginx was not reloaded.

Going back to an earlier version is one `SiteService.Activate`, with 40 seconds for the answer. A `SiteError` is the customer's answer, with its line for a fault in the settings file. After a gRPC error, or an answer that names another version, the panel asks `ListReleases`, and the version counts as activated when the list shows it as live. A site without a live version is then switched like a first deploy, with the same pushes, confirmation and way back; on any other site nothing is pushed. `DeleteRelease` deletes a version: the node decides what is live and answers `release_live` for it, and deleting a version that is gone succeeds. The panel asks for no deletion while it makes a version of the site live. On a site without a live version the node answers `release_live` for the version its link still names. The panel then reads `ListReleases`: with other versions there the customer has to make one of them live or delete them first, and when it is the only one the panel calls `RemoveSite` while it holds back deploys and activations of the site. The `live` of `GetSite` is the same link, so the panel reports it as live only once the site's switch is confirmed.

The node does not know that a site was turned off, so it cannot refuse a `Deploy` that arrives behind the removal of the site's versions. The panel checks in its database right before `Deploy` and `Activate` that the deploy has not ended, and when the site was turned off during the call it clears the version: `DeleteRelease` for the version, which waits for the node to finish with it, and `RemoveSite` when the version is live and the only one left. When the customer kept other versions, a live one stays among them. If the node does not answer within 20 seconds, the version stays, served by nothing, until the site's versions are deleted or a later deploy of the site prunes it.

Full tenant CREATE / UPDATE pushes that cover plan-change propagation are tracked in `ROADMAP.md` #1 PR 3b. DNS records still flow via `Domain` UPDATE rather than a dedicated oneof branch — see `ROADMAP.md` #1a.

## Agent rollback

The installer writes the same rollback unit as the agent package. Before
restoring the previous binary, the unit runs `phpanel-agent-tool check-rollback`.
If the check refuses the downgrade, inspect both the node profile and the
DNS cluster state. Keep the current binary until the target version can
read the node's state.

## CSM HTTP surface

The generated install script enables the agent's CSM provisioner when the panel has an `ENCRYPTION_KEY`. The panel creates two per-node CSM HMAC secrets (finding webhook and verdict callback), stores their hashes plus AES-256-GCM ciphertext, and renders the plaintext into `agent.yaml`. CSM then uses `/api/csm/agents/{node_id}/findings` for signed finding ingest and `/api/csm/agents/{node_id}/verdict` for advisory block callbacks.

The panel serves no threat-intel lookup; fleet-wide IP scoring belongs to a separate central service. The CSM web UI token stays on the node: the agent generates it and the panel never stores it.

The compatibility endpoint `/api/csm/findings` still accepts signed findings keyed by `hostname`, but generated agents use the node-id path to avoid ambiguous hostnames.

### Finding ingest

The panel stores one row per node and finding identity. The identity is the key CSM itself dedupes by (`Finding.Key` in CSM's `internal/alert`): `dedup_key` when the finding carries one; the check plus source address for the per-attacker checks (WordPress, admin panel, XML-RPC and FTP brute force, the HTTP abuse checks, and PHP Shield, which also keys on severity); otherwise the check, the message and a short hash of the details. The timestamp is never part of it. CSM sends a condition it still sees again once its own alert is a day old; that repeat raises `occurrences` and `last_seen_at` on the existing row and takes the newest severity, text and attribution.

Each row records:

- `attacker`: the cross-host key of CSM's fleet correlation contract. It is `source_ip` when present. For `mail_subnet_spray` and `smtp_subnet_spray` without one, it is the single subnet in `cidrs`. Other checks' `cidrs` are response targets and never an attacker. Addresses are stored in one spelling (IPv4-mapped IPv6 as IPv4, subnets masked) so reports from different nodes group together.
- `account_id`: the live panel account on the reporting node that the finding names. The account whose username is `tenant_id` wins, then `cp_user`, then the owner of `domain` as a domain or subdomain. Ownership is rechecked and locked while saving; an account that moved to another node or was deleted after lookup is left unattributed. The raw `tenant_id` text is kept.

A finding seen for the first time that resolves to an account emits `security.finding_received` for that account. The route answers `202` with `{"data": {"id": "<finding uuid>", "inserted": <bool>}}`. CSM quarantines a finding the panel refuses with 400, 413 or 422, so only a body the panel cannot use is a 400; every other refusal leaves the finding queued for a retry:

| Condition | Status | Error |
| --- | --- | --- |
| Node id in the path malformed or all zeros (a routing or configuration error) | 404 | `invalid_node_id` |
| Body over 1 MiB, not JSON, or without `finding.check` | 400 | `request_body_too_large`, `invalid_request_body` |
| No CSM secrets for the node or hostname | 401 | `unknown_csm_agent` |
| Signature missing or wrong | 401 | `invalid_signature` |
| Legacy route: hostname matches several nodes | 409 | `ambiguous_hostname` |
| Panel without `ENCRYPTION_KEY` | 503 | `csm_not_configured` |

Ingest opens no alert itself: the `csm_finding` evaluator rule alerts on high and critical findings and resolves them once CSM stops reporting them (see [Alerting](alerting.md)).

### Verdict callback

Before each automatic block CSM posts `{ip, reason, severity, source, nonce, timestamp}` to `/api/csm/agents/{node_id}/verdict`, signed with the node's verdict HMAC in `X-CSM-Signature: sha256=<hex>`. The panel refuses, and CSM then blocks as it would without the callback, when:

| Condition | Status | Error |
| --- | --- | --- |
| Node id in the path malformed or all zeros | 404 | `invalid_node_id` |
| Signature missing or wrong | 401 | `invalid_signature` |
| `ip` or `reason` missing, or `ip` not an address | 400 | `ip_and_reason_required`, `invalid_ip` |
| `nonce` not 32 to 128 lowercase hex characters | 400 | `invalid_nonce` |
| `timestamp` missing or more than 5 minutes from the panel clock | 400 | `timestamp_out_of_window` |
| `nonce` already answered for this node | 409 | `nonce_replayed` |

The answer is `allow` when the address belongs to a node that completed enrollment (`bootstrapped_at` is set) and has not been revoked (`nodes.ip_address`, compared as parsed addresses, IPv4-mapped IPv6 as IPv4), with a note naming the node, and `block` for anything else. A node registered in the panel but not yet enrolled does not qualify. The panel's own address needs no rule: it is in every node's CSM `infra_ips`, so CSM never asks about it. An address maps to no tenant, so `tenant_id` is left out.

The reply is raw JSON, not the API envelope, so CSM can verify the bytes it reads:

```json
{"verdict":"allow","note":"address of fleet node node-7","nonce":"9a7e84f0c123ab45e102d4f8b9c1d3e0","timestamp":1760443200}
```

`nonce` echoes the request and `timestamp` is when the panel answered. The reply carries `X-CSM-Signature: sha256=<hex HMAC-SHA256 of the body>` under the same verdict HMAC. Every answered request is stored in `csm_verdicts` with its verdict, note and nonce.

### Admin API

Owner-only routes under `/api/admin`, like the rest of the admin API. Responses use the API envelope `{"data": ...}`; errors are `{"error": "<code>"}`, with a `detail` string where the node gave a reason. CSM severities are CSM's integers: `0` warning, `1` high, `2` critical. Times are RFC 3339 UTC.

The three lists take `limit` (default 100, at most 1000) and `offset`, and answer `400 invalid_limit` / `invalid_offset` on a negative or non-numeric value.

`GET /security/findings` filters on `node_id`, `account_id`, `min_severity`, `check`, `attacker` and `since` (RFC 3339, on `last_seen_at`); a malformed filter answers `400 invalid_<name>`. Newest report first:

```json
{"data": {
  "items": [{
    "id": "e812dec6-471a-409e-9fe1-3da1c68e21af",
    "node_id": "58ec2a36-7b15-4142-8f9c-494c858abf75",
    "node_hostname": "node1.example.com",
    "remote_finding_id": "5b0c3f7e9a1d4c2b8e6f0a1b2c3d4e5f",
    "hostname": "node1.example.com",
    "check": "wp_login_bruteforce",
    "severity": 2,
    "message": "WordPress brute force from 203.0.113.7",
    "details": "...",
    "source_ip": "203.0.113.7",
    "attacker": "203.0.113.7",
    "tenant_id": "alice",
    "account_id": "41078d7c-7a78-407a-9bba-dc13c2adbfc1",
    "account_username": "alice",
    "domain": "shop.example.com",
    "mailbox": "...",
    "payload": {},
    "occurred_at": "2026-10-14T18:14:36Z",
    "first_seen_at": "2026-10-14T18:14:36Z",
    "last_seen_at": "2026-10-14T18:14:36Z",
    "occurrences": 1
  }],
  "total": 1, "limit": 100, "offset": 0
}}
```

`hostname` is the name CSM reported; `node_hostname` is the node's name in the panel. `details`, `source_ip`, `attacker`, `tenant_id`, `account_id`, `account_username`, `domain` and `mailbox` are left out when empty. `payload` is the finding exactly as CSM sent it.

`GET /security/attackers` is the fleet view: findings with an attacker reported since `since` (default 24 hours ago), grouped by attacker. Attackers seen on more nodes come first, then the most recent:

```json
{"data": {
  "items": [{
    "attacker": "203.0.113.7",
    "node_count": 2,
    "findings": 2,
    "occurrences": 5,
    "max_severity": 2,
    "first_seen": "2026-10-14T09:02:11Z",
    "last_seen": "2026-10-14T18:14:36Z",
    "checks": ["mail_bruteforce", "ssh_bruteforce"]
  }],
  "total": 1, "limit": 100, "offset": 0, "since": "2026-10-13T18:14:36Z"
}}
```

`findings` counts finding rows (one per node and identity), `occurrences` every report behind them, and `checks` is sorted.

`GET /security/verdicts` filters on `node_id`, newest first:

```json
{"data": {
  "items": [{
    "id": "45960908-d9d4-4d1f-b288-6db37f3aab7b",
    "node_id": "58ec2a36-7b15-4142-8f9c-494c858abf75",
    "node_hostname": "node1.example.com",
    "ip": "203.0.113.7",
    "reason": "wp_login_bruteforce",
    "severity": "auto",
    "source": "auto_response",
    "verdict": "allow",
    "tenant_id": "...",
    "note": "address of fleet node node-7",
    "nonce": "9a7e84f0c123ab45e102d4f8b9c1d3e0",
    "payload": {"ip": "203.0.113.7"},
    "created_at": "2026-10-14T18:14:36Z"
  }],
  "total": 1, "limit": 100, "offset": 0
}}
```

`severity`, `source`, `tenant_id`, `note` and `nonce` are left out when empty; `payload` is the request CSM sent.

The node routes reach CSM through the agent's `CSMService` and wait at most 10 seconds:

- `GET /nodes/{id}/csm/blocks` returns every active block. `firewall_enabled` is false when CSM runs without its firewall, so no block is enforced.
- `GET /nodes/{id}/csm/blocks/check?ip=<address>` returns the blocks that cover the address, subnet blocks included. Check before an unban to see whether lifting the address also lifts a subnet.
- `POST /nodes/{id}/csm/unban` with `{"ip": "<address>"}` lifts every block that covers the address and returns what it removed. It writes an `audit_logs` row: action `delete`, resource type `csm_block`, resource id the address, details `{"node_id", "node_hostname", "ip", "removed": ["<address or CIDR>", ...]}`.

```json
{"data": {
  "firewall_enabled": true,
  "blocks": [
    {"address": "203.0.113.7", "subnet": false, "reason": "ssh_bruteforce", "source": "auto_response",
     "blocked_at": "2026-10-14T09:00:00Z", "expires_at": "2026-10-14T10:00:00Z"},
    {"address": "203.0.113.0/24", "subnet": true, "reason": "mail_subnet_spray", "source": "",
     "blocked_at": "2026-10-14T09:00:00Z", "expires_at": null}
  ]
}}
```

The check answers `{"data": {"ip": "203.0.113.7", "covering": [<block>, ...]}}` and the unban `{"data": {"ip": "203.0.113.7", "removed": [<block>, ...]}}`, with blocks shaped as above. `expires_at` is null for a permanent block, `blocked_at` null when CSM did not record the time. `ip` must be a single address (IPv4-mapped IPv6 is sent as IPv4); anything else answers `400 invalid_ip` before the node is called.

| Condition | Status | Error |
| --- | --- | --- |
| `{id}` not a UUID | 400 | `invalid_node_id` |
| No such node | 404 | `node_not_found` |
| CSM not enabled on the node (`FAILED_PRECONDITION`) | 409 | `csm_not_enabled` |
| Agent or CSM's local API unreachable (`UNAVAILABLE`) | 503 | `csm_unavailable` |
| Node refused the argument (`INVALID_ARGUMENT`) | 400 | `invalid_argument` |
| Any other RPC failure | 502 | `csm_rpc_failed` |

## Event taxonomy

Events carry a `type` + a structured body. Known types are documented in the agent repo's [`grpc-services.md`](https://github.com/pidginhost/ph-panel-agent/blob/main/docs/book/src/grpc-services.md). Panel-side storage is in `node_events` (see migration `000034`).

Not every reported event earns a durable `node_events` row. `ReportEvents`
acknowledges every successfully handled event -- an event the panel deliberately
does not keep must still leave the agent's outbox -- but it routes on type:

| Event type | Destination |
| --- | --- |
| `mail_queue_metrics`, `rspamd_metrics`, `mail_queue_message` | `node_metrics` (migration `000150`, retry identity corrected in `000151`) |
| `tenant_usage`, `mailbox_usage` | side effects only; `accounts` / `account_runtime_usage` / `email_accounts` already hold the figures |
| `runtime_progress` at info severity for an intermediate step | dropped; only failures and the operation's own outcome are kept |
| everything else | `node_events` |

The split exists because a single node with a single tenant wrote about 120 `node_events` rows an hour, nearly all of it periodic telemetry, which buried the operator-relevant rows in the admin events feed.

Metric retries are deduplicated by `(node_id, event_id)`, the same stable
agent outbox identity used by `node_events`. Retention is based on the panel's
`received_at` timestamp so agent clock skew cannot extend or shorten it.
If a side-effect-only usage write fails, its ID stays unacknowledged so the
agent retries it; these writes are absolute values and are safe to repeat.

An event the database can never store, such as an over-long severity, is logged,
dropped and acknowledged. Agents deliver in order, so leaving it unacknowledged
would hold back everything queued behind it. The panel removes NUL characters
from stored text and metadata. It validates usage values against the original
message so removing a character cannot change a counter or mailbox address.
Database errors that the submitted fields do not explain and failed usage
writes leave the event queued for retry. The panel uses receipt time for a
missing or invalid event timestamp and omits invalid heartbeat send times.

Side effects are bound to the reporting node. The node id in the request is
already tied to the caller's mTLS leaf, but the tenant, domain, and mailbox an
event names are the agent's claims. The panel applies `tenant_usage`,
`cert_renewed`, and `mailbox_usage` only to an account, domain, or mailbox whose
account is live and homed on that node. Writes lock the rows that establish
ownership so a concurrent move or deletion cannot authorize a stale report.
Bandwidth recording and any account/login suspension commit together; the
resulting agent push stays pinned to the reporting node after commit.
An event that names a resource on another node, or one the panel does
not know, is acknowledged and its side effect dropped; the other-node case is
logged as a warning.

## Retention

`node_events` and `node_metrics` are the only tables the fleet writes to continuously, so the panel prunes them on a cadence set by `PHPANEL_RETENTION_PRUNE_INTERVAL` (default `24h`, `0s` disables). The prune generates the daily operational reports first, so the summaries for the days it is about to clear are already written. A report whose generation started after its day ended is not rebuilt from pruned rows; one started while its day was still running is generated again once the day is over, even if it finished after midnight. A day with no source events has no placeholder report.

The same pass deletes CSM findings last reported, and verdict callbacks received, more than `PHPANEL_CSM_RETENTION_DAYS` days ago (default `90`, `0` keeps them). A finding refreshed while pruning waits keeps its history.

| Rows | Kept for |
| --- | --- |
| `node_metrics` samples | 7 days |
| info events | 14 days |
| warn events | 90 days |
| error events | 180 days |
| unresolved `orphan_detected` / `resource_missing` | until resolved by an operator or by a scan that no longer finds the drift; they are outstanding work, not history |
| newest state event per service (`service_up` / `service_down`), certificate bundle (`cert_renewed` / `cert_renewal_failed`), tenant runtime (`runtime_degraded` / `runtime_recovered`) and DNS zone (`dns_zone_expiring` / `dns_zone_ok`) | 180 days after the last arrival for that key, whatever its severity; delayed older failures must not outlive the recovery. A disabled severity tier keeps the latest state indefinitely. |

## Extending the contract

Proto changes land in the **agent repo** (`api/proto/`), get regenerated with `make proto`, and then the panel picks them up via the `go.work` workspace (local dev) or the `phpanel-server-agent` sibling clone in CI. Never hand-edit files under `gen/proto/` — they're generated.
