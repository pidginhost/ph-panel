# App Contracts

Defines the integration contracts between `core` and each standalone app. This is the source of truth for how apps communicate with core in web mode, how desktop apps connect through core, and how desktop apps operate standalone.

## App Types

The manager contracts cover web and Wails desktop clients. Webmail has its own browser and PWA session contract.

### Full proxy apps (db-manager, file-manager, dns-manager)

The managers ship web servers and standalone desktop builds. The desktop-via-core row specifies the proxy design for a future client.

| Mode | Transport | Credential source |
|------|-----------|-------------------|
| **Web** | Browser hits app server API directly (core reverse-proxies or redirects) | Core session bootstrap |
| **Desktop standalone** | Wails app uses DirectAdapter locally | User provides full connection details |
| **Desktop via core** | Wails app uses HTTPAdapter over HTTPS to core, which routes to the app server | User provides core account + password; core resolves service credentials |

Structure:

```
main.go           Wails desktop entry point (module root, embeds frontend/dist)
cmd/server/       Web server entry point
internal/
  adapter/        Domain adapter interface + DirectAdapter implementation
  api/            Server-side API used by the web frontend
  config/
  storage/        Preference persistence abstraction
```

### Webmail

Webmail runs as a separate server with its own mailbox login, session cookies and React PWA. Its entry point is `cmd/server/`. See [Webmail](book/src/webmail.md).

## Base Contract

The db-manager, file-manager, and dns-manager servers use the shared `appsdk`
router and expose these HTTP endpoints:

```
GET  /api/health                       -> { "status": "ok" }
GET  /api/info                         -> { "name": "<app>", "version": "<version>" }
POST /                                  -> accepts token + panel preferences, sets session + CSRF cookies
GET  /api/session/me                   -> returns expiry, panel URL, account ID, and panel preferences
POST /api/session/logout               -> revokes cookie session and clears both cookies
GET  /api/preferences                  -> read user preferences for this app
PUT  /api/preferences                  -> write user preferences for this app
```

These endpoints form the minimum contract that core depends on for these apps.
The launch form contains `token` and an optional `prefs` field whose value is a
JSON object with the panel theme and language preferences.
Cookie-authenticated requests use the app's root `/api/*` routes. Mutating
requests must echo the app's CSRF cookie in `X-CSRF-Token`; the server also
checks that token against the session. The pre-cookie JSON bootstrap and
`/api/s/{sessionId}/*` routes are removed — a session id or launch token never
appears in a URL. Webmail owns its session and CSRF contract in its RPC
router; see [Webmail](book/src/webmail.md).

All tabs of an app share one session cookie, so launching the app for a second
account replaces the session of the first. `GET /api/session/me` returns
`account_id`, and the SPA sends it as `X-Account-ID` on every later request,
reads and logout included. When it differs from the account of the current
session the server answers `409` with `{"error":"account_changed"}` and serves
nothing. The SPA then asks the user to open the app again and stays on the page.
Tabs of the same account keep working after a new launch. The header is
optional for the initial session lookup and pages loaded before an upgrade.
Later session lookups with a mismatched account leave the CSRF cookie alone.
Session responses use `Cache-Control: no-store` so reads reach the current
account check.

An app mounted under a path prefix (`AppConfig.BasePath`, as
`deploy/combined` does for `/file-manager`, `/db-manager` and `/dns-manager`)
redirects the launch to `<prefix>/` and scopes the session and CSRF cookies to
`Path=<prefix>`. Without a prefix both are `/`. The SPAs build every API URL
from the Vite base (`import.meta.env.BASE_URL`), so a build with
`--base=<prefix>/` calls `<prefix>/api/...`, where those cookies are sent.
`BasePath` takes a decoded path. Redirects and cookie paths escape it once,
including semicolons, which cannot appear literally in cookie paths. The
proxy mount and SPA base must match that escaped URL prefix.

A request whose session is missing or expired gets `401` with
`{"error":"session_expired"}`. Sessions that call back to the panel (agent
file and database sessions, DNS sessions) answer the same way once the panel
rejects the access token embedded at launch, without echoing the panel's
error text. A panel `401` takes precedence over response-body read failures
and best-effort SQL fallbacks. The SPAs send the user back to the panel on
any `401`, which relaunches the app with a fresh token.

## Session Bootstrap

The cookie bootstrap flow applies to the three full proxy apps. Webmail uses
its own login/session contract.

### Web mode (full proxy apps)

```
1. User authenticates with core          -> core issues JWT
2. User selects an app in core UI
3. Core looks up credential vault         -> resolves service credentials for (user, app)
4. Core creates signed bootstrap token    -> contains: user identity, app name, service credentials, expiry
5. Core submits user to app                -> token and preferences passed in a form POST body
6. App validates bootstrap token          -> POST /
7. App establishes local session          -> stores service credentials in session
8. App sets session + CSRF cookies         -> redirects browser to the clean SPA root
9. App opens the selected backend         -> calls the panel API or connects to the configured service
```

### Desktop via core (design contract)

```
1. Desktop app prompts for core URL + account + password
2. Desktop app authenticates with core    -> POST /core/api/auth/login -> JWT
3. Desktop HTTPAdapter sends domain requests to core over HTTPS
4. Core validates JWT, resolves which app server handles this user
5. Core forwards request to app server    -> app server already has session with service credentials
6. App server executes via DirectAdapter  -> connects to actual service
7. Response flows back                    -> app server -> core -> HTTPAdapter -> desktop UI
```

### Desktop standalone (managers)

```
1. Desktop app prompts for connection details (specific to domain)
2. App passes credentials to DirectAdapter directly
3. DirectAdapter connects to the service
4. A panel-backed DNS connection uses the account DNS API
```

In file-manager, Wails owns the native file-drop hover marker. React uses
static CSS variants for that marker and separate state for internal moves.
The hover observer clears feedback when its target disappears, the drag ends,
or the connection closes. Import notifications and completion do not change
hover feedback, which may belong to a newer drag. Dropped destinations remain
subject to adapter root checks.

Desktop event listeners belong to their mounted components. If the runtime
loads after a component unmounts, that component must not subscribe.

## Bootstrap Token Shape

The bootstrap token is signed by core and consumed by the app's form handler at
`POST /`, the only bootstrap entry point. The handler rejects a token whose
`app` claim does not match the receiving app. It also requires the request's
`Origin` to be the token's `credentials.origin_panel_url` (or the app's
`PANEL_URL` when the token has none), so a page on another site cannot post a
token and sign a browser into someone else's session. The comparison uses
HTTP(S) origins with equivalent default ports, numeric ports and IPv6 spellings
normalized. Missing, opaque and malformed origins are refused.

Core refuses launches of explicitly disabled apps with `403 app_disabled`
before decrypting credentials or issuing tokens. During impersonation
the bootstrap token and any embedded panel access token carry an `act`
claim with the operator's `user_id` and `session_version`. A nested `act`
identifies the preceding operator. Core checks the chain on panel calls.
Direct services cannot check that chain. During impersonation, core returns
`403 forbidden` for launches that would use a stored connection. It issues
no token and does not switch the launch to another backend.

Each token carries a `jti` and permits one launch attempt. The app checks
expiry and records the id atomically before opening a service connection.
Used ids remain in process memory until the 30-second token expires. An
expired token cannot be consumed even if validation finished before expiry.
After a failed attempt, relaunch from the panel to obtain a fresh token.

```json
{
  "jti": "unique token id",
  "iss": "phpanel",
  "aud": ["bootstrap"],
  "sub": "user id",
  "user_id": "string",
  "account_id": "string",
  "app": "db-manager | file-manager | dns-manager",
  "credentials": { },
  "iat": 1700000000,
  "exp": 1700000030
}
```

The app verifies the signature with the signing key shared with core. The
manager stores the signed `account_id` on the session. A launch from an older
panel that omits it still works. The `credentials` field contains the
domain-specific credential shape below.

Every launch also carries `credentials.origin_panel_url`, the app's "Back to
Panel" link. It and any `panel_url` (the origin an app calls back to with a
panel access token) are the configured account origin,
`PHPANEL_ACCOUNT_PUBLIC_URL`, never the launch request's `Host`. Core refuses
to mint a launch token while that setting is empty or invalid. It must be an
absolute HTTP(S) origin with no credentials, path, query or fragment; a trailing
slash is removed and internationalized hostnames are encoded as ASCII. Invalid
nonempty values also fail core's startup validation.

## Domain Credential Shapes

Each app defines the shape of the `credentials` object in the bootstrap token. These are also the fields a desktop standalone user must provide manually.

### db-manager

When the account has no stored connection, core mints an agent session
(`"protocol": "agent"`, `panel_url`, `api_token`) that runs SQL on the
tenant's agent through the panel. A stored connection produces a direct
session:

```json
{
  "driver": "mysql | postgresql",
  "host": "string",
  "port": 3306,
  "username": "string",
  "password": "string"
}
```

Core stores the driver name in the connection's `protocol` column and sends
it as `driver`. The server also reads an optional `ssl_mode` for PostgreSQL
(`disable`, the default, `require` or `verify-full`); core does not set it for
stored connections.

Both direct database drivers accept IPv4 and IPv6 host addresses.
PostgreSQL credentials and database names are literal connection values;
spaces, quotes and backslashes cannot introduce connection options.

### file-manager

The web server accepts two shapes. When the account has no stored
connection, core mints an agent session that proxies file operations to the
tenant's agent through the panel:

```json
{
  "protocol": "agent",
  "panel_url": "https://panel.example.com",
  "api_token": "string"
}
```

A stored connection produces an FTP session:

```json
{
  "protocol": "ftp",
  "host": "string",
  "port": 21,
  "username": "string",
  "password": "string",
  "root_path": "/home/user",
  "tls": true,
  "insecure_tls": false
}
```

The web server never opens a local filesystem adapter. It runs on the panel
VM, so a local root would hand the panel's own files to the tenant. Local
folders, WebDAV and cPanel connections exist only in the desktop app, and the
local adapter requires a nonempty directory below the filesystem root there
too. It holds the opened directory until disconnect, keeping operations inside
that directory even if its pathname or symlinks change.

### webmail

```json
{
  "imap_host": "string",
  "imap_port": 993,
  "smtp_host": "string",
  "smtp_port": 587,
  "email": "user@example.com",
  "password": "string"
}
```

### dns-manager

```json
{
  "provider": "powerdns | cloudflare",
  "api_endpoint": "string",
  "api_key": "string",
  "zones": ["example.com", "example.org"]
}
```

## Stored Connection Protocols

Core stores per-account connections (`app_connections`) from the reseller
connection API and from node service templates at account provisioning. A
stored connection becomes the launch token credentials for its app, so core
accepts only these protocols:

| App | Stored protocols |
|---|---|
| file-manager | `ftp` |
| db-manager | `mysql`, `postgresql` (sent as `driver`) |
| webmail | `imap` |

dns-manager has none, because its launches always use the panel provider.
Anything else, including file-manager `local` and `agent`, is refused: the
reseller API and the node service API answer 422. Account provisioning skips a
default node service with a refused protocol, such as the old `sftp` file
manager default, and logs a warning naming the node, app and protocol; the app
is still enabled. A launch ignores an older stored row with a refused protocol
and logs a warning naming the account, app and protocol. Either way the
launch takes the path of an account with no stored connection: file-manager,
db-manager and webmail get core's agent session, and nothing from the refused
row reaches the token.

Legacy rows may have NULL usernames or root paths; core reads those optional
fields as empty strings. A database lookup failure returns 500
`connection_lookup_failed` without issuing a token or taking the agent fallback.

## Adapter Pattern

Each manager defines a domain-specific adapter interface in `internal/adapter/`. The interface captures the operations the app needs regardless of how it connects.

### Interface (example: db-manager)

```go
type DatabaseAdapter interface {
    Connect(ctx context.Context, creds DatabaseCredentials) error
    ListDatabases(ctx context.Context) ([]Database, error)
    Query(ctx context.Context, db string, query string) (*QueryResult, error)
    Close() error
}
```

### Implementations

The manager servers open the backend named in the launch credentials. File and DB Manager can call the panel's account agent proxy or open a direct connection. DNS Manager's panel provider calls the account DNS API.

DNS Manager posts `bind_data` to the domain's `/dns/import/preview` endpoint.
It returns `import`, `replace` and `skipped` without modifying the zone.
A 404 requires confirmation without counts. Otherwise the manager includes
the preview's `replace` count as `expected_replace` on `/dns/import`, even
when zero. A different count returns HTTP 409 with `dns_import_changed`.
Clients that omit the count can still import.

The panel refuses a zone import with no usable records before creating or
changing a zone. It returns HTTP 422 with `error: "no_importable_records"`
and the reasons in `data.skipped`. The DNS Manager web proxy returns the same
status and error code. The desktop service rejects with that code. A partial
import replaces the zone's customer records and the panel lists the rejected
records in `data.skipped`. Older panels can return success with zero imports
after deleting records. DNS Manager refreshes the list and asks the user to
check it in that case.

In standalone desktop builds, bound Wails services open the configured backend. The desktop-via-core contract above specifies how an HTTP adapter would instead call the app server through core.

## Core Responsibilities

Core owns the following parts of app integration.

| Responsibility | Description |
|---|---|
| **Authentication** | User login, JWT issuance, session management |
| **Credential vault** | Stores and resolves service credentials per (owner/client, app) |
| **App registry** | Tracks which apps are enabled, routes to app server instances |
| **Preference store** | Stores per-owner and per-client preferences (cross-app and per-app) |
| **Bootstrap token issuance** | Signs tokens consumed by the app's form bootstrap handler |
| **Proxy routing** | Routes account file and database operations to the tenant agent |

### Preference model

Core stores two levels of preferences:

- **Server owner preferences**: panel-wide configuration, enabled apps, global defaults
- **Client preferences**: per-hosting-customer settings, per-app preferences, quotas

Apps read/write their own preference slice via the base contract endpoints
(`GET/PUT /api/preferences`). The db-manager, file-manager and dns-manager
servers keep that slice in memory on the app session, so it ends with the
session at logout or expiry. Core does not persist it.

## Contract Versioning

The `appsdk` contract endpoints (`/api/health`, `/api/info`, `/`,
`/api/session/me`, `/api/session/logout`, `/api/preferences`) are versioned
together. Domain-specific credential shapes are versioned per app.

The `/api/info` response includes the app version. Core can use this to verify compatibility before issuing a bootstrap token.
