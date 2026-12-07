# Contributing to PH Panel

## Development Environment

**Requirements:**
- Go 1.27+
- Node.js 26+ and the pnpm version pinned in `package.json`
- `make`
- PostgreSQL 18 and Redis/DragonflyDB (local Docker Compose is available)
- `golangci-lint`, `gosec`, `govulncheck` (all installed by `make tools`)

**Sibling repo:** the `core` module imports generated protobuf types from
the agent repo via `go.work`, which expects it next to this repo in a
directory named `phpanel-server-agent`:

```bash
cd /path/to/workspace
git clone https://github.com/pidginhost/ph-panel.git
git clone https://github.com/pidginhost/ph-panel-agent.git phpanel-server-agent
```

**Build from the new checkout:**
```bash
cd ph-panel
pnpm install --frozen-lockfile
make -C core tools    # install pinned lint/sec/vuln binaries
make -C core build    # core/bin/phpanel, core/bin/phpanelctl and both SPAs
```

**Run the dev stack:**
```bash
docker compose -f docker-compose.dev.yml up -d  # postgres + redis
cd core
make dev                                         # backend + admin/account SPAs in parallel
```

## Build, Test, Lint

Every command runs from `core/` (unless stated otherwise):

```bash
make test         # go test -v -race -short ./...
make fmt-check    # must be clean
make lint         # golangci-lint + pnpm lint
make sec          # gosec
make vuln         # govulncheck
make ci           # fmt-check -> vet -> lint -> sec -> vuln -> test -> build
```

`make ci` is the canonical pre-push check. It mirrors what runs in GitLab CI, so passing locally is a strong signal.

Repo integration tests that hit Postgres use the `openTestDB(t)` helper and skip under `-short` (which CI uses). Run them locally with the dev Postgres up:

```bash
cd core
go test -race -count=1 ./internal/repo/...
```

## Code Style

See [`AGENTS.md`](AGENTS.md) for the full set of rules. Highlights:

- Production-grade code; no hacks, no TODOs covering gaps, no partial implementations on main.
- TDD is the default. Tests must make real assertions.
- Wrap errors with `fmt.Errorf("context: %w", err)`.
- Structured logging via `log/slog`. No `fmt.Println`, no `log.Fatal` in runtime code.
- Comments explain WHY, not WHAT. No PR-era references in source.
- Plain ASCII in docs and commit messages. No AI-sounding phrases.
- No `Co-Authored-By` trailers on commits.

## Testing

```bash
make test                                   # full suite, -short (CI default)
go test -race ./internal/bootstrap/...       # single package, all tests
```

Unit tests run without any external service. Repo tests hit a real Postgres and skip under `-short`. Never mock a test around broken behaviour — fix the source.

## Commit Message Format

[Conventional Commits](https://www.conventionalcommits.org/):

```
<type>(<scope>): <short description>

[optional body — explain *why*, not *what*]
```

Types: `feat`, `fix`, `docs`, `refactor`, `test`, `chore`, `build`, `ci`, `style`.

Examples:
```
feat(bootstrap): panel-side token issuance + dial-Initiate-Finalize flow
fix(bootstrap,ca,grpcsrv): close four latent issues surfaced in review
docs(agents): tighten AGENTS.md with discipline from agent repo + CSM
```

Every behavioural change updates [`CHANGELOG.md`](CHANGELOG.md) and any affected docs **in the same commit**.

## Contributing from GitHub

The GitHub repository mirrors our internal repository. Open issues and pull requests there as usual. A maintainer reviews each pull request, lands it internally with your authorship kept, and closes it once the change reaches the mirror.

## Developer Certificate of Origin

Every commit in a pull request must be signed off under the [Developer Certificate of Origin 1.1](https://developercertificate.org/). By signing off, you certify that you have the right to submit the contribution under the project's AGPL-3.0-or-later license and accept the terms of the DCO.

Add it with `git commit -s`, which appends:

```
Signed-off-by: Your Name <you@example.com>
```

Use the same name and email for your author identity and sign-off. To add a missing sign-off to your latest commit, run `git commit --amend --no-edit --signoff`. For an earlier commit, edit it with interactive rebase. Each author signs off their own commits before merge.

## Merge Request Process

1. Branch from `main`.
2. Make your changes with tests.
3. `make ci` must pass locally before pushing.
4. Open a merge request with a clear description of what and why.
5. Wait for review — at least one approval required before merge.
6. Squash on merge if the branch history is noisy.

## Reporting Bugs

Open a GitHub issue with:
- Commit SHA or release version.
- Steps to reproduce.
- Expected vs. actual behaviour.
- Relevant logs (redact secrets, hostnames, IPs).
- Which component: `core`, `apps/file-manager`, `apps/db-manager`, `apps/webmail`, `apps/dns-manager`, or cross-cutting.
