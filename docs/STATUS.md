# Implementation Status and Gap Analysis

The [service API](book/src/service-api.md) lets a billing system provision
static accounts, change quotas, apply holds, transfer ownership and manage
sites, tickets, releases and CI tokens. Direct sales use the selected owner plans and a single static node. Reseller sales use the reseller’s node allocation. Both require migrations 201 through 204,
a billing client and a compatible agent on a static node. Package prices,
customer orders and public sales are configured by the billing operator.

Central status document for the PH Panel platform. Covers both repositories:

- **ph-panel** (this repo): the control panel. Go core API, React SPAs (admin,
  account), micro-frontend apps (file-manager, db-manager, dns-manager,
  webmail), shared UI.
- **ph-panel-agent** (sibling repo): the per-server agent. Provisions
  nginx, php-fpm, databases, DNS, mail, certificates, backups, runtimes, and
  PostgreSQL HA on each managed node, driven by the panel over mTLS gRPC.

This file is the source of truth for what is implemented, what is missing, and
known gaps. It supersedes the loose backlog files that used to live outside the
repos. Last updated 2026-10-14.

Companion documents:

- Panel roadmap and remaining work: `ROADMAP.md`
- Agent status: `../phpanel-server-agent/docs/STATUS.md`
- Operator and developer guide: `docs/book/` (mdBook)
- Data model: `docs/core-schema.md`
- App-to-core API contract: `docs/app-contracts.md`

## System at a glance

The panel holds all desired state in its Postgres database. Outbound panel ->
agent mTLS calls use `ProvisioningService` RPCs such as `ApplyChange`,
`SyncState`, `ListResources`, and `GetResource`; inbound agent -> panel mTLS
calls use `ControlService` for `Heartbeat` and `ReportEvents`. The agent runs
desired-state reconciliation per node and provisions the host. A small set of
features are RPC-driven actions rather than desired state (WordPress installer,
git operations, mailbox import/export, backups, log and access-stats reads).

Roles: owner, reseller, tenant. Deployment target: bare-VM, one panel plus N
agent nodes. License: AGPL-3.0.

## Implemented feature matrix

Status legend: SHIPPED (in `main`), PARTIAL (some sub-work remains), N/A.

### Accounts, auth, and platform

| Feature | Panel | Agent | Status |
|---------|-------|-------|--------|
| Owner/reseller/tenant accounts, plans, suspend/activate/terminate | yes | n/a | SHIPPED |
| JWT login/refresh/logout, serialized browser refresh, fail-closed session revoke | yes | n/a | SHIPPED |
| Two-factor auth (TOTP) with backup codes | yes | n/a | SHIPPED |
| API tokens with per-route scopes (default deny) and allowed-IP checks | yes | n/a | SHIPPED |
| API reference in the book and an OpenAPI 3.1 document, generated from the router with caller, credential and token scopes per route; CI fails when it is stale. No request or response body schemas yet | yes | n/a | SHIPPED |
| Whitelabel per user, audit logs, security headers, per-IP rate limit | yes | n/a | SHIPPED |
| JWT/encryption-key dual-key rotation (no forced logout) | yes | n/a | SHIPPED |
| Panel Postgres backup (daily timer with host/database-scoped retention on bare-VM installs), restore, and backup verification | yes | n/a | SHIPPED |

### Hosting provisioning

| Feature | Panel | Agent | Status |
|---------|-------|-------|--------|
| Domains: main/addon/parked/subdomain, document-root, park; removing a domain removes its mail and subdomains; child deletes are attempted before the parent even after failures; files and app databases are removed only when no other site shares the document root | yes | yes | SHIPPED |
| Nginx vhosts, rate limiting, relative docroot | yes | yes | SHIPPED |
| HTTP redirects | yes | yes | SHIPPED |
| ACME (Let's Encrypt) and custom SSL, per domain and subdomain, renewal | yes | yes | SHIPPED |
| Knot DNS zones and records, import/export | yes | yes | SHIPPED |
| DNSSEC lifecycle (status, DS, signing, KSK/ZSK rollover, parent DS) | yes | yes | SHIPPED |
| CAA records for the panel's certificate issuers on every domain, per-domain switch, tenant apex records take over, owner list of extra issuers, CAA content checked before it reaches the node | yes | yes | SHIPPED |
| DNS clustering: stored zone copy health (in sync, behind, ahead, missing, expired, unknown) with alerts on the admin DNS page; per-node cluster status, missing prerequisites and transfer key approval on the admin node page; promotion of zones the panel does not manage, through the API | yes | yes | SHIPPED |
| DNS cluster phase 1: fleet nameservers (one to four names, each bound to a node, admin Settings card with warnings); DNS-only nodes and node IPv6 addresses; job that rewrites every zone's NS and verifies what each node serves; customer nameserver view with parent delegation check. Until the fleet nameservers are saved, new zones are refused with `dns_setup_required` and the admin dashboard warns; saving them, or starting the job, creates the zones of domains added meanwhile | yes | yes | SHIPPED |
| DNS cluster phase 2: every published zone copied to every nameserver by zone transfer over TLS with pinned node keys and a TSIG key per primary; added nameservers staged until every zone is copied, with cancel, from the admin Nameservers card; zone deletions held until every node confirms. Account moves while clustered, nameserver removal, TSIG and pin rotation and node address replacement are refused with 409 | yes | yes | PARTIAL |
| MariaDB and PostgreSQL databases, users, grants, password rotation; account-prefixed names, one account per name, server and HA names refused | yes | yes | SHIPPED |
| SQL dump export/import through agent, SQL workbench, slow-query view | yes | yes | SHIPPED |
| [Dedicated IP addresses](book/src/operator-guide.md#dedicated-ip-addresses): per-node pool with on-node, reverse DNS and blocklist checks; one IPv4 and an optional IPv6 per account on a dedicated-IP plan, followed by sites, DNS and mail (mail only with a reverse DNS name); moves and plan changes refused without a free address | yes | yes | UNRELEASED: requires the companion agent update |
| Mail: Postfix/Dovecot/OpenDKIM/rspamd, mailboxes, password reset | yes | yes | SHIPPED |
| Domain ownership verification: a new domain's mail (delivery, forwarders, sending, DKIM) stays off until fleet delegation, a TXT token, a verified parent, an owner-run import or the owner verifies it; sweep and Check now; existing domains marked legacy | yes | yes | SHIPPED: requires the companion agent update |
| Forwarders with multiple destinations and catch-all, autoresponders (Sieve), filters (Sieve); forwarded mail rewritten with SRS on the node hostname (agent, Debian family), with a preflight warning when SPF authorization cannot be confirmed | yes | yes | SHIPPED: SRS requires the companion agent update |
| Destination-specific forwarder deletion; queued creates skip removed forwarders and domains | yes | yes | SHIPPED: requires the companion agent update |
| Per-tenant spam controls: mode, allow/block sender lists, score override (rspamd) | yes | yes | SHIPPED |
| Per-domain mail routing (local/remote), mail DNS automation, MTA-STS | yes | yes | SHIPPED |
| Outlook discovery through the panel hostname | yes | yes | UNRELEASED |
| Mailbox import/export (Maildir archive) | yes | yes | SHIPPED |
| [Dedicated static nodes](book/src/operator-guide.md#add-a-dedicated-static-node), plans, aliases and placement | yes | yes | UNRELEASED. Needs paired release, sizing and live validation. |
| [Versioned static site uploads](book/src/static-sites.md), rollback, scoped deploy tokens and upload limits | yes | yes | UNRELEASED: requires `static_sites_v1` |
| [Earlier versions of static sites](book/src/static-sites.md#earlier-versions) in the account's disk quota, one setting per account | yes | yes | UNRELEASED: requires `static_revisions_v1` |
| PHP/Python/Node/static runtimes, version switching, PHP INI overrides | yes | yes | SHIPPED |
| Per-domain PHP version (MultiPHP): domain-level override of the account PHP version | yes | yes | SHIPPED |
| Per-domain WAF (nginx ModSecurity + OWASP CRS): off/on/detect toggle per domain, gated on the node's reported capability | yes | yes | SHIPPED |
| Cron jobs (run as the tenant inside the tenant cgroup; not in nsjail, so they see the host `/etc`; runtime jails get a generated `/etc`) | yes | yes | SHIPPED: cron jail open in the agent ROADMAP |
| WordPress install/update/inventory/uninstall (wp-cli via agent) | yes | yes | SHIPPED |
| Usage reporting (disk, bandwidth, CPU, process, error, mailbox) | yes | yes | SHIPPED |
| Quota enforcement, 80/95% warnings, auto-suspend on bandwidth (only bandwidth-owned suspensions lift under the cap) | yes | yes | SHIPPED |

### Tenant tooling and apps

| Feature | Panel | Agent | Status |
|---------|-------|-------|--------|
| File manager (browse, edit, search, archive, chmod) via confined agent FS | yes | yes | SHIPPED |
| Disk-usage explorer (per-directory du-style breakdown, drill-down) | yes | yes | SHIPPED |
| DB manager (tables, columns, data, SQL, import/export) | yes | yes | SHIPPED |
| DNS manager SPA | yes | yes | SHIPPED |
| Error pages (custom 403/404/500, 64 KiB cap) | yes | yes | SHIPPED |
| Protected directories (HTTP Basic auth per directory) | yes | yes | SHIPPED |
| Site controls: hotlink protection, IP allow/deny, directory index (whole-site + per-directory rules) | yes | yes | SHIPPED |
| Site rules: folder and same-site redirects, headers, blocked paths, PHP app folders, browser caching, preferred www or bare name | yes | yes | SHIPPED |
| Git version control: init, HTTPS-only clone/pull, deploy, delete; legacy clone notices describe history, not current remote state (runs as tenant) | yes | yes | SHIPPED |
| Visitor analytics (access-log stats: visitors, bandwidth, pages, referrers) | yes | yes | SHIPPED |
| Email deliverability checker (per-domain SPF/DKIM/DMARC/MX/MTA-STS published-DNS status) | yes | n/a | SHIPPED |

Rejected Git operations retain their stable API `error` code and include the
node's reason in `detail`. URLs are redacted from both the detail and panel logs.
The account and admin clients display the detail as text and discard errors
received across an account switch. Other API clients can ignore the optional detail.

### Fleet operations

| Feature | Panel | Agent | Status |
|---------|-------|-------|--------|
| Node enrollment (panel install script piped from curl to a root shell, apt hosts only), mTLS handshake, CA-managed certs, cert renewal | yes | yes | SHIPPED |
| Provider-backed node provisioning, placement, capacity | yes | n/a | SHIPPED |
| Node health, event feed with retained recovery state, fleet dashboards, daily operational reports | yes | yes | SHIPPED |
| Drift reconciliation, orphan detection/adoption/delete | yes | yes | SHIPPED |
| Alerts: evaluator on by default; rules for cert expiry, service down, orphans, renewal failures, tenant runtime down, secondary zone expiry, node offline, high and critical CSM findings; webhook delivery as generic JSON or Slack messages (no email channel) | yes | yes | SHIPPED |
| Fleet config push, runtime catalog push, backup config push | yes | yes | SHIPPED |
| Agent version pinning; pins need a signed agent package repo, which is not published. The agent's GPG + SHA-256 `TriggerUpdate` has no panel caller | yes | yes | PARTIAL |
| Restic per-tenant backup/restore/forget, retention coordinated with backups and full restores, snapshot cleanup after account termination, atomic node handoff preserving retention, granular restore, tenant self-service archive download | yes | yes | SHIPPED |
| PostgreSQL HA bootstrap: etcd, Patroni, HAProxy + keepalived VIP (F1-F4) | yes | yes | SHIPPED |
| cPanel migration importer (`phpanelctl` CLI: dry-run, provision, data transfer) | yes | yes | SHIPPED |
| cPanel import `.htaccess` report: each site's rules marked covered, exact equivalent, set up by hand or unsupported, in the review step and the CLI | yes | yes | SHIPPED |
| cPanel account import API (owner + reseller mounts, probe/create/review/cancel/one-shot credentials) | yes | yes | SHIPPED |
| cPanel import job runner (leased, one phase per tick, re-entrant across a panel restart); the node still reads the archive once per document root, database and mailbox (single-pass read not built) | yes | partial | PARTIAL |
| cPanel migration wizard in the owner and reseller panels, with resumable archive upload; a live-source fetch (FTPS) needs CSM `tcp_out_allow` for the source's passive ports on the node | yes | yes | PARTIAL |
| CSM integration: HMAC-signed finding ingest deduped on CSM's own key, with attacker and tenant attribution; `csm_finding` alerts that resolve; fleet attacker view; signed, replay-protected verdict callback that allows fleet node addresses; node block list, check and unban through the agent `CSMService`; auto-response opt-in (`PHPANEL_CSM_AUTO_RESPONSE`) with admin `infra_ips` (`PHPANEL_CSM_INFRA_IPS`); retention; admin Security page (findings, attackers, blocked IPs with check and unban, verdicts). Fleet-wide scoring through the central abuse database is not integrated | yes | partial | PARTIAL |

## cPanel parity

Operator priority since 2026-06-15: close missing cPanel key features.

Present in PH Panel: 2FA, autoresponders, forwarders with catch-all, Sieve
filters, PHP INI, database users/grants/import-export, redirects, directory
privacy, cron, DNS with DNSSEC, SSL/AutoSSL, backups, WordPress, app installer,
error pages, protected directories, hotlink protection, IP blocker, index
manager (whole-site plus per-directory rules), git version control, visitor
analytics, webmail.

Deliberately replaced: classic FTP is replaced by the browser-based file
manager (upload/download, archive, extract, chmod, editing over the panel
session, backed by the agent FileService). Tenant accounts get a `nologin`
shell and no SSH, SFTP or FTP login.

Developer access today (book: Developer access): HTTPS deploy with a
`files:write` API token limited to the CI runner's addresses (write an
archive, then extract it), static site deploys with a per-site token, git
clone, pull and deploy over HTTPS (public repositories, no hooks or build
step), the database manager and the `db:read` / `db:write` scopes, and cron
jobs that run as the account. Interactive access is deferred (operator
decision 2026-12-17): panel-run developer tools in a one-shot jail with
private-repository git credentials, then a browser terminal inside the
tenant jail, and agent-embedded SFTP with short-lived certificates only if
customers ask. SFTPGo, an OpenSSH chroot, a jailed SSH shell and a WebDAV
gateway were rejected.

Out of scope (operator decisions, 2026-06-18):

- SSH access and key management: will not be implemented.
- Mailing lists: deferred long-term, not on the roadmap.

These two are the only remaining cPanel key features the operator chose to
leave out; everything else above is shipped. Minimal cPanel parity is complete.

## Webmail

Stack: React 19 + Vite + Tailwind + TypeScript frontend, Go backend. Mail
backend Postfix + Dovecot + rspamd. Calendar/contacts are served through
webmail RPC and DAV facades backed by the agent DAV service. API uses a
JMAP-envelope shape over REST. Detailed phase tracking lives in `ROADMAP.md`.

| Phase | Scope | Status |
|-------|-------|--------|
| 1 | Core mail UI, server threading, drafts, PWA | SHIPPED |
| 2a | Search and JMAP-shape filter operators, saved searches, thread results | SHIPPED |
| 2b | Sieve filter UI (Pigeonhole compilation) | SHIPPED (8-K) |
| 3 | SSE live state, IMAP IDLE, WebPush sender; no background push: IDLE runs only while a tab holds a stream, and push is skipped while one does | PARTIAL |
| 4 | Calendar (CalDAV, RRULE); iMIP covers inbound REQUEST and the RSVP REPLY only, with no outbound invites or CANCEL | PARTIAL |
| 5 | Contacts (CardDAV, vCard normalise, recipient history) | SHIPPED |
| 6 | Storage locality (agent-side DAV bodies, drafts, granular restore) | SHIPPED |
| 7 | S/MIME sign/verify, OpenPGP, templates, MDN all shipped; only scheduled-send is unshipped (primitives exist). Server-side PGP/MIME is encrypt-only by design; sign and sign+encrypt are browser-side | PARTIAL |
| 8 | UX parity (dark mode, themes, quick-reply, iMIP RSVP, mail actions, folder mgmt, server-side drafts) | PARTIAL |
| 9 | Mobile, accessibility (WCAG 2.1 AA), i18n (EN+RO) | PARTIAL |
| 10 | Hardening (fuzz MIME/Sieve), threat model, public docs | PARTIAL |

Phase 7 crypto (S/MIME sign/verify, OpenPGP encrypt, templates, MDN) is
shipped; server-side PGP/MIME is encrypt-only by design, with sign and
sign+encrypt handled browser-side. Remaining Phase 7/8 work is operator-driven
burn-in on the validation VMs (crypto paths, fts-flatcurve search, push,
calendar/contacts/filters). The only unshipped Phase 7 feature is
scheduled-send: the queue/worker primitives exist, but server wiring, RPC/UI,
and dispatch-time credential handling still need a security review.

## Gaps and remaining work

Open items left after the 2026-10 audit are listed in `ROADMAP.md`.

### Release blocker

None. The multi-distro release-evidence matrix passed every collector row on
Ubuntu 26.04, Ubuntu 24.04, and Debian 13 against v1.0.0-rc.3 on 2026-11-12
(`docs/book/src/release-process.md`). AlmaLinux 10 is out of the 1.0 matrix
until the RHEL-family gaps listed there close.

### Not supported in 1.0: AlmaLinux 10 and the RHEL family

Open gaps, kept for a later release:

- Installers and node enrollment are apt-only. The bare-VM installers and the
  agent install script refuse a host without `apt-get`.
- The agent bootstrap validator ignores the Remi PHP path.
- SELinux labels applied with `chcon` do not persist; `LoadMACProfile` is a
  stub.
- XFS root quota is not enabled, and a `SetQuota` failure only warns.
- No packaged nginx ModSecurity connector, so WAF-enabled domains fail closed.

### Deprioritized (operator 2026-06-15: skip postgres cluster work for now)

- Shared Postgres pool/proxy for HA replicas (pgbouncer/pgpool).
- HA deployment notes for the pooled topology.
- HA Phase D and later (tenant DB host to VIP cutover).

Patroni HA bootstrap F1-F4 is shipped; the pooling layer in front of it is what
is parked.

### Post-release polish

- Webmail Phase 9 finish: i18n string-extraction rollout across all surfaces,
  full accessibility audit, narrow-viewport layout pass.
- Webmail Phase 10: remaining hardening and public-doc completion; MIME/Sieve
  fuzz tests and the webmail threat model are implemented.
- Webmail 8-J scheduled send.
- App template/scaffolding system.
- Wails desktop support for apps.
- Desktop per-connection "accept this self-signed certificate" opt-in. The
  file-manager FTPS and cPanel adapters now verify by default and take an
  `InsecureSkipTLSVerify` flag; the web API passes it through, but the desktop
  connection record and its form do not offer it yet, so a desktop user with a
  self-signed host has no way to opt in.
- Login email verification. Changing the login email needs the current
  password, but core has no mail sender, so the new address is not
  confirmed and the old one is not notified.
- Ending a session, by logout, revoke, or a password or email change,
  invalidates panel tokens issued to apps from it. Standalone app sessions
  using direct service credentials remain outside core revocation.

### DNS cluster phase 2

- Moving an account to another node while the cluster is active, removing a
  nameserver (publisher retirement), TSIG key and transfer pin rotation, and
  replacing a node's address are not built. The panel refuses each with 409
  and names the later feature. A node that never comes back keeps its
  pending zone deletions, and those domains cannot be added again, until
  retirement ships.
- Lab acceptance passed on 2026-11-16 (record and tested limits:
  `docs/archive/dns-cluster-phase2-acceptance.md`). Open from it:
  - "Apply to all zones" over about 2,100 zones takes about 30 minutes,
    and new zones wait until it finishes.
  - A hosting node that reported cluster support but answers with an older
    agent when its first zone is sent holds up the other nameservers'
    updates for about 4 minutes before the panel drops it.
  - The panel accepts a node whose IPv6 address another node already uses.

### CSM integration

- Fleet-wide IP scoring through the central abuse database. The panel no
  longer serves a threat-intel lookup; nothing replaces it yet.

### Validation that cannot run from a dev box

- Git clone/pull/deploy as a tenant on a real node.
- Access-log parsing (visitor analytics) on a live node.
- Webmail Phase 8 burn-in on the validation VMs.
- Dedicated IP addresses: sites, DNS and mail sent from an added address on a
  real node, and a move between two nodes with pools.

## Release readiness

See [the changelog](../CHANGELOG.md) for released versions and [the roadmap](../ROADMAP.md) for outstanding validation work.

## Document map

| Topic | Location |
|-------|----------|
| This status and gap analysis | `docs/STATUS.md` |
| Panel roadmap and remaining work | `ROADMAP.md` |
| Agent status | `../phpanel-server-agent/docs/STATUS.md` |
| Operator guide, architecture, security, DR, release process | `docs/book/` |
| Data model | `docs/core-schema.md` |
| App-to-core API contract | `docs/app-contracts.md` |
| Webmail design specs and plans | `docs/superpowers/specs/`, `docs/superpowers/plans/` |
| Completed-phase handoffs and evidence | `docs/archive/` |
