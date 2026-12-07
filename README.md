# PH Panel

PH Panel is a Go + React shared-hosting control panel. It manages owner,
reseller, and tenant workflows for accounts, domains, DNS, email, databases,
files, cron jobs, runtimes, SSL, backups, node health, and app sessions.

The privileged hosting-server agent lives in the sibling
`ph-panel-agent` repository. The panel and agent communicate over mTLS
using the generated protobuf client in this workspace.

## Repository Layout

```text
core/                 Panel API, admin/reseller/account SPAs, migrations
apps/file-manager/    Tenant file manager, including panel-proxied agent mode
apps/db-manager/      Tenant database manager, including panel-proxied SQL mode
apps/dns-manager/     DNS zone manager for panel and external DNS providers
apps/webmail/         IMAP/SMTP webmail client
core/shared/          Shared frontend components used by the panel SPAs
ui/                   Shared shadcn/Tailwind UI package for apps
pkg/agentclient/      Shared outbound agent gRPC client
pkg/appsdk/           App session/bootstrap helpers
pkg/metrics/          Shared Prometheus HTTP instrumentation
pkg/updater/          Desktop updater helper
deploy/               Deployment bundles and service examples
docs/book/            mdBook operator/developer documentation
```

## Status

The codebase is past scaffold stage. Core auth, plans, accounts, domains, DNS,
mail, database, file, cron, runtime, backup, restore, node bootstrap, fleet
health, events, alerts, and app launch flows are implemented in source. The
full implemented/missing/gaps matrix across the panel and the agent lives in
[docs/STATUS.md](docs/STATUS.md).

The first public OSS release is still gated by the validation and packaging
items tracked in [ROADMAP.md](ROADMAP.md), especially supported-distro evidence
for agent bootstrap, nsjail, cron, and backup/restore.

1.0 supports Debian-family hosts only, for both the panel and the agent.
They make up the 1.0 release matrix:

- Ubuntu 26.04 (primary)
- Ubuntu 24.04
- Debian 13

AlmaLinux 10 and other RHEL-family hosts are not supported in 1.0. The
installers refuse them, and the open RHEL-family gaps are listed in
[docs/book/src/release-process.md](docs/book/src/release-process.md).

## Prerequisites

- Go 1.27.0+
- Node.js 26+
- pnpm 12, pinned through `packageManager` in `package.json`
- PostgreSQL 18 for the panel
- Redis or DragonflyDB for sessions/cache
- Wails v3 CLI (`wails3`, v3.1.0) only when building desktop app shells

## Local Development

From the panel checkout, clone the matching agent revision into the sibling
directory used by the Go workspace. For release builds, check out the same
tag in both repositories.

```bash
git clone https://github.com/pidginhost/ph-panel-agent.git ../phpanel-server-agent
make doctor
./scripts/bootstrap.sh
docker compose -f docker-compose.dev.yml up -d
make dev-core
```

The account server runs on `http://localhost:7979`, and the admin server runs
on `http://localhost:7980`. In dev mode, the admin SPA runs on
`http://localhost:5173` and the account SPA runs on `http://localhost:5178`.

No users are seeded. Migrations never create a login: an install that
shipped one would put the same published password on every deployment.

Create the owner explicitly, with a password you supply on stdin (a
`--password` flag also works, but puts the password in the process list):

```sh
openssl rand -base64 24 | tee /dev/stderr | phpanelctl create-owner --email you@example.com --username admin --password-stdin
```

`deploy/bare-vm/install.sh` does this for you and writes the generated
password to `/etc/phpanel/secrets.env` (mode 0600). Resellers and accounts
are created from the admin panel or the admin API.

## Apps

Each app can run as a standalone web server and most also have a Wails desktop
entrypoint.

```bash
cd apps/file-manager
make dev-web
make test
```

Production tenant launches normally use panel-issued app sessions. For
file-manager and db-manager, those sessions use `protocol=agent`, so app
operations go through the panel's account proxy and then to the tenant's agent
over mTLS. The app process does not need direct host credentials.

See the app-specific READMEs for implemented backend modes:

- [File Manager](apps/file-manager/README.md)
- [DB Manager](apps/db-manager/README.md)
- [DNS Manager](apps/dns-manager/README.md)
- [Webmail](apps/webmail/README.md)

## Common Commands

| Command | Description |
|---|---|
| `make doctor` | Check required local tools and versions. |
| `make install` | Install workspace dependencies and Go modules. |
| `make dev-core` | Run the panel backend and frontend. |
| `make build` | Build workspace frontends and panel web assets. |
| `make lint` | Run configured lint targets. |
| `make test` | Run configured test targets. |

Focused checks used often during development:

```bash
cd core && go test ./internal/api/admin ./internal/service ./internal/repo
pnpm --filter @phpanel/core-admin build
pnpm --filter @phpanel/core-account build
mdbook build docs/book
```

## Documentation

- [Implementation Status and Gap Analysis](docs/STATUS.md)
- [Roadmap](ROADMAP.md)
- [Operator Guide](docs/book/src/operator-guide.md)
- [Panel to Agent Contract](docs/book/src/panel-agent-contract.md)
- [Security](docs/book/src/security.md)
- [Threat Model](docs/book/src/threat-model.md)
- [phpanelctl CLI](docs/book/src/phpanelctl.md)
- [Release Process](docs/book/src/release-process.md)
- [Public CI Reference](docs/book/src/public-ci.md)
- [Contributing](CONTRIBUTING.md)

The agent has its own mdBook in the sibling repository. Runtime template,
bootstrap, provisioning, nsjail, backup/restore, and gRPC service details live
there.

## Deployment

Bare-VM deployment examples live under [deploy/bare-vm](deploy/bare-vm/).
Kubernetes and monitoring scaffolding live under `deploy/`, but the first OSS
release target is the single-panel, multi-node bare-VM deployment.

## License

AGPL-3.0-or-later. Copyright PidginHost. See [LICENSE](LICENSE).

Running unmodified PH Panel, including commercially as a hosting control plane,
has no source-disclosure obligation. Redistributing PH Panel or running a
modified version that users interact with over a network triggers AGPL section
13's source-availability requirement for that modified version.
