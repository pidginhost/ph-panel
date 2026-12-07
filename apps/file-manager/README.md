# File Manager

Tenant file browser and editor for PH Panel.

## Backends

- `protocol=agent`: production web mode. The app calls the panel's
  `/api/account/agent-files/*` proxy; the panel dials the tenant's agent over
  mTLS and the agent enforces path confinement.
- `protocol=ftp`: web-mode adapter for an external FTP(S) target stored as the
  account's app connection.
- Desktop only: local folders, WebDAV, and cPanel. The web server runs on the
  panel VM and never opens a local filesystem adapter, and the local adapter
  requires a nonempty directory below the filesystem root. Operations stay
  bound to the opened directory even if its pathname or symlinks change.

The agent backend supports paginated browse, stat, read, write, mkdir, delete,
move, copy, rename, chmod, native recursive search, per-directory disk usage,
and native zip/tar.gz compress/extract. During rolling upgrades it can fall
back to older list response shapes and the primitive-composed
search/archive/extract path when the panel proxy does not yet expose the native
endpoints.

Internal multi-file drops move items one at a time and stop at the first failure.
Earlier moves remain committed; the file listing refreshes on failure too.

Unreadable PDFs show an error in the preview without closing the file manager.

## Development

```bash
make dev-web       # Go server plus Vite frontend
make dev-desktop   # Wails desktop shell
make test
```

Focused agent-backend coverage:

```bash
go test ./internal/adapter -run TestAgentAdapter -count=1
```

## Production Notes

The app should normally be launched through a panel-issued app session. That
session carries `panel_url`, `api_token`, and `protocol=agent`; the app process
does not need direct SSH, SFTP, or database credentials.
