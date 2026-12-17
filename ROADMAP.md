# PH Panel Roadmap

This roadmap covers the panel (`ph-panel`) and the server agent
(`ph-panel-agent`). The companion agent-only roadmap lives in
`../phpanel-server-agent/ROADMAP.md`. For the full implemented/missing/gaps
matrix across both repos see `docs/STATUS.md`.

Last updated: 2026-10-06.

## Release goal

PH Panel should be releasable as an OSS, self-hostable shared-hosting control
panel that can replace cPanel for the common single-panel, multi-node bare-VM
deployment:

- owner, reseller, and tenant roles
- account, domain, DNS, email, database, files, webmail, cron, SSL, runtime,
  backup, restore, and usage-management workflows
- mTLS panel/agent control plane with drift repair and auditability
- repeatable install, upgrade, rollback, and recovery story
- public documentation, license clarity, security policy, and CI gates

## Current implementation snapshot

The full feature matrix lives in `docs/STATUS.md`. In brief, these surfaces are
implemented in source:

- Core auth: JWT login/refresh/logout, sessions, 2FA, API tokens with scopes
  and IP checks, whitelabel, audit logs, security headers, key rotation.
- Admin/reseller/account panels: plans, accounts, resellers, nodes, domains,
  DNS, email, forwarders, databases, app connections, runtimes, profile,
  settings.
- Panel/agent contract: mTLS bootstrap, CA-managed certs, heartbeat, events,
  cert renewal, `ApplyChange`, `SyncState`, `ListResources`, `GetResource`,
  fleet/runtime/backup config pushes, agent update pins.
- Provisioned hosting: tenant lifecycle, nginx vhosts, ACME and custom SSL,
  Knot DNS with DNSSEC, MariaDB/PostgreSQL, Postfix/Dovecot/OpenDKIM/rspamd
  mail, PHP/Python/Node/static runtimes, PHP INI, usage reporting, WordPress.
- Tenant tooling: file manager, db manager, dns manager, error pages, protected
  directories, site controls (hotlink, IP rules, index), git version control,
  visitor analytics.
- Fleet ops: bootstrap/install, provider-backed provisioning, placement, health,
  event feed, orphan handling, alerts, webhooks, update pinning, dashboards.
- Backups: panel catalog/UI, scheduler, retention sweep, agent restic,
  backup/restore/forget, granular restore.
- PostgreSQL HA bootstrap (etcd, Patroni, HAProxy + keepalived VIP).
- cPanel migration: the archive importer CLI (dry-run, provision, data
  transfer) and the live-account import wizard for owners and resellers.

## Release validation status

1.0 ships on Debian-family hosts only. The 1.0 matrix (Ubuntu 26.04 primary,
Ubuntu 24.04, and Debian 13) passed every collector row on 2026-11-12 against
v1.0.0-rc.3, each on a fresh rc.3 panel host plus a second agent node. The
matrix in `docs/book/src/release-process.md` links the summaries. AlmaLinux 10 is out of the 1.0 matrix until the
RHEL-family gaps listed there close. The installers refuse non-apt hosts.

The matrix is operator-run on real nodes
(`scripts/collect-release-evidence.sh`, `scripts/run-release-evidence-matrix.sh`).
See the validation plan at the end of this file.

## Open after 2026-10 audit

Left open once the 2026-10-06 audit fixes land. Named here rather than
half-built:

- Runtime socket redirect: nginx follows a tenant-owned socket name, so a
  tenant can point its vhost at another tenant's pool. The real fix hands
  root-owned listening sockets to each runtime as file descriptors (php-fpm
  `FPM_SOCKETS`, nsjail fd passing). The distro php-fpm stopgap is on `main`.
- Tenant listeners: the per-uid nftables input-chain rule never matches,
  because `meta skuid` is unset on new inbound connections. Tenants can run
  public listeners.
- DNS clustering: moving accounts between nodes while the cluster is active
  (transfer barriers and per-zone ownership generations), publisher
  retirement, TSIG and pin rotation, and staged address replacement are not
  built. The panel refuses those operations with 409 until they are.
  Retirement must also release a dead node's pending zone deletions, which
  stay pending and block re-adding those domains until then.
- Webmail background push: nothing watches a mailbox while no tab is open, so
  WebPush does not fire for new mail.
- Webmail outbound iMIP: the calendar sends no invites or cancellations; only
  RSVP replies go out.
- Account email change: the new address is not verified, because core has no
  mail sender.
- Agent updates: no signed agent package repo or `versions.json` is
  published, so version pins do not converge, and `TriggerUpdate` has no
  caller.
- PrestaShop 9 app seed: needs a verified release checksum.
- Netguard for apps: move `core/internal/netguard` to `pkg/` so the apps stop
  carrying their own address blocklists.
- cPanel migration: read the archive in one pass on the node, not once per
  document root, database and mailbox.
- WAF on RHEL (phase 2), and RHEL/AlmaLinux support in general. 1.0 ships
  Debian-family only.
- nsjail: the local patches still need verification on a live jail.
- Tenant commands: drop `sudo` for a direct credential drop in `tenantcmd`.
- Decision: a plan CPU limit of 0 means no CPU cap now that the nsjail time
  limit is off. Pick an agent default or require a limit.

## Strong production cargo

Production-credible features beyond the release-gate minimum, all shipped:

- cPanel import path (home files, MySQL dumps, mailboxes, DNS zones, catch-all
  forwarders, redirects).
- DNS operations: stored per-copy zone health with alerts, zone drill-downs,
  secondary to primary promotion, and the full Knot DNSSEC lifecycle
  (status/DS display, enable/disable signing, KSK/ZSK rollover, parent DS
  submission).
- Database UX: tenant-managed DB users, same-engine grants, password rotation,
  plan limits, one-shot credentials, SQL dump export/import through the agent,
  slow-query view.
- Email UX: per-domain mail routing, mail DNS automation (autoconfig/
  autodiscover, RFC 6186/6764 SRV, MTA-STS), autoresponders and filters as
  managed Sieve, mailbox password reset, Maildir import/export, catch-all
  forwarders.
- Website tooling: document-root choice, park domains, docroot edit, HTTP
  redirects, WordPress update-after-backup, plugin/theme inventory.
- Quotas and enforcement: per-IP rate limit, 80/95% disk/bandwidth warnings,
  auto-suspend on bandwidth exceed, plan upgrade/downgrade.
- Observability: OTLP tracing on panel HTTP, control-plane gRPC, and agent gRPC;
  backup/restore progress; account migration phase tracking; daily reports.

## cPanel account import

The operator-driven import of a live cPanel account, alongside the existing
archive importer. The panel drives the source's UAPI, the destination node
pulls the backup over FTPS and applies it, and the job survives a panel
restart under a lease. Design and plans are in
`docs/superpowers/specs/2026-09-04-cpanel-migration-design.md` and
`docs/superpowers/plans/2026-09-05-cpanel-migration-plan-*.md`.

The wizard is shared by the owner and reseller panels, and both source kinds
work: a live cPanel host reached with a per-account API token, and an archive
the operator uploads.

### Deliberately not built

Named here rather than half-built:

- **Importing multi-destination forwarders.** Destination lists are skipped
  with warnings until the migration flow requires destination-aware agents.
  Normal panel forwarders support separate source/destination rows.
- **Delta re-sync for cutover.** A second run redoes the data transfer
  wholesale; there is no incremental pass to catch what changed while the
  first one ran.
- **WHM root bulk migration and account discovery.** One account per job. There
  is no sweep of a whole source server and no root-level credential path.
- **`imapsync` for live external mailboxes.** Mail moves as the Maildir the
  archive holds, so anything delivered after the backup was taken is not
  carried over.
- **Migrating from a cPanel host that is already offline**, beyond the archive
  case. If the host is unreachable and no cpmove archive exists, there is
  nothing to import from.

### Deployment requirement: passive FTP egress on the destination node

The archive fetch is an FTPS pull, so the destination node opens a second,
outbound connection to a high port the source picks per transfer. A node whose
firewall allows only the FTP control port refuses it, and the migration fails
in `staging` with a refused connection to a port nobody configured. Connection
tracking cannot rescue it: the helper learns the data port from the server's
cleartext reply, and FTPS encrypts it.

CSM-protected nodes do not permit this by default -- its egress allowlist is
written for a host that serves FTP rather than one that pulls from it. The node
needs the source's passive range permitted outbound, scoped to that source.

### Verified against a live cPanel

Both outstanding third-party contracts were confirmed on 2026-09-08 against a
real cPanel account:

- `Features::has_feature` answers in the numeric `data`, with `status` 1 either
  way. A success carrying no number means the account does not have the
  feature. The client previously read that as enabled, which let a source that
  could not build a backup pass validation and fail later with no archive.
- `Fileman::list_files` with `dir=.` lists the account home. For an
  account-scoped token `dir=/` resolves there too, so `/` is not the filesystem
  root in this context.

## Webmail

In-house webmail (`apps/webmail`): React 19 + Vite + Tailwind + TypeScript
frontend, Go backend, Postfix + Dovecot + rspamd mail backend, agent-backed
CalDAV/CardDAV facades. REST API with a JMAP-envelope shape. License AGPL-3.0.
Built in-house (not a packaged Stalwart stack) because per-mailbox and per-user
restore granularity follows the Maildir layout and the existing restic flow.

Design specs and implementation plans for each phase live under
`docs/superpowers/specs/` and `docs/superpowers/plans/`. Completed-phase
handoffs are in `docs/archive/`. Phase status:

| Phase | Scope | Status |
|-------|-------|--------|
| 1 | Core mail UI refactor, server threading (JWZ), drafts, rich composer (TipTap), keyboard shortcuts, PWA shell | DELIVERED |
| 2a | Search and JMAP-shape filter operators, saved searches, faceted UI, fts-flatcurve with plain-SEARCH fallback, threaded results | DELIVERED |
| 2b | Sieve filter UI (delivered as 8-K) | DELIVERED |
| 3 | Push and live state: SSE, IMAP IDLE broker, WebPush (RFC 8291), DeliveryHub fan-out, service-worker push. No background push: IDLE runs only while a tab is open | PARTIAL |
| 4 | Calendar: CalDAV facade, RRULE expansion, FullCalendar grid, inbound iMIP REQUEST with RSVP REPLY. No outbound invites or CANCEL | PARTIAL |
| 5 | Contacts: CardDAV facade, vCard 3.0 to 4.0 normalise, recipient-history learning, composer combobox | DELIVERED |
| 6 | Storage locality: tenant DAV bodies, drafts, recipient history, and mail on the agent home; granular restore | DELIVERED |
| 7 | S/MIME and OpenPGP sign/encrypt (incl. server-side PGP/MIME RFC 3156), templates, MDN receipts, scheduled-send queue/worker primitives | PARTIAL |
| 8 | UX parity: dark mode, theme manifest, quick-reply, contacts over agent CardDAV, iMIP RSVP, mail actions, folder mgmt, server-side drafts | PARTIAL |
| 9 | Mobile, accessibility (WCAG 2.1 AA), i18n (EN + RO) | PARTIAL |
| 10 | Hardening (fuzz MIME/Sieve), threat model, public docs | PARTIAL |

### Webmail remaining work

- Phase 8: operator-driven burn-in on the validation VMs (Phase 7 crypto paths,
  fts-flatcurve on Dovecot 2.4, web push, search, calendar/contacts/filters);
  runbook `apps/webmail/docs/phase-8-h-burn-in.md`.
- 8-J scheduled send: DEFERRED. The domain primitives exist
  (`internal/domain/scheduledsend`); what is missing is dispatch-time delivery
  without a user session, row crypto, worker wiring in `cmd/server`, and the
  schedule RPCs/UI. Needs a security review of the dispatch-time credential
  model before any code lands.
- Phase 9 finish: per-feature i18n string extraction, full accessibility audit,
  narrow-viewport inbox layout pass.
- Phase 10: remaining hardening and public-doc completion; MIME/Sieve fuzz
  tests and the webmail threat model are implemented.

### Webmail phase scope estimate

| Phase | Solo months (estimate) |
|-------|------------------------|
| 1 | 2-3 |
| 2 | 1-2 |
| 3 | 1 |
| 4 | 3-4 |
| 5 | 1-2 |
| 6 | 1-2 |
| 7 | 1-2 |
| 8 | 3-5 |
| 9 | 2-3 |
| 10 | 2-3 |
| Total | 16-24 months solo |

A small team (2-3 engineers) cuts this to 7-10 months calendar time if phases 2,
3, and 4 are parallelised.

### Open decisions

- Search indexer: settled on Dovecot fts-flatcurve (bundled in CE 2.4+),
  provisioned version-gated by the agent. Solr stays a future option only if
  flatcurve does not scale on the largest mailboxes.
- WebPush relay: self-hosted VAPID-only (web/PWA) is the supported path. Native
  mobile push (APNs/FCM relay) is deferred to the Phase 9 mobile-push follow-up.

## Deprioritized

Operator decision 2026-06-15: skip PostgreSQL cluster pooling work for now. The
Patroni HA bootstrap (F1-F4) is shipped; parked in front of it are the shared
Postgres pool/proxy (pgbouncer/pgpool), the pooled-topology HA deployment notes,
and HA Phase D and later (tenant DB host to VIP cutover).

## Static hosting follow-up

- Pilot the dedicated static profile with the paired release on a clean
  host. Measure capacity separately and verify DNS, TLS, backups and moves.
- Complete the portal service API and billing lifecycle before public sales.

- Validate the static vhost, file worker and HTTP-01 on RHEL-family nodes.
- Extend versioned hosting to subdomains.
- Support importing `_redirects` and `_headers` rules. Today only `pidgin.toml`
  supplies archive rules.

## Developer access (deferred)

Operator decision 2026-12-17: defer every stage. Today developers deploy
over HTTPS with a `files:write` token, through static site deploys or git,
as the book's Developer access page describes. When this resumes, in order:

1. Developer tools page (composer, wp-cli, artisan, drush) run in a one-shot
   nsjail runner, a `git:deploy` scope, private-repository HTTPS credentials
   and post-deploy tasks.
2. Browser terminal on that runner behind a plan feature, off by default,
   with a TOTP step-up, a stored transcript and cgroup kill on close.
3. Agent-embedded SFTP with short-lived panel-issued SSH certificates, only
   if customers ask for IDE sync.

Rejected: SFTPGo, an OpenSSH chroot SFTP instance, a jailed SSH shell, and a
WebDAV gateway.

## Validation plan

Before tagging a public release, CI or documented release validation should
cover:

- bare-VM install on Ubuntu 26.04, Ubuntu 24.04, and Debian 13
- agent `--validate-bootstrap` pass on each supported distro
- panel plus at least two agent nodes with mTLS bootstrap
- account create/update/suspend/activate/terminate
- domain, DNS zone and record lifecycle, ACME, custom SSL, certificate renewal
- mail receive/send/webmail/DKIM/SPF/DMARC and mailbox usage
- MariaDB and PostgreSQL create/delete plus db-manager app access
- file-manager app access through the agent backend
- cron execution under the tenant user plus suspend/delete cleanup
- nsjail isolation e2e on each supported distro
- WAF blocking, disk quota on ZFS and on ext4/XFS, eBPF I/O throttle and tenant
  cgroups, live nginx serving, the PostgreSQL provisioner, and the cPanel and
  cluster import privilege drop
- backup, restore, forget, and retention against MinIO/S3
- runtime add/edit/delete/scope plus tenant runtime switching
- node outage write-gate behavior and orphan adoption/delete
- reconciler drift repair and orphan inventory output
- update pinning and rollback behavior
