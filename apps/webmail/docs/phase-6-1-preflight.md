# Phase 6.1 cleanup + production wiring preflight (panel)

Evidence captured before Stage A1 starts, per the Phase 6.1 plan A0
entry. Companion file on the agent side:
`../../../../phpanel-server-agent/docs/phase-6-1-preflight.md`.

## Migration slots

```
$ ls core/migrations | sort | tail -10
000088_webmail_recipient_history.down.sql
000088_webmail_recipient_history.up.sql
000089_webmail_contact_index.down.sql
000089_webmail_contact_index.up.sql
000090_webmail_recipient_index.down.sql
000090_webmail_recipient_index.up.sql
000091_webmail_index_seq.down.sql
000091_webmail_index_seq.up.sql
000092_webmail_draft_index.down.sql
000092_webmail_draft_index.up.sql
```

Next free panel migration slot is `000093`. Plan C0 takes that slot for
`000093_webmail_index_tailer_cursor`. Phase 7-A legacy-table drops use
the next available slot at that time, not `000093`; the resume marker's
note to use `000093_*` for legacy drops is stale once Phase 6.1 lands.

## Panel main tip SHA

```
$ git log --oneline -1 main
5be9629 Merge branch 'docs/webmail-refactor-resume' into 'main'
```

Phase 6 fully merged. Branch protection on `main` requires feature
branch + MR.

## pkg/agentclient API surface

Current source file: `pkg/agentclient/client.go`. The package was
hoisted from `core/internal/agentclient` in plan A2 with this exported
surface unchanged:

- `type DialOptions struct { ... }`
- `type Client struct { ... }`
- `func Dial(endpoint string, opts DialOptions) (*Client, error)`
- `func NewClientFromConn(conn *grpc.ClientConn) *Client`
- `func (c *Client) Close() error`
- Accessors: `Mail()`, `DNS()`, `Logs()`, `Conn()`, `Databases()`,
  `Files()`.
- Resource RPC wrappers: `ListResources`, `GetResource`,
  `ApplyChange`, `SyncState`, `SetFleetConfig`, `SetRuntimes`.
- Backup RPC wrappers: `InitBackupRepo`, `BackupTenant`,
  `RestoreTenant`, `ForgetBackup`, `SetBackupConfig`,
  `ListBackupSnapshots`, `BrowseBackupSnapshot`,
  `RestoreBackupPaths`.
- WordPress RPC wrappers: `InstallWordPress`, `UpdateWordPress`,
  `WordPressInventory`, `UninstallWordPress`.

Private helper `stripScheme` stays package-private.

### Production importers updated by the move (A2)

```
core/cmd/phpanelctl/main.go
core/internal/api/admin/mail_ops.go
core/internal/orphans/wire.go
core/internal/service/apply_change_pusher.go
core/internal/service/backup_service.go
core/internal/service/restore_service.go
```

### Test files updated by the move (A2)

```
pkg/agentclient/client_test.go
core/internal/api/account/databases_import_export_test.go
core/internal/api/account/mailbox_import_export_test.go
core/internal/service/agent_push_hooks_test.go
core/internal/service/apply_change_pusher_test.go
core/internal/service/backup_scheduler_test.go
```

The doc comment in `apps/webmail/internal/index/snapshot.go:38` now
names `pkg/agentclient` so the snapshot adapter can import it from
`apps/webmail/` in C3 without crossing the standalone-app boundary.

## core/internal/metrics API surface (target: pkg/metrics)

Source file: `core/internal/metrics/metrics.go`. Public symbols:

- `var Registry = prometheus.NewRegistry()`
- `func Handler() http.Handler`
- `func HTTPMiddleware(next http.Handler) http.Handler`
- `func StartDBPoolPoller(ctx context.Context, db *sql.DB)`
- `func AgentPush(changeType, outcome string)`
- Package-private state used by the above:
  `httpRequests`, `httpDuration`, `dbPoolOpen`, `dbPoolInUse`,
  `dbPoolWaitCount`, `agentPush`, `statusRecorder`.

### Public collectors that move to `pkg/metrics`

The reusable helpers `Registry`, `Handler`, `HTTPMiddleware`, and the
HTTP latency wiring (`statusRecorder`, `httpRequests`, `httpDuration`)
hoist to `pkg/metrics` because `apps/webmail` needs the same shape on
its own listener.

`StartDBPoolPoller`, `AgentPush`, `dbPool*`, and `agentPush` stay in
`core/internal/metrics/` because they are panel-specific runtime
collectors with no webmail counterpart. The plan's A3 wording is
narrowed to mean: hoist only the reusable subset; leave panel-only
collectors behind.

### Production importers to update on the move (A3)

```
core/cmd/phpanel/main.go
core/internal/api/router.go
core/internal/service/agent_push_hooks.go
```

Importer usage is not symmetrical:

- `core/cmd/phpanel/main.go` uses the `/metrics` handler and the DB pool
  poller, so A3 imports both `pkg/metrics` and
  `core/internal/metrics`.
- `core/internal/api/router.go` uses only `HTTPMiddleware`, so A3
  imports `pkg/metrics` only.
- `core/internal/service/agent_push_hooks.go` uses only `AgentPush`, so
  A3 imports `core/internal/metrics` only.

The panel-specific collectors must still register with the same registry
served by `pkg/metrics.Handler`; do not leave HTTP and panel runtime
collectors split across two Prometheus registries.

### Test files that also import it

```
core/internal/metrics/metrics_test.go
```

That test file currently covers both HTTP instrumentation and
panel-runtime collectors. A3 splits or rewrites it so `pkg/metrics`
owns the `Handler` / `HTTPMiddleware` assertions, while
`core/internal/metrics` keeps assertions that `AgentPush` and
`StartDBPoolPoller` publish through the registry served by
`pkg/metrics.Handler`.

## Webmail HTTP routes affected by the lifecycle wiring

The webmail server runs one HTTP listener today
(`apps/webmail/cmd/server/main.go:490`). There is no `/metrics`
endpoint on the webmail process. Plan C5 adds a second listener bound
to `WEBMAIL_METRICS_LISTEN` (default `:9177`).

Existing webmail-process route prefixes to keep stable while Phase 6.1
adds lifecycle goroutines and the second metrics listener:

- `/api/rpc` -- Phase 1 RPC dispatcher. Unchanged.
- `/api/events` -- Phase 3 SSE. Unchanged.
- `/api/push/public-key` -- Phase 3 VAPID. Unchanged.
- `/dav/calendar` and `/dav/contacts` -- Phase 4/5 DAV mounts on the
  existing listener. Unchanged.
- `/dav-proxy/calendar` and `/dav-proxy/contacts` -- Phase 6
  same-origin DAV proxy mounts. Unchanged.
- `/dav-proxy/blob/...` -- Phase 6 draft-blob proxy on the panel
  listener. It forwards to the agent's `/api/drafts/blob/{sha}` route.
  There is no panel-side `/api/drafts/...` route today.

The panel webmail's `draft.AgentTransport` already builds
`/api/drafts/{id}` for agent Draft get/save/delete calls via
`draftAgentPath` in
`apps/webmail/internal/domain/draft/agent_transport.go`; A0 records the
path only. Agent-side mount is the agent preflight's business.

## webmail_index_seq state on a sample database (VM 54)

Operator capture command, run from VM 54 against the local Postgres:

```
SELECT kind, count(*) AS rows, max(last_seq) AS max_seq,
       count(*) FILTER (WHERE resync_requested_at IS NOT NULL) AS pending_resync
  FROM webmail_index_seq
 GROUP BY kind
 ORDER BY kind;
```

Expected on a clean Phase 6 deployment that has not yet seen the
tailer or snapshotter: zero rows (the table is empty until the C1
consumer applies its first event). If VM 54 already has rows, paste that
output here before C0 runs; do not defer it to deploy evidence, because
the C0 migration uses the same database and needs a rollback window
before applying.

## Standing rules carry-over

- No `--no-verify`, no force-push, no skip-CI on either repo.
- Pre-1.0 CHANGELOG freeze still applies to `phpanel` and
  `phpanel-server-agent`.
- Push, tag, and MR open only after explicit user OK.
- Codex review-and-fix per feature commit; loop until clean.
- Static import test in plan A2 enforces the standalone-app boundary
  (no `core/internal/*` imports from `apps/webmail/` production code).
