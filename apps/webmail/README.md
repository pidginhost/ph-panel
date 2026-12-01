# phpanel/apps/webmail

In-house webmail for phpanel. A single Go binary serves the chi/pgx-backed
JMAP-envelope RPC API and the React SPA out of `frontend/dist`. The legacy
Wails desktop entry was removed in Phase 1.

See:

- Spec: `../../docs/superpowers/specs/2026-05-21-webmail-rebuild-phase-1-design.md`
- Plan: `../../docs/superpowers/plans/2026-05-21-webmail-rebuild-phase-1.md`
- Runbook: `docs/phase-1-runbook.md`

## Build

- Backend: `make build-web` (produces `bin/webmail` and the frontend bundle).
- Frontend only: `pnpm --filter @phpanel/webmail-frontend build` from the
  repo root, or `cd frontend && pnpm build`.
- Dev: `make dev-web` runs backend and frontend dev servers in parallel.
- Tests: `make test`. Integration and e2e flows are described in the plan.
- Type generation: `make typegen` refreshes `frontend/src/lib/types.ts`
  from `internal/http/methods` via `tygo`.

## Stack

Go 1.26 + chi + pgx on the backend, React 19 + Vite 8 + Tailwind v4 +
TipTap v3 on the frontend.

## Metrics

The webmail binary exposes Prometheus metrics on `WEBMAIL_METRICS_LISTEN`
(default `:9177`). Empty values are rejected because agent-local webmail
requires the listener so index lag remains visible.
