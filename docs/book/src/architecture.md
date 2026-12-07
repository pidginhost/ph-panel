# Architecture

PH Panel is a Go + React monorepo. The panel itself (`core/`) is the control plane; every hosting server runs the companion agent (`phpanel-agent`, from the `ph-panel-agent` repo). Agents talk back to the panel over gRPC + mTLS.

## System diagram

```text
                 owner / reseller / tenant browsers
                              |
                              v
                    +--------------------+
                    | PH Panel core HTTP |
                    | admin/account APIs |
                    +---------+----------+
                              |
         +--------------------+--------------------+
         |                                         |
         v                                         v
  +--------------+                         +----------------+
  | PostgreSQL   |                         | Redis/Dragonfly |
  | durable state|                         | sessions/cache  |
  +--------------+                         +----------------+
         |
         | desired state, bootstrap certs, audit rows
         v
  +----------------------------------------------------------+
  | PH Panel core gRPC                                       |
  | - ControlService receives heartbeat/events from agents   |
  | - agentclient dials Provisioning/Files/DB/Mail services  |
  +---------------------+-------------------+----------------+
                        | mTLS              | mTLS
                        v                   v
              +----------------+   +----------------+
              | Agent node A   |   | Agent node B   |
              | nginx/php/mail |   | dns/db/runtime |
              +----------------+   +----------------+
```

## Top-level layout

```
ph-panel/
├── core/               Panel backend, admin + account frontends, phpanelctl CLI
├── apps/
│   ├── db-manager/     Standalone database manager        (web and desktop)
│   ├── file-manager/   Standalone file manager            (web and desktop)
│   ├── dns-manager/    Standalone DNS zone manager        (web and desktop)
│   ├── webmail/        Standalone webmail client           (web and PWA)
│   └── _template/      Scaffold for future apps
├── ui/                 Shared React component library
├── pkg/
│   ├── agentclient/    Shared outbound agent gRPC client
│   ├── appsdk/         Shared standalone-app HTTP helpers
│   ├── metrics/        Shared Prometheus HTTP instrumentation
│   └── updater/        Shared desktop update package
├── docs/               Planning + mdBook sources
├── deploy/             Combined Docker image, Helm chart
└── scripts/            Repo bootstrap and doctor scripts
```

## Core responsibilities

`core/` owns everything panel-level:

- Authentication, sessions, credential vault, account metadata, quotas.
- Module registry, cross-app preferences.
- Panel ↔ agent mTLS: CA, bootstrap, `agentclient` (outbound to agents), `grpcsrv` (inbound from agents).
- Operator CLI (`phpanelctl`).
- Admin and account web UIs (React + Vite in `core/admin` and `core/account`).

## App boundary

The database, file and DNS managers accept a signed form launch from core. For panel-hosted resources, the file and database managers call the account agent proxy, and the DNS manager calls the account DNS API. The Wails desktop apps open their configured backends through Go services.

Webmail runs as a separate web service with mailbox login, its own session API and an installable React app. See [Webmail](webmail.md).

Apps integrate with core over the documented HTTP interfaces. Keep core Go packages out of app imports. See [App Contracts](https://github.com/pidginhost/ph-panel/blob/main/docs/app-contracts.md).

## Panel ↔ Agent channel

The panel is the control plane; each agent is a dumb executor of desired state.

- **Agent → Panel** (`ControlService`): `Heartbeat` (with host load), `ReportEvents` (cert lifecycle, drift, remediation). Panel gates mutations behind heartbeat freshness: a write aimed at a node whose last heartbeat is older than `PHPANEL_HEARTBEAT_STALE_AFTER` gets `503`. On the admin and reseller APIs that is a write to `/accounts/{id}/...` or one naming a `node_id` in its body; on the account API, any tenant write. Impersonation and the reseller's per-account app settings write no node and stay available during an outage.
- **Panel → Agent** (`ProvisioningService`): `SyncState` (bulk reconcile), `ApplyChange` (targeted mutations with `operation_id` idempotency), `ListResources` (orphan scan).
- **Panel → Agent** (`BootstrapService`, one-time): `Initiate` (agent returns a CSR), `Finalize` (panel delivers the signed agent cert + CA cert).

All traffic is mTLS after bootstrap. Before bootstrap, the panel dials the agent's self-signed bootstrap cert with `InsecureSkipVerify`; mutual authentication is bootstrapped by the pre-shared bootstrap token plus the agent's pinned CA fingerprint.

See the [agent repo's control-channel docs](https://github.com/pidginhost/ph-panel-agent/blob/main/docs/book/src/control-channel.md) for the full wire-level behaviour.

## PKI layout

- **Root CA** — one per panel deployment. Generated once at first startup under a Postgres advisory lock. Private key AES-256-GCM encrypted at rest. 10-year validity.
- **Panel leaf cert** — signed by the root. Used as both a client cert (outbound to agents) and a server cert (inbound on `ControlService`). 1-year validity, auto-rotated when within a 3-month renewal window.
- **Agent certs** — signed by the same root during CLI or admin UI bootstrap. CN is the node UUID so the panel's mTLS interceptor can extract identity from the client cert. 1-year validity; agents renew through the panel `ControlService` before expiry.

## Runtime services

- **Postgres** — persistent relational store. Migrations in `core/migrations/` embedded into the binary via `embed`.
- **Redis or DragonflyDB** — session cache.
- **chi/v5** — router.
- **gRPC** — the panel hosts `ControlService`; it's a client of `ProvisioningService` and `BootstrapService` on each agent.

## Observability

- Structured logging via `log/slog`. `PHPANEL_LOG_LEVEL` controls verbosity.
- Prometheus-style metrics are exposed on the panel metrics listener.
- OTLP tracing can be enabled with `PHPANEL_OTLP_ENDPOINT`; HTTP and
  control-plane gRPC requests create server spans. Use
  `PHPANEL_OTLP_INSECURE=true` only on a trusted collector network.
- gRPC requests are also logged via an interceptor in `grpcsrv`. A
  recovery interceptor turns a handler panic into an `Internal` status
  and logs its call stack, so one failing RPC cannot stop the panel.

## Intentionally open

- Desktop signing / updater model for `apps/*/cmd/desktop/`.
