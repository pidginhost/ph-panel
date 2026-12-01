# AGENTS.md

Canonical architecture and agent guidance for the PHPanel repository.

This file is the source of truth for AI coding agents working in this repo. Keep it short, current, and operational. If other agent-specific files exist (e.g. `CLAUDE.md`), they should point back to this file unless they need a tiny compatibility note.

## Project Status

PHPanel is a hosting control panel built as a Go + React monorepo.

Current reality:
- The repository has a working `core/`, four standalone apps, shared UI packaging, local scripts, and CI gates.
- Panel↔Agent contract surfaces (heartbeat, events, cert renewal, `ApplyChange`, `SyncState`, orphan reconciliation, and mTLS bootstrap) ship end-to-end.
- The active first-release gaps are release-evidence runs against the supported distro matrix; see [`ROADMAP.md`](ROADMAP.md).

Working rule:
- Treat the repo as release-hardening. Cross-component changes should preserve the documented contracts or update the docs/tests in the same patch.
- Do not assume a documented target architecture is already implemented. Read the code.

## Target Architecture

Repository layout:

```text
phpanel/
├── core/               Central panel application
├── apps/
│   ├── db-manager/     Standalone database manager        (full proxy)
│   ├── file-manager/   Standalone file manager            (full proxy)
│   ├── dns-manager/    Standalone DNS zone manager        (full proxy)
│   ├── webmail/        Standalone webmail client           (direct-only)
│   └── _template/      Scaffold for future apps
├── ui/                 Shared React component library
├── pkg/
│   ├── agentclient/    Shared outbound agent gRPC client
│   ├── appsdk/         Shared standalone-app HTTP helpers
│   ├── metrics/        Shared Prometheus HTTP instrumentation
│   └── updater/        Shared desktop update package
├── docs/               Planning and reference docs
└── scripts/            Repo bootstrap and doctor scripts
```

Planned component boundaries:
- `core/` owns authentication, sessions, credential vault, account metadata, quotas, module registry, and cross-app preferences. Core does not understand domain protocols (MySQL, SFTP, IMAP, DNS).
- `apps/*` are standalone products that can run in web mode or desktop mode. Each app owns its domain adapter (the component that talks to the actual service).
- `ui/` provides shared presentation primitives and theme infrastructure, not app-specific business logic.
- `pkg/*` is shared infrastructure, not product-facing app logic.

Hard boundary:
- Standalone apps must not import `core/` packages directly.
- Integration between `core/` and apps happens through explicit HTTP/API contracts and session bootstrapping.
- The full contract specification lives in [`docs/app-contracts.md`](docs/app-contracts.md).

### App Types

Apps fall into two types based on desktop-via-core capability:

**Full proxy apps** (db-manager, file-manager, dns-manager):
- Web mode: credentials from core session bootstrap, app server uses DirectAdapter.
- Desktop standalone: user provides full connection details, Wails app uses DirectAdapter.
- Desktop via core: user provides core account + password, Wails app uses HTTPAdapter over HTTPS to core, which routes to the app server.

**Direct-only apps** (webmail):
- Web mode: credentials from core session bootstrap, app server uses DirectAdapter.
- Desktop standalone: user provides full connection details (IMAP/SMTP), Wails app uses DirectAdapter.
- No desktop-via-core mode. No HTTPAdapter.

## Runtime Model

### Core
- Go backend with chi router.
- Two React SPAs: the admin panel in `core/admin` and the account panel in `core/account` (shared code in `core/shared`). Served at `/admin` and the account root respectively.
- PostgreSQL-backed once schema and migrations are defined.
- Redis or DragonflyDB available for cache/session support if needed.

### Standalone apps
- Two entry points:
  - `cmd/server/` for web deployment
  - `main.go` at the module root for Wails desktop builds, so it can embed `frontend/dist`
- Shared app logic belongs in `internal/`.
- Web and desktop modes should share domain logic where possible; only transport/runtime concerns should differ.
- Each app defines a domain adapter interface in `internal/adapter/` with a DirectAdapter implementation that talks to the actual service (MySQL driver, SFTP client, IMAP library, DNS API client).

### Adapter architecture
- **DirectAdapter**: uses the actual service driver. Used by the app server always, and by desktop in standalone mode.
- **HTTPAdapter**: HTTPS client that calls the app server's API through core. Used by desktop in via-core mode. Only exists for full proxy apps.
- The app server's API is the contract that both the web frontend and the desktop HTTPAdapter consume. The request format is identical — only the auth mechanism differs (session cookie for web, JWT-over-HTTPS for desktop via core).

### Panel↔Agent channel
- Agents dial the panel's `ControlService` (`Heartbeat`, `ReportEvents`) over mTLS. See the agent repo's [`docs/book/src/control-channel.md`](https://github.com/pidginhost/phpanel-server-agent/blob/main/docs/book/src/control-channel.md).
- The panel initiates outbound calls to agents for `SyncState`, `ApplyChange`, and `ListResources` through `pkg/agentclient`.
- PKI is owned by the panel: `core/internal/ca` manages the root CA, `core/internal/bootstrap` walks the per-agent registration flow. `phpanelctl` is the operator CLI for these actions.

## Engineering Standards

### Writing code
- Production-grade. No hacks, no shortcuts, no workarounds that paper over a root cause.
- TDD is the default. Write the failing test first for every bug fix and for new security-sensitive code.
- When a test fails, fix the source to match the test's intended behaviour. Never delete or skip tests to make red go green. `t.Skip` is for `-short` integration gating, not for covering up breakage.
- No partial implementations on main. If a feature can't ship complete, cut scope until it can and name the deferred piece in [`ROADMAP.md`](ROADMAP.md).
- Don't add error handling, fallbacks, or validation for scenarios that can't happen. Trust internal guarantees. Validate only at system boundaries.
- Wrap errors with context: `fmt.Errorf("acquiring lock for %s: %w", id, err)`. Never `fmt.Errorf("%v")` when `%w` is an option.
- Structured logging via `log/slog`. No `fmt.Println`, no `log.Print`, no `log.Fatal` in runtime code.
- Comments explain WHY, not WHAT. Only when a hidden constraint, subtle invariant, workaround, or surprising behaviour would confuse a future reader. No PR-era references like "added for the X flow" in source.
- No backwards-compat shims, no renamed `_var` leftovers, no `// removed` comment tombstones. Delete cleanly.

### Backend
- Go 1.27.
- Router: `chi/v5`.
- Every backend should expose `/api/health` and `/api/info`.
- Prefer small handler/service seams that are testable with `httptest`.
- Cross-component contracts should be explicit in issue descriptions or docs before implementation expands.

### Frontend
- React 19 + TypeScript + Vite.
- Strict TypeScript.
- Shared UI comes from `@phpanel/ui`.
- Do not duplicate shared design-system components inside app frontends unless there is an explicit temporary reason.

### Data and storage
- `core/` owns persistent relational data.
- App-local persistence stays behind app-level storage abstractions.
- Secrets at rest are AES-256-GCM encrypted via `core/internal/crypto` using `ENCRYPTION_KEY`.
- Desktop and web storage behavior should be represented as interfaces/contracts, not scattered conditionals.

## Build, test, lint

```bash
make ci            # fmt-check -> vet -> lint -> sec -> vuln -> test -> build
make test          # frontend tests plus Go tests with -race -short
make lint          # golangci-lint config verify + run, plus pnpm lint
make vet           # go vet across every loadable in-repo workspace package
make fmt-check     # fails if any in-repo workspace module is not gofmt-clean
make sec           # gosec across loadable packages and desktop entry points
make vuln          # govulncheck across every in-repo workspace module graph
make tools         # install pinned versions of lint/sec/vuln tools
```

`make lint` runs `golangci-lint config verify` before the linter. golangci-lint
v2 drops a config key it does not recognise without reporting it, so a stale v1
key (`linters-settings`, `formatters-settings`) turns its gate off in silence.

`make ci` is the canonical pre-push entrypoint. CI runs the same targets; local and CI must see the same failures.

On Linux, CI and the root Makefile gates build the Wails v3 desktop apps with `-tags=purego`, Wails' CGO-free backend, so they need no GTK 4 or WebKitGTK 6.0 headers. macOS gates and release builds use the native cgo backend.

### Running Go work in a Linux container

For Linux-only code, or to reproduce what CI sees, use the wrapper rather than a hand-rolled `container run` line:

```bash
scripts/go-linux.sh go test ./core/... -count=1
scripts/go-linux.sh go build ./core/...
```

It pins the image to the `go` directive in `go.work`, mounts external workspace entries where their relative paths resolve from `/src`, and keeps writable Linux caches at `${XDG_CACHE_HOME:-$HOME/.cache}/phpanel-linux/` -- one location shared by every worktree. The host Go module download cache is mounted read-only as a seed; the container never writes to the host module cache.

Two limits worth knowing before trusting a green run:

- It runs the host's architecture, so on Apple Silicon you get `linux/arm64` while CI builds `linux/amd64`. It reproduces Linux, not the CI platform; an amd64-specific failure will not show up here.
- The first run against a cold Linux cache needs outbound network. The read-only proxy seed supplies module files, but Go still verifies any hash it has not already checked against `sum.golang.org`, and the seed is not a substitute for that. A blip there surfaces as `verifying go.mod: ... i/o timeout` naming some unrelated module, and it is not a repository problem: re-run it, or warm `${XDG_CACHE_HOME:-$HOME/.cache}/phpanel-linux/go-mod` first. Once the cache is warm the wrapper runs offline.

Never point `GOCACHE` at a fresh directory under `/tmp`. Sessions that improvised `mktemp -d /tmp/phpanel-ci.XXXXXX` left 283 GB of never-reused Go caches in `/private/tmp` and still recompiled the workspace from scratch on every run. `scripts/test-go-linux.sh` (part of `make scripts-test`) fails if that pattern returns.

Repo tests that hit Postgres skip under `-short` (`if testing.Short() { t.Skip("skipping integration test") }`) because CI runs `-short` against a fresh Postgres service with no migrations applied. Full integration runs use a pre-migrated database locally.

## Review before committing

Mechanical checks (`go test`, `make lint`, `gosec`, `go vet`) are necessary but NOT a review. They catch syntax and known patterns, not design bugs or semantic regressions. Before every commit that touches non-trivial code:

- Read each modified file end to end. Not just the diff hunks — the surrounding functions whose behaviour you may have changed. Scan for call sites that depended on the old semantics.
- Trace at least one happy path and one error path for new logic. For concurrent code (goroutines, channels, atomics, DB transactions), trace what happens when two callers interleave.
- For each new test, read the test and ask: does the assertion actually prove the claim in the docstring? Or does it pass trivially because the assertion is too weak? "Passes" is not evidence.
- Check concrete bug classes every time: stale captured pointers after a swap, missed error returns, fragile defaults (zero values, nil slices, empty strings), off-by-one on buffer bounds, races on map access, missed `defer cleanup()`, `#nosec` annotations without a real reason.

The goal is to catch the bug BEFORE the operator does.

## Writing docs, commit messages, CHANGELOG

- Plain ASCII where possible. Use `->` and `--` where they communicate more clearly than `→` / `—`, but don't force a stylistic U-turn inside a file.
- No AI-sounding phrases. Short, direct sentences. Avoid "comprehensive", "seamlessly", "leverages", "ensures", "robust". Say what changed and why; stop.
- No emojis anywhere unless the user asks.
- No `Co-Authored-By: Claude` trailers on commits.
- Conventional Commits: `feat(scope): ...`, `fix(scope): ...`, `docs(scope): ...`, `chore(scope): ...`, `test(scope): ...`, `build(scope): ...`, `ci(scope): ...`, `style(scope): ...`, `refactor(scope): ...`.
- **CHANGELOG is on freeze until phpanel cuts 1.0.0.** Do not add `## [Unreleased]` entries to `CHANGELOG.md` in this repo. ROADMAP + commit history are the source of truth until then. Same freeze applies to `phpanel-server-agent`. CSM (separate repo) is not affected by the freeze and follows the usual entry-per-behavioural-change rule.
- When the freeze lifts: CHANGELOG entries under `## [Unreleased]`, 1-2 sentences max per entry, plain English. No struct field names, byte sizes, sentinel keys, or file paths — those belong in the commit body. Every code fix that changes behaviour updates `CHANGELOG.md` and any affected docs **in the same commit**.

## Ask before acting

- Never push to origin, tag, or create a PR unless the user asked.
- Show proposed docs, designs, or changelog wording in chat first; write to disk only after the user says yes — except when the user has already authorized the scope.
- For destructive operations (force push, branch delete, file delete, hard reset), always confirm first.

## Security posture

- mTLS is the only supported transport between panel and agents after bootstrap. `pkg/agentclient` rejects any dial that sets neither `Insecure: true` nor a `TLSConfig`.
- Panel dials to an agent take their TLS config from `agentclient.NodeTLS.ForNode(nodeID)`, which pins the agent leaf CN to the dialed node. The CA hands out only a `NodeTLS`; never build a chain-only config for an agent dial.
- `core/internal/grpcsrv` refuses TLS configs without `RequireAndVerifyClientCert` + populated `ClientCAs`.
- Private keys (CA root, panel leaf) are AES-256-GCM encrypted at rest in `pki_material`. Rotating the `ENCRYPTION_KEY` renders the fleet dead; plan backups accordingly.
- `make sec` scans every loadable package in the in-repo Go workspace modules and the embedded desktop entry points: `core`, `pkg/*`, `deploy/combined`, and all four apps. GitLab's component gosec jobs are blocking. New findings fail the applicable gate until fixed or inline-annotated with `// #nosec GNNN -- <reason>`. The `-- <reason>` is required and `scripts/test-nosec-annotations.sh` fails the build without it.
- Bootstrap tokens are stored as SHA-256 hashes, single-use, and expire in 15 minutes. Plaintext tokens exist only in the admin's terminal and the agent config until first successful registration.

## Testing

- `testify/assert` + `testify/require`. Table-driven tests for logic with multiple branches.
- Race detector always on in CI.
- Tests must have real assertions. "Exercise the function" tests with no `t.Errorf` / `assert.Equal` gate are not acceptable.
- DB-integration tests use real Postgres, follow the `openTestDB(t)` pattern, and guard with `testing.Short()` so the `-short` CI run skips them.
- Mockable surfaces: `agentclient.Dialer`, `bootstrap.Dialer`, `bootstrap.NodeRepo` / `TokenRepo`, `ca.PKIRepo`. Use them; don't spin up real gRPC servers in unit tests.
- Use `t.TempDir()` for any filesystem-state test.

## Platform and Ops

### CI
On main and `v*` release tags, the root GitLab pipeline runs the shared checks and triggers all five component pipelines. A newer commit does not cancel an earlier main pipeline. Merge requests select component pipelines by changed paths.

`deploy:github` publishes a filtered history to the public GitHub mirror on protected `v*` tags, and on protected main when run by hand. Each run publishes main and the release tags together; a moved tag or a diverged public main blocks the push. A job whose mirror tooling differs from main's is refused and must be rerun from current main. Public history starts at the commit that added the mirror. The job strips internal paths, maps identities, and checks the filtered history before pushing. When landing a GitHub pull request internally, add the contributor to `ci/github-mirror/identities.txt` in the same MR.

The panel repo depends on the sibling `phpanel-server-agent` repo through `go.work`. Core's CI clones the sibling into `../phpanel-server-agent` via `CI_JOB_TOKEN` before running Go commands; the combined Dockerfile clones it into the build context.

### When things break in CI
Don't guess. Use `glab`:

```bash
glab ci list --repo pidginhost/phpanel/phpanel | head
glab api projects/837/pipelines/<ID>/bridges
glab api projects/837/pipelines/<CHILD_ID>/jobs
glab ci trace <JOB_ID>
glab variable list --repo pidginhost/phpanel/phpanel
```

Project IDs: panel is `837`, phpanel-server-agent is `845`.

## What Is Intentionally Open

These areas are not fully decided and should be treated as active architecture work:
- Desktop runtime responsibilities and updater/signing model.
- GitLab Pages publishing for the mdBook output.

The following contracts are now defined and should be treated as settled:
- App types: full proxy vs direct-only (see [`docs/app-contracts.md`](docs/app-contracts.md))
- Base contract endpoints: `/api/health`, `/api/info`, form launch at `POST /`, `/api/session/me`, `/api/preferences`
- Session bootstrap flow and bootstrap token shape
- Adapter pattern: DirectAdapter + HTTPAdapter per app type
- Panel↔Agent gRPC contract: `agent.v1.*` + `panel.v1.*` (hosted in sibling repo)
- Panel mTLS bootstrap flow (`phpanelctl`, admin bootstrap UI, and `core/internal/{ca,bootstrap}`)

When touching a settled contract, prefer documenting the change first or updating the related issue as part of the work.

## Keeping Things Current

### Documentation

When your work changes project structure, conventions, or decisions, update the relevant `.md` files as part of that work — not as a separate task.

Files to keep current:
- `AGENTS.md` — architecture, conventions, open questions (this file)
- `CHANGELOG.md` — every behavioural change, 1-2 sentences per entry
- `README.md` — setup instructions, directory layout, quick-start
- `docs/` — planning docs, foundation plan
- mdBook at `docs/book/src/`

Rules:
- Keep docs short and operational. Remove stale content rather than appending.
- Do not add speculative or aspirational content — document what is true now.
- If a doc section contradicts the code, fix the doc.

### GitLab issues

Use `glab` CLI for all issue operations.

When completing work:
- Close issues that are resolved by the work.
- Update issue descriptions if the scope or approach changed during implementation.
- Add comments to issues when partial progress is made or blockers are discovered.

When discovering gaps:
- Create new issues for undocumented work, missing infrastructure, or new decisions.
- Link child issues to parent #1 if they are MVP features.
- Every feature issue must specify its component (`core`, `apps/file-manager`, `apps/db-manager`, `apps/webmail`).

General:
- Feature issues should include exact UI scope, backend/API scope, dependencies, permissions, edge cases, and acceptance criteria.
- Platform issues should describe the concrete repo or contract gap being resolved.
- If the repo reality changes, update the affected issue instead of letting planning drift.

## Refusal conditions

Do **not** ship a change if any of the following is true:

- Tests were added that pass but do not actually verify the behaviour they claim to.
- A known error or edge case is handled by `// TODO`, silent drop, or `_ = err`.
- Linter or formatter is disabled for a block without a documented justification in a comment.
- A dependency was added or updated without an exact version pin.
- Documentation affected by the change was not updated.
- `make ci` does not pass cleanly.
- A critical gap (auth, input validation, error handling, resource cleanup, state consistency) is left "for later".

If you hit one of these, stop and resolve it before moving on. Do not commit around it.

## Reference Files

- Repo overview: [README.md](README.md)
- Roadmap: [ROADMAP.md](ROADMAP.md)
- Changelog: [CHANGELOG.md](CHANGELOG.md)
- App contracts: [docs/app-contracts.md](docs/app-contracts.md)
- Foundation planning: [docs/archive/foundation-first-plan.md](docs/archive/foundation-first-plan.md)
- Contributing: [CONTRIBUTING.md](CONTRIBUTING.md)
- Security policy: [SECURITY.md](SECURITY.md)
- Agent repo: https://github.com/pidginhost/phpanel-server-agent
