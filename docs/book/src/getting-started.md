# Getting Started

This page walks through a local development install. Production deploys via Docker and Helm are documented separately; the Helm chart is currently in development (see [ROADMAP](https://github.com/pidginhost/ph-panel/blob/main/ROADMAP.md)).

## Prerequisites

- Go 1.27.0 or newer.
- Node.js 26 and pnpm 12. Use the exact pnpm version listed in the root `package.json`.
- Docker (for local Postgres + Redis via Docker Compose).
- A clone of the `ph-panel-agent` repo next to this one, in a directory named `phpanel-server-agent`. The panel imports generated protobuf types from it through `go.work`:

```bash
cd /path/to/workspace
git clone https://github.com/pidginhost/ph-panel.git
git clone https://github.com/pidginhost/ph-panel-agent.git phpanel-server-agent
```

## Bring up the backing services

```bash
cd ph-panel
docker compose -f docker-compose.dev.yml up -d
```

This starts Postgres 18 on `localhost:15432` and Redis on `localhost:16380`.

## Configure environment

The backend reads environment variables directly — no config file is needed for dev. Set at minimum:

```bash
export JWT_SECRET="$(openssl rand -hex 32)"
export ENCRYPTION_KEY="$(openssl rand -hex 32)"  # 32 bytes, hex — required for PKI
export DATABASE_URL="postgres://phpanel:phpanel@localhost:15432/phpanel?sslmode=disable"
export REDIS_URL="redis://localhost:16380/0"
```

If `JWT_SECRET` is unset, the panel falls back to a built-in development
secret and refuses to start, since that secret is public. For a throwaway
local run you can opt into it with `PHPANEL_DEV_MODE=1` (the core and app
dev targets already do); never set this in production. Set a real
`JWT_SECRET` there.

Optional OTLP tracing is enabled by setting `PHPANEL_OTLP_ENDPOINT`
(for example `http://collector:4317`). Set
`PHPANEL_OTLP_INSECURE=true` only when the collector is on a trusted
network.

## Install tools and build

```bash
pnpm install --frozen-lockfile
cd core
make tools    # installs pinned golangci-lint, gosec, govulncheck, goimports
make build    # compiles bin/phpanel + bin/phpanelctl + admin/account SPA assets
```

## Run the dev stack

```bash
make dev      # backend + admin/account SPAs in parallel
```

The backend runs migrations on every start, so the PKI root CA is generated on first boot (once per fresh database). After that, `phpanelctl info` prints the fingerprint:

```bash
./bin/phpanelctl info
# CA fingerprint : sha256:7c4f...ae2b
# CA not-after   : 2036-04-21T10:55:00Z
# CA subject     : PHPanel Root CA
```

## Next steps

- Add a hosting node and register an agent: [Operator Guide](operator-guide.md).
- Understand the component boundaries: [Architecture](architecture.md).
- Read the discipline rules before your first commit: [Development](development.md).
