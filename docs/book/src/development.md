# Development

How to work on PH Panel itself. This page assumes you've read [Getting Started](getting-started.md) and can run `make dev` locally.

## Source of truth

[`AGENTS.md`](https://github.com/pidginhost/ph-panel/blob/main/AGENTS.md) in the repo root is the canonical document for engineering rules, code style, commit format, review discipline, and refusal conditions. Read it at the start of every task. Nothing on this page contradicts `AGENTS.md`; everything below is operational detail.

## Workflow

```bash
# Edit code, write tests first.
make fmt        # gofmt + goimports
make ci         # lint -> test (including smoke-script harnesses) -> build
git commit -s -m "feat(scope): ..."
git push
```

`make ci` is the pre-push gate. CI runs the same targets against a clean checkout plus the sibling agent repo.

## Repo layout cheat sheet

- `cmd/phpanel/` — panel binary entrypoint (HTTP + gRPC wiring).
- `cmd/phpanelctl/` — operator CLI.
- `internal/api/` — chi handlers, grouped by role (`admin/`, `reseller/`, `account/`).
- `internal/ca/` — root CA + panel leaf cert management.
- `internal/bootstrap/` — panel side of the agent mTLS handshake.
- `pkg/agentclient/` — outbound gRPC to agents.
- `pkg/metrics/` — shared Prometheus handler and HTTP middleware.
- `internal/grpcsrv/` — inbound gRPC server wrapper.
- `internal/control/` — `ControlService` handlers (heartbeat, events).
- `internal/repo/` — database repositories. Each has both unit- and integration-level tests; the latter skip under `-short`.
- `internal/models/` — DB row structs. No methods; keep these dumb.
- `internal/config/` — env-driven config.
- `internal/crypto/` — AES-256-GCM helpers used by `repo.PKIRepo`, `app_connections`, etc.

## Testing

```bash
make test                          # short — skips DB-integration tests
go test -race ./internal/repo/...  # full — needs Postgres up
go test -race -run TestFooBar ./internal/ca/
```

### Unit test conventions

- Use `testify/assert` + `testify/require`.
- Table-driven for multi-branch logic.
- Fakes at the package boundary: `ca.PKIRepo`, `bootstrap.NodeRepo` / `TokenRepo` / `Dialer`, `agentclient.Dialer`. No real gRPC servers in unit tests — use those.

### Integration test conventions

- Guard every DB-integration test with `if testing.Short() { t.Skip(...) }`.
- Use the shared `openTestDB(t)` / `createTestNode(t, db)` helpers.
- Clean up after yourself. Cascading deletes on `nodes` cover most of it.

### TDD for security-sensitive code

Before fixing a CVE-shaped bug: write the failing test that demonstrates the flaw. That test stays in the suite after the fix as a regression guard.

## Database migrations

```bash
ls core/migrations/
```

Migrations are numbered `NNNNNN_name.up.sql` / `.down.sql`. The panel binary applies all pending migrations on startup. Do not rewrite a merged migration — add a new one.

## API routes

The [API Reference](api-reference.md) and its OpenAPI document,
`docs/book/src/api/openapi.json`, are generated from the router. After
adding, removing or moving a route, or changing a handler's doc comment or
an account route's token policy, run:

```bash
cd core && make apiref
```

and commit both files. `TestAPIReferenceUpToDate` fails in CI until they
match the router. A route mounted outside every known surface fails the
generator; add its caller and credential to `Surfaces` in
`core/internal/api/apiref/apiref.go`. The first sentence of a handler's doc
comment becomes its summary.

## Protobuf

Proto definitions live in the sibling repo (`phpanel-server-agent/api/proto/`). The panel imports the generated Go types from there via `go.work`. Changes flow:

1. Edit `.proto` in the agent repo.
2. Run `make proto` in the agent repo.
3. Commit the generated code in the agent repo.
4. In the panel repo, go.work picks up the new types — no local regeneration needed.

## CI topology

On main and `v*` release tags, the root GitLab pipeline runs the shared checks and triggers all five component pipelines. A newer commit does not cancel an earlier main pipeline. Merge requests select component pipelines by changed paths.

Core's pipeline clones `phpanel-server-agent` into `../phpanel-server-agent` via `CI_JOB_TOKEN` before any Go command, so `go.work` resolves. The combined Dockerfile does the same trick inside the build context. If you see errors like `open ../../phpanel-server-agent/go.mod: no such file`, the sibling clone failed — check the allowlist on the agent project.

## Glab quick reference

```bash
glab ci list --repo pidginhost/phpanel/phpanel | head
glab api projects/<PANEL_PROJECT_ID>/pipelines/<ID>/bridges
glab api projects/<PANEL_PROJECT_ID>/pipelines/<CHILD_ID>/jobs
glab ci trace <JOB_ID>
glab variable list --repo pidginhost/phpanel/phpanel
```

Use your fork or hosting group's project IDs. The panel CI needs read access to
the sibling agent repository so `go.work` can resolve generated protobuf types.

## When you need to do something `AGENTS.md` doesn't cover

Stop and ask. The rules encoded there are there because past decisions cost us something. Carving exceptions without discussion has the same cost, silently.
