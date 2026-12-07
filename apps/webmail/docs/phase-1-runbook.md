# Webmail Phase 1 runbook

Operational notes for running `apps/webmail` in a PH Panel deployment. See
`../../docs/superpowers/specs/2026-05-21-webmail-rebuild-phase-1-design.md`
for the design and `../../docs/superpowers/plans/2026-05-21-webmail-rebuild-phase-1.md`
for the implementation history.

## Required env vars

Loaded by `apps/webmail/internal/config.Load`. Missing or malformed values
cause the binary to exit at startup.

- `DATABASE_URL` (required): Postgres DSN, scheme `postgres://` or
  `postgresql://`, must include host and database name. The DSN points at
  the panel core database; webmail and core share the schema.
- `ENCRYPTION_KEY` (required): 64 hex characters (32 bytes) for the
  AES-256-GCM `cryptobox`. Shared with core so rotation tooling can
  re-encrypt `webmail_session.imap_password_enc` alongside core columns.
- `WEBMAIL_DATA_DIR` (optional, defaults to `./data`): base directory for
  upload blobs (`<dir>/uploads/...`). Must not be the filesystem root.
- `PANEL_ORIGIN` (optional): origin of the panel UI, e.g.
  `https://panel.example.com`. Used for the CSP `frame-ancestors` directive
  and origin checks. Must be a bare http(s) origin with no path, query, or
  user info.
- `TRUSTED_PROXY_CIDRS` (optional): comma-separated CIDRs of the reverse
  proxy fleet. Only requests from these source IPs have their
  `X-Forwarded-For` and `X-Forwarded-Proto` headers honored. Required when
  a proxy terminates TLS; otherwise HTTPS origin checks fail and cookies
  lose their `Secure` flag. The proxy must preserve `Origin` and `Host`
  and overwrite `X-Forwarded-Proto` with the browser connection's scheme.

Other env vars consumed by `cmd/server`:

- `PORT` (default `5177`), `CORE_API_URL` (default `http://localhost:8080`),
  `DATA_DIR`, `STATIC_DIR` (default `frontend/dist`).
- `CORE_SERVICE_TOKEN` enables `Filter/get` and `Filter/set` by authorizing
  webmail to call the panel's `/api/internal` mail-filter endpoint. It must
  match the panel core's `CORE_SERVICE_TOKEN`.
- `IMAP_HOST` (default `localhost`), `IMAP_PORT` (`993`), `SMTP_HOST`
  (`localhost`), `SMTP_PORT` (`587`): default mail-server endpoints the
  login form pre-fills. Per-session overrides land in the JMAP envelope.
- `SMTP_IMPLICIT_TLS=true` makes the SMTP client use SMTPS from byte zero
  even when `SMTP_PORT` is not `465`.
- `INSECURE_TLS=true` disables TLS verification for IMAP and SMTP dialers.
  Intended for bootstrap only while the agent still serves self-signed
  certs; the login screen surfaces a warning when set.
- `SESSION_SECRET` (optional): HMAC key for session cookies. Generated and
  persisted to `<DataDir>/session.key` on first start if unset.

## Migrations

- Applied automatically through the panel core startup path via
  `core/internal/db.RunMigrations`. The webmail binary itself does not run
  migrations.
- Phase 1 migrations live in `core/migrations/`:
  - `000075_webmail_session` - session table holding the encrypted IMAP
    password (`imap_password_enc`), CSRF token, and expiry.
  - `000076_webmail_identity` - per-account From/Reply-To and signatures.
  - `000077_webmail_draft` - compose drafts with optimistic-locking
    `version` column.
  - `000078_webmail_pref` - keyed preferences (display, shortcuts, etc).
  - `000079_webmail_upload` - upload metadata, paired with blobs on disk
    under `WEBMAIL_DATA_DIR/uploads/`.
  - `000080_webmail_soft_delete_cleanup` - trigger that wipes webmail rows
    when `email_accounts.status` flips to `deleted`. Needed because the
    panel soft-deletes mailboxes, so `ON DELETE CASCADE` never fires.

## Rotation

- `core/internal/crypto.RotationPlan()` already includes
  `webmail_session.imap_password_enc`. No additional wiring is required for
  this phase.
- Rotate with the existing tool:
  `phpanelctl rotate-encryption-key --old-key <hex64> --new-key <hex64>`.
- The webmail process reads `ENCRYPTION_KEY` once at startup. After
  rotation, restart `phpanel-core` and `webmail` with the new value so the
  cryptobox uses the new key for fresh sessions.

## Deploy notes

- Container image lives at `apps/webmail/deploy/Dockerfile`; Helm values at
  `apps/webmail/chart/`. The image is unchanged by Phase 1.
- The legacy Wails desktop entry point and the in-memory session store
  were removed (commit `0c3f201`). No `wails` build job is required; drop
  any pipeline stage that referenced it.
- Build commands (see `apps/webmail/Makefile`):
  - `make build-web` - builds the Go binary into `bin/webmail` and runs
    `pnpm build` in `frontend/` to produce `frontend/dist`.
  - `make dev-web` - runs backend and frontend dev servers in parallel.
  - `make test` - short race tests for `cmd/server` and `internal/...`.
  - `make typegen` - regenerates `frontend/src/lib/types.ts` from the Go
    method payloads via `tygo`. CI fails on drift.
- The SPA service worker is emitted at `/sw.js` by Vite and registered
  from `features/pwa/swRegistration.ts`. The reverse proxy must not cache
  `/sw.js`; otherwise stale workers serve outdated assets.
- The CSP includes `frame-ancestors` keyed off `PANEL_ORIGIN`; set it
  before exposing the webmail to a browser embedding it as the panel's
  mail tab.

## Smoke test after deploy

1. `curl -sfI https://webmail.example.com/api/health` returns 200.
2. Log in, view a thread, reply with an attachment, send to self. The
   message appears in `INBOX` within one IMAP refresh cycle.
3. Restart `phpanel-core`; an already-logged-in browser stays
   authenticated (session is stored in Postgres, not in process memory).
4. `cd core && go test ./internal/crypto/...` is green so rotation
   coverage of `webmail_session` does not regress.
