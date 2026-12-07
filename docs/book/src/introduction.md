# Introduction

PH Panel is a self-hosted control panel for web, mail, DNS, and database services. It is the companion control plane to [`ph-panel-agent`](https://github.com/pidginhost/ph-panel-agent), which runs on every hosting server and applies the desired state the panel computes.

## What this repo contains

- **`core/`** — the panel itself: Go backend (chi router, Postgres, Redis), React admin and account frontends, and the operator CLI (`phpanelctl`).
- **`apps/*`** — standalone products the panel integrates with: db-manager, dns-manager, file-manager, webmail. The three managers also have Wails desktop builds. Webmail ships as an installable web app.
- **`ui/`** — shared React component library consumed by core and by each app frontend.
- **`pkg/*`** — shared Go infrastructure such as agent gRPC clients, app helpers, metrics, and desktop updates.
- **`deploy/`** — monorepo-wide deploy artifacts (combined Docker image, Helm chart).

## What lives elsewhere

- The hosting-server agent binary and its detailed runtime documentation are in a [sibling repo](https://github.com/pidginhost/ph-panel-agent). The panel links against its generated protobuf types via a Go workspace; the monorepo developer experience assumes both repos are checked out side-by-side.
- The full panel ↔ agent gRPC contract (`agent.v1.*`, `panel.v1.*`) is defined in the agent repo's `api/proto/` tree.

## Reading order

New to PH Panel?

1. Start with [Getting Started](getting-started.md) for local install and first run.
2. [Architecture](architecture.md) for the panel's moving parts and the core ↔ app boundary.
3. [Operator Guide](operator-guide.md) walks you through onboarding a hosting server with `phpanelctl`.
4. [Security](security.md) covers the PKI, bootstrap, and secrets-at-rest story.

Working on the code? Jump to [Development](development.md).
