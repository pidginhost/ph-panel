# Security

## mTLS

Every panel ↔ agent RPC except the one-time bootstrap handshake uses mutual TLS:

- Panel to agent: the panel presents its CA-signed leaf cert; the agent verifies against the CA cert received during bootstrap. The panel verifies the agent's leaf chains to the CA and that its CN is the id of the node being dialed. An agent leaf names its node only in the CN. A bootstrap leaf's optional DNS SAN is the hostname recorded for the node in ASCII IDNA form, never the one the agent reports. A name that fails IDNA conversion stops bootstrap without finalizing the agent or consuming the token. Renewed leaves carry no SAN. The address in `agent_url` proves nothing on its own; without the CN check any enrolled agent could answer for another node. The node pin and custom certificate verification callbacks also run when a TLS session resumes.
- Agent → panel: the agent presents its CA-signed cert; the panel verifies against the root CA and extracts the node UUID from the client cert's CN.
- Both directions require `RequireAndVerifyClientCert`; the `grpcsrv.WithTLSConfig` and `agentclient.DialOptions` APIs refuse to construct endpoints that don't.

A node's agent key is readable by root on that node, so the panel treats each agent as able to speak only for its own node:

- Every `ControlService` request carries a `node_id` that must equal the leaf CN, or the call fails with `PermissionDenied`.
- `ReportEvents` side effects (tenant usage and the bandwidth suspension it drives, certificate status, mailbox usage) apply only to accounts, domains, and mailboxes homed on the reporting node. Events naming anything else are acknowledged and dropped.

## PKI

See [Architecture → PKI layout](architecture.md#pki-layout) for the structural overview. This section covers the security assumptions.

- **Root CA private key** lives in `pki_material.private_key_encrypted`, AES-256-GCM-encrypted with the hex-encoded `ENCRYPTION_KEY` environment variable. Losing `ENCRYPTION_KEY` is equivalent to losing the CA. Back it up out-of-band.
- **Panel leaf private key** is stored and encrypted the same way. Rotating the key is automatic within a 3-month window before expiry; manual early rotation is a DB delete of the `panel_cert` row, after which the next panel start regenerates.
- **Agent private key** is generated on the agent itself and never leaves the host. The panel only ever sees the CSR plus the signed public cert.

## Bootstrap token

- 32 random bytes, hex-encoded.
- Stored as `sha256(token)` in `bootstrap_tokens.token_hash` — the plaintext never touches the panel's disk.
- Single-use: an atomic `UPDATE ... WHERE consumed_at IS NULL RETURNING` marks it consumed; two concurrent attempts cannot both succeed.
- 15-minute TTL by default.
- Re-issuing invalidates any prior pending token for the same node (partial unique index enforces one-pending-at-a-time).

## Pre-bootstrap dial

Before the agent has a CA-signed cert, its identity is not verifiable, so the panel dials with `InsecureSkipVerify: true`. The security argument rests on:

- The **token**: only a legitimate operator can produce one, because they come from `phpanelctl issue-token` (which requires access to the panel's database).
- The **CA fingerprint pin**: the agent refuses any peer chain whose last cert doesn't match the pre-seeded `core_ca_fingerprint`. A MITM needs both the token and a cert chain whose root the agent trusts.
- **Short TTL + single-use** on the token bounds the replay window.

After `Finalize`, the agent has the real CA cert on disk and both sides move to full mTLS verification.

## Certificate revocation

There is no CRL or OCSP — too much infrastructure for a single-panel single-CA fleet. Revocation is a row update plus a TLS-handshake hook, and it applies per certificate, not only per node:

- An operator runs `phpanelctl revoke <node-id>`, which sets `nodes.revoked_at` to `NOW()`.
- The panel's gRPC server registers a `VerifyPeerCertificate` callback. On every inbound mTLS handshake the callback parses the leaf cert's CN as a node id, loads that node's row, and rejects the connection when the node does not exist (a deleted node counts as revoked), when `revoked_at IS NOT NULL`, or when the leaf's SHA-256 fingerprint is not the one recorded in `nodes.agent_cert_fingerprint`. A leaf copied off the host before a renewal or re-bootstrap still chains to the CA, but it is no longer the recorded one and is refused.
- A renewal records the new leaf and keeps the leaf that authenticated it accepted for 72 hours (`agent_cert_prev_fingerprint` / `agent_cert_prev_valid_until`). The agent holds that leaf until it has stored the renewed one, so a lost `RenewCert` response or a failed local write does not lock it out: it keeps connecting with the old leaf and renews again once the 24-hour rate limit allows. Retries keep the original overlap deadline; they do not extend it. A bootstrap or re-bootstrap clears the previous leaf at once.
- The per-handshake check uses the PK index on `id`; the `idx_nodes_revoked WHERE revoked_at IS NOT NULL` partial index covers the operator-facing "list revoked nodes" scan.
- In-flight connections are **not** torn down. An agent that already completed a handshake before revocation or rotation continues talking until it disconnects — at which point reconnection fails. Tearing down live connections would require an OS-level intercept or sending RST packets, neither worth the complexity for the recovery scenarios we care about.
- `RenewCert` checks `revoked_at` and the presented leaf before signing, then conditionally records the renewal only while that authorization still holds. A concurrent renewal, re-bootstrap, revocation, deletion, or expired overlap rejects the stale write and no certificate is returned.

`phpanelctl unrevoke` clears `revoked_at`. The agent's recorded cert is still trusted, so reconnection resumes immediately; no re-bootstrap is required if revocation was a mistake.

Restoring the panel database from a snapshot taken before an agent renewed puts the old fingerprint back on that node's row. The agent then presents a leaf the panel does not recognise and is refused; re-bootstrap that node. See [Disaster Recovery](disaster-recovery.md).

## Secrets at rest

- PKI private keys → `pki_material`, AES-256-GCM.
- Bootstrap tokens: SHA-256 hashes, never plaintext. Panel request logs replace every `token` query value with `REDACTED`, including on `/api/install/agent.sh`. Malformed queries are hidden in full. Handlers receive the original query.
- Integration credentials in `app_connections` → AES-256-GCM with `ENCRYPTION_KEY`.
- CSM finding-webhook and verdict HMAC secrets: SHA-256 hashes plus AES-256-GCM encrypted plaintext for the install-script renderer and the request verifiers. The CSM web UI token never leaves the node: the agent generates and keeps it. Revoking a node stops its secrets from authenticating findings or verdict requests. A request authenticated before revocation is also refused if revocation commits before its database write. Refused requests store no changes and receive no signed verdict.
- TOTP two-factor secrets → `users.totp_secret_enc`, AES-256-GCM with `ENCRYPTION_KEY`. The secret leaves the panel once, in the enrolment response that carries the QR code; no other response or log line includes it. A panel without `ENCRYPTION_KEY` refuses enrolment (`503 encryption_not_configured`) rather than store the secret in clear.
- TOTP codes are single-use (RFC 6238 section 5.2). The panel records the last time step it accepted for the user's secret and accepts a code only when its step is newer, in the same statement that records it. This holds at login, enrolment, backup-code regeneration and 2FA disable, even for concurrent requests. Steps last 30 seconds, with one step of clock drift accepted either side. If nearby steps produce identical digits with overlapping validity windows, the later occurrence is refused once the earlier step expires; wait for a distinct code. Enrolling a new secret or disabling 2FA clears the record.
- Two-factor backup codes → SHA-256 hashes, single-use across login and 2FA disable. Both consume the code atomically before accepting it. Recovery codes work even when the TOTP secret cannot be decrypted.
- Second-factor guessing is limited per user, because a correct password clears the failures counted for that username. Login, 2FA disable and backup-code regeneration share a budget of five code checks per 15-minute window, counted in Redis before each check so parallel requests cannot exceed it. Past the budget every check, with any challenge, answers `429 too_many_2fa_attempts`, right code included. A correct code clears the budget.
- Session cookies + JWTs → HS256 signed with `JWT_SECRET`.

The panels explain the second-factor wait and prompt users to sign in again
if needed. If Redis cannot record an attempt, the check returns
`503 2fa_check_unavailable` without consuming a code.

Enabling or disabling 2FA and regenerating backup codes consume the proof and
update the same enrolment in one database statement. A concurrent setup cannot
replace an enabled secret, and a stale request cannot change a newer enrolment.

`JWT_SECRET` is mandatory in production: the panel and full-proxy app
servers ship a public built-in dev secret and refuse to boot with it
unless `PHPANEL_DEV_MODE=1` is set, so a deploy that forgets to set a
real secret fails closed instead of signing tokens with a known key.

Releases before TOTP secrets were sealed stored them in clear in `users.totp_secret`. A migration has no key to encrypt them, so both the standalone core and combined server seal any they find on every start and clear the plaintext, logging only how many users they sealed. Until then logins read either column. A panel started without `ENCRYPTION_KEY` logs a warning and leaves them in place until the key is set. Rolling back the sealed-secret migration locks out concurrent writes and refuses to drop the column while any sealed secret remains, including pending enrolments.

Rotating `JWT_SECRET` invalidates every live session and forces every operator and account user to sign in again. Rotating `ENCRYPTION_KEY` re-encrypts every protected column under a new key inside a single transaction; the panel must be stopped while it runs. See [Secret Rotation](secret-rotation.md) for the full runbook covering both procedures.

## Browser sessions

The admin and account SPAs sign in with a short-lived access token (JWT,
`JWT_ACCESS_TTL`, 15 minutes by default) and a refresh token
(`JWT_REFRESH_TTL`, 7 days by default). Each sign-in starts a session, and
a refresh replaces both tokens within the same session. Redis keeps each
session for as long as it can refresh, with the access tokens it issued.
The account Sessions page lists one row per session, idle ones included,
with its sign-in time and the time, IP, and browser of its latest refresh.

- A refresh token works once. Presenting one that was already used means
  a copy is in other hands: the panel answers `401 refresh_token_reused`,
  ends the session for every holder, and records it in the audit log. Two
  refreshes racing with one token count as reuse too: one gets new tokens,
  then the session ends. Browser tabs of the SPAs serialize refreshes with
  Web Locks and read persisted tokens inside the lock. This requires HTTPS
  (or localhost); without Web Locks, the user must sign in again on expiry.
  Switching users resets open pages and prevents pending API requests from
  retrying under the replacement account.
- Logout and the account Sessions page end the whole session: its refresh
  token stops working, and every access token it issued goes on a Redis
  blocklist for the rest of that token's lifetime. Tracked tokens also
  require a live session, so interrupted cleanup cannot leave them usable.
  This also stops core API calls from panel tokens handed to apps by that
  session. An app launch from a token no session issued gets
  `401 session_ended`.
- Refresh tokens from before sessions were tracked this way name no
  session and are refused, so each user signs in again once after the
  upgrade.
- Every route group that accepts a session, `/api/account` included, runs
  the same check on every request: signature, expiry, and audience, then
  the blocklist and tracked session, then a fresh read of the user from
  the database. A revoked session, or one whose user was deleted or
  suspended, gets `401`.
  Access tokens must match the user's current database session version.
  Handlers see the role, email, and username stored in the database, not
  the values in the token.
- An absent user repository or a failed user lookup returns `503`; a
  signed token alone cannot authorize the request.
- The Sessions page marks the session that made the request as current.
- Every role lists and revokes its own sessions at
  `GET /api/auth/me/sessions` and `DELETE /api/auth/me/sessions/{id}`, and
  reads and saves its own interface preferences at
  `GET` and `PUT /api/auth/me/preferences/{app}`. The user comes from the
  session, never from the request, so these reach no other user's data.
  To save, use an app name of 1 to 50 lowercase ASCII letters, digits,
  hyphens or underscores. Send one UTF-8 JSON object with up to 64 keys
  of 1 to 100 Unicode characters each. The panel refuses unpaired
  surrogate escapes and values PostgreSQL cannot store as JSONB.
  The 16 KiB limit includes whitespace. Oversized requests return `413`.
  Invalid edits return `400`. Each save applies all changes or none.
  The limit of 64 stored keys per user applies across all apps, even for
  simultaneous saves. Users at or above the limit can still change
  existing settings.
  Tenants also keep `/api/account/sessions` and `/api/account/preferences`.
- If Redis cannot check revocation, authenticated requests return `503`,
  except that a token a password change invalidated still gets `401`: the
  session version check runs against the database first. Login and token
  refresh also fail while Redis is unavailable.

Changing the login email or password needs the current password, on both
`PUT /api/account/profile` (tenants) and `PUT /api/auth/me` (every role).
Without it the panel answers `422 current_password_required`; with a wrong
one, `403 invalid_current_password`. A refused request changes nothing,
display name included. A display-name change alone needs no password and
never rewrites an unchanged or omitted email. Both routes share a limit of
five password checks per user per minute, including successful checks.
Exhaustion returns `429 credential_check_limited`. If the limit cannot be
checked, credential edits return `503 credential_check_unavailable` without
writing the profile.

An email change ends every other session the user holds and keeps the one
that made it. If the current session cannot be identified or has ended,
no other sessions are revoked. If revocation fails, the panel answers
`503 session_revoke_failed` and keeps the old email.

A password change increments the user's database session version in the
same statement as the password write. Access tokens, refresh tokens, and
pending 2FA challenges carry the version of the user snapshot that
originally authorized them. A mismatch is rejected even during a Redis
outage, after a process crash, or when a login/refresh finishes issuing
tokens after the change. Operator password resets use the same rule.

An owner sets a new password for a reseller by sending `password` (6
characters to 72 bytes) on `PUT /api/admin/resellers/{id}`. It ends that
reseller's sessions the same way. The password and other profile edits in
the request take effect together. An edit that leaves `password` out keeps
the login and the sessions as they are.

Redis session records and refresh tokens are also cleaned up. Cleanup
failures are logged but do not undo the change or leave old tokens usable.
The SPA signs the user out and asks for the new password. Existing tokens
without a version are version zero and remain valid until the user's next
password change. Deploy migration 155 with the updated panel; do not serve
traffic from older panel instances after enabling versioned invalidation.

Known limits:

- There is no email verification. The panel has no mail sender, so a new
  login email takes effect at once and the old address is not told.
- Panel access tokens issued to apps carry the session version and stop
  authorizing core API calls on password change. Existing standalone app
  sessions using direct service credentials are outside core revocation.

## API tokens

API-token authentication returns `503` if either its token repository or
its user repository is not configured.

Tenants create API tokens (`phpt_` prefix) on the account panel's API
Tokens page. A token carries one or more scopes, an optional list of
allowed source CIDRs, and an optional expiry. A request from outside the
allowed CIDRs gets `403`.

Only the `/api/account` routes accept API tokens. Every other
authenticated route group (`/api/admin`, `/api/reseller`, `/api/auth/me`,
`/api/auth/2fa`, `/api/whitelabel`, `/api/apps`) is JWT only and answers
`401` to a token.

Each `/api/account` route declares the scope a token needs to call it.
The check is default-deny: a token gets `403` on a route that declares no
policy, on a path that matches no route, and on the session-only routes
listed below. Browser sessions (JWT) are not limited by scopes. A missing
scope answers `{"error":"insufficient token scope"}`; a route no token may
call answers `{"error":"endpoint not available to api tokens"}`. The
[API Reference](api-reference.md) lists the scopes each route accepts.

| Scope | Grants |
|---|---|
| `dns:read` | DNS zone list, zones, records, zone export, the mail deliverability check, and the nameserver and delegation status. |
| `dns:write` | `dns:read`, plus record create, update, and delete, zone import, and the manual delegation check. |
| `dns:domain:<id>` | Read and write DNS for that one domain. The zone and nameserver lists show only that domain. |
| `files:read` | List, stat, read, and search files, and read directory usage. |
| `files:write` | `files:read`, plus write, mkdir, delete, move, copy, chmod, archive, and extract. |
| `db:read` | List databases and database users, browse tables and rows, read slow queries, export dumps. |
| `db:write` | `db:read`, plus run SQL, import dumps, create and delete databases and database users, change grants, and rotate their passwords. |
| `sites:read` | Read static sites: the live version and its settings, deploys, and kept versions. |
| `sites:deploy` | `sites:read`, plus open a deploy and make a kept version live, on every domain. |
| `sites:domain:<id>` | Read and deploy the static site of that one domain, and nothing else. It must name a domain of the account when the token is created. |
| `account:read` | Read-only access to everything outside DNS, files, and databases: profile, usage, domains and their settings, static sites, mail accounts and forwarders, cron jobs, git repositories, backup list, logs, analytics, webhooks, installed apps. |
| `*` | Every route except the session-only ones. Changes outside DNS, files, databases, and static site deploys, and the backup and mailbox downloads, need it. Turning static hosting on or off and deleting a kept version are such changes. |

Session-only routes refuse every token, `*` included:

- API token list, create, rotate, and delete. A token cannot mint or
  rotate a token, so it can never widen its own scopes or outlive its
  revocation.
- `PUT /api/account/profile`, which can change the login email and
  password.
- Active session list and revoke.
- App launch (`GET /api/account/apps/{app}/session`), which mints a panel
  session token and hands out stored app credentials.

Database passwords that `db:write` creates or rotates only reach the
tenant's own databases, so they stay inside that scope. Mailbox passwords,
protected-directory passwords, and app installs need `*`. `files:write`
can write any file in the tenant's home, including scripts the web server
runs, so treat it as close to full control of the hosted sites.

Domain scopes compare UUID identities: uppercase, compact, braced, and
URN UUID forms accepted at token creation grant the same domain access.
A `sites:domain:<id>` scope naming another account's domain, a deleted
domain, or no domain is refused with `422`, and it is stored with the id
in its canonical form. A domain removed and added again gets a new id, so
an older token does not reach it.

For developers: register every account route through the scoped router in
`core/internal/api/account/handler.go`, with its policy. A route added to
the chi router directly, including a replacement for a declared handler,
is refused to every token, and `TestAccountRoutesDeclareTokenPolicy` fails
until it has a policy. Finish registration before serving requests or
calling `Allowed`; the gate snapshots the final handler bindings once. Then
run `make apiref` in `core/` so the API reference shows the new policy.

## Static account isolation

The panel checks account kind after token scope. A site deployment token
cannot add hostnames or change the canonical redirect. A parked alias is
a name reservation and cannot be managed as a second domain. The panel
validates each name against public suffixes, protected panel hosts and
existing ownership. It reloads the vhost under the account lock before
delivering changes to the node.

The installer and agent restrict the enabled services. Account routes
for mail, databases, runtimes, DNS hosting, cron and application installs
are unavailable. Database constraints also reject incompatible placement,
runtime changes and resource insertion outside the account API.

## Static site deploy tickets

Opening a static site deploy
(`POST /api/account/domains/{id}/static-site/deploys`, a session or a token
with `sites:deploy` or that domain's `sites:domain:<id>`) answers a ticket
that starts with `phsd_`. The ticket is the only credential the routes
under `/api/static-deploys/{id}` take, and they take nothing else: sessions
and API tokens are refused there, and the ticket is refused on every other
route. It appears once, in that answer; the panel stores its SHA-256 and
never logs it. It uploads and finishes its own deploy for one hour, and
until finish is accepted; it reads the deploy's state for 24 hours after
opening. A wrong ticket, another deploy's ticket and an unknown id get the
same `401 invalid_ticket`. A suspended account's tickets get `403`. Once
the API token that opened a deploy is gone, revoked or deleted after it
expired, its ticket gets `401 invalid_ticket` for good; a deploy still
uploading then ends as `cancelled`, while one whose finish was accepted is
applied all the same. An account holds at most ten tickets that still
upload.

Send `Authorization: Bearer <ticket>` on these three routes. The upload
URL in the [customer guide](static-sites.md) contains only the deploy ID.

| Route under `/api/static-deploys/{id}` | Payload |
|---|---|
| `PUT /archive` | Raw bytes, with `Content-Range: bytes start-end/total` (inclusive end) |
| `GET` | No body. Returns state, accepted offset, limits, notices and error |
| `POST /finish` | JSON with `sha256` for the whole archive. A repeat with the same digest is safe |

Each address may make 300 requests a minute to these routes, beside the
panel-wide limit, and a slice is at most 16 MiB. A slice is read whole into
memory before it goes to the node, so each takes a place first: one per
deploy (a second slice of the same deploy gets `409 upload_busy` before
its body is read), two per account, and eight per panel process (128 MiB).
Beyond that the panel answers `429 too_many_uploads` with `Retry-After`.
Each panel process counts its own places. A body must arrive at 32 KiB/s
or faster, after a 30-second allowance; a slower one is cut off with
`408 slice_too_slow`. That is about nine minutes for a 16 MiB slice, so
clients on a slow line should send smaller slices, such as 1 to 4 MiB.
Writing the slice to the node has its own one-minute limit.

That pace applies to whoever connects to the panel. The nginx that
`deploy/panel-https/install.sh` sets up reads a whole request body before it
passes the request on, so behind it a slow client never reaches the panel's
pace: nginx's own timeouts bound the upload (`client_body_timeout`, by default
60 seconds without any data), a slow client holds a connection and a temporary
file of nginx instead of a place in the panel, and the client gets nginx's
`408` page rather than `slice_too_slow`.

A browser page on another origin, such as a billing portal, may call these
routes when its origin is listed in `PHPANEL_UPLOAD_ORIGINS`
(comma-separated, exact origins such as `https://billing.example.com`,
empty by default). Only those routes answer it, also on errors and `429`;
`*` and credentials are never allowed. The panel refuses to start with an
entry that has a path, a wildcard or `null`, or that uses `http` outside
dev mode.

## Tenant resource ownership

Account API routes take resource ids from the URL or the request body:
domains, subdomains, mailboxes, forwarders, DNS records, databases, cron
jobs, installs, API tokens. Each handler loads the row and compares its
owner (the account, or the login user for API tokens) with the caller
before it reads, creates under, or changes anything. Routes that create a
child resource, such as a subdomain or a mailbox, check the parent domain
the same way. Subdomain deletion and installation, and mailbox changes,
exports, imports, usage, and cleanup also require an undeleted parent owned
by the caller, including for legacy rows with inconsistent ownership.
Deleted subdomains cannot be used as installation targets.
A row owned by someone else gets the same `404` as a row
that does not exist, so ids cannot be probed for existence.

## Domain ownership

Adding a domain proves nothing about who controls it, so a domain's mail
stays off until the panel verifies the account owns it: by delegation to the
fleet nameservers, by a TXT record holding the domain's token, by a verified
parent domain of the same account, by an owner-run import, or by an owner.
Until then the panel pushes the domain with its mail routed elsewhere and
flagged unverified, and withholds its forwarders. The agent keeps the domain
out of local delivery, forwarders, sender permissions and DKIM signing, so a
tenant cannot receive, redirect, send or sign mail for a domain it only
claimed. Delegation and TXT records cannot verify a panel, node, branded or
fleet nameserver hostname or any parent of one. The token is random per domain and
shown only to the account that holds it. Website, DNS and certificate service
start at once: they only answer for names the domain's real owner points here.

## Tenant usernames

A tenant's username becomes a Unix account that the agent creates and acts
as with root privileges. Every account-creation path (admin, reseller,
cPanel import, `phpanelctl`) applies the agent's rules before it writes
anything and answers `422` otherwise:

- 1 to 32 characters from `a-z`, `0-9`, `_` and `-`, starting with a
  lowercase letter;
- not a system account or group name that the supported distributions or
  the services the agent manages ship, such as `root`, `www-data`, `mysql`,
  `postgres`, `nginx`, `dovecot` or `nsjail`;
- not starting with `systemd-` or `_`.

The reserved list in `core/internal/service/tenant_username.go` mirrors the
agent's `internal/platform/validate.go`; change both together.

## HTTP rate limits

PH Panel applies a coarse per-IP fixed-window limiter to all HTTP requests after
trusted proxy normalization. The default is `600` requests per minute per client
IP and can be changed with:

```bash
PHPANEL_IP_RATE_LIMIT_PER_MINUTE=600
```

Set the value to `0` to disable the process-local limiter, for example when an
edge proxy or CDN already enforces a stricter policy. If the panel is behind a
reverse proxy, set `PHPANEL_TRUSTED_PROXIES` to the proxy CIDRs so forwarded
client IPs are trusted; otherwise the limiter keys by the direct peer address.
The same address is used for API token IP allowlists, the login failure counter,
the audit log and the session list.

List only addresses of your own proxies, and every proxy in the chain. The panel
reads `X-Forwarded-For` from the right, skips the proxies listed here and takes
the first other address, so entries a client adds itself are ignored. A proxy
must append to the header or replace it, as nginx does with
`$proxy_add_x_forwarded_for`, and never pass it through unchanged.

This limiter and the login failure counter count an IPv6 client by its /64,
since one host often holds a whole /64.

Suspended accounts return `401 invalid_credentials` for a wrong password,
which counts toward the login failure limit. A correct password returns
`403 account_suspended` without increasing or clearing the failure counter.
Attempts count before the password check, so parallel requests cannot exceed
the limit. A correct password for an active account clears only failures
already recorded for that exact username when the check started. It does
not extend the wait for other users. Login requests over 16 KiB return
`413 request_body_too_large`.
Once the client is locked out, both return `429` until the lockout expires.

Admin/reseller mutating endpoints also keep their Redis-backed per-user mutation
limit of 60 per fixed one-minute window. Retrying a refused request does not
extend the window. cPanel archive upload slices do not count against it; the
IP limit and the job's single-upload lock bound them. The IP limiter is a broad
abuse backstop, not a replacement for workflow-specific quotas. An admin or
reseller mutation body over 1 MiB is refused with `413` before a handler reads
it.

The file, database and DNS manager apps serve every tenant from one process,
so they bound what one request can make them hold. An `/api` request body over
32 MiB is refused with `413 request_too_large`, including chunked JSON bodies.
JSON mutations check the complete body before changing data. Trailing
whitespace counts toward the limit; extra JSON values are rejected.

The file manager opens files of up to 16 MiB for preview or editing and answers
`413 file_too_large` above that. Editor saves encode UTF-8 content as base64 so
escaped characters still fit the request limit. `POST /api/files/write` accepts
`encoding: "base64"` with encoded `content`, or plain text when `encoding` is
omitted. Invalid encoding is rejected before writing the file. With
`create: true` it answers `409 already_exists` when the path is in use.
Omitting the flag keeps the normal editor save behavior. Rename, move and
copy also check the destination. Moving an item onto itself does nothing.

Local and WebDAV connections can check a name without listing the folder.
FTP, cPanel and agent connections need a readable listing to distinguish
an unused name from an inaccessible one. The manager reserves a destination
during each change on the same connection. WebDAV requests and local file
creation and copying also refuse replacements at write time. Other operations
can race with writers on another connection.

A direct database query result is limited to 10,000 rows and 32 MiB of encoded
columns and rows, including column names and JSON escapes. A larger result
fails with a message to narrow the query. FTP reads, copies and new archives
stage the file in the service's temporary directory instead of memory. A new
archive over FTP has the same entry count and size limits as extraction.
The manager checks the bytes received and the finished archive size before
uploading, even if a source grew after the directory listing.

## Outbound webhooks

Tenants register webhook URLs for panel events, and operators set the
panel-wide ones. The panel host makes those requests, so every event webhook
delivery is held to a public-only rule:

- Each connection resolves the host and refuses loopback, private (RFC 1918
  and IPv6 unique-local), link-local (which covers the cloud metadata address
  169.254.169.254), CGNAT, multicast, and other special-use addresses. The
  check runs when the connection is made, on every attempt, so a DNS answer
  that changes after the URL was saved does not get past it. Apart from
  well-known NAT64 addresses, IPv6 must be global unicast (`2000::/3`), less
  the IETF protocol block (`2001::/23`, which holds Teredo), 6to4, and the
  documentation ranges.
- The panel host's own interface addresses and every fleet node's address
  (its `ip_address`, `ipv6_address`, and the host in its `agent_url`) are
  refused too, even when public. A webhook therefore cannot target a site
  hosted on the fleet.
  Successful lists are cached for one minute. A rebuild reads the entire
  fleet; a failed or empty DNS lookup for any configured node host fails
  the rebuild and blocks delivery until it succeeds. A node host name that
  does not exist (NXDOMAIN) is skipped with a warning instead when the node's
  literal IPv4 or IPv6 address still covers it; without one the rebuild fails
  closed. Waiting for a rebuild respects each request's deadline. A panel
  behind NAT is covered only for the addresses on its interfaces.
- Only ports 80 and 443 are dialed. A URL saved on another port before this
  rule fails each delivery with `port not allowed` and is not retried.
- Each attempt opens a new connection. All DNS answers are vetted before
  dialing; if one public address is unreachable, another vetted address can
  be tried within the same connection deadline. DNS and connection work are
  bounded even after the HTTP request times out.
- Addresses under the well-known NAT64 prefix are checked against the
  embedded IPv4 destination's address class and the fleet deny list.
- Redirects are not followed. A 3xx is recorded as the delivery's HTTP status
  and is not retried.
- `HTTP_PROXY` and `HTTPS_PROXY` are ignored for these requests; a proxy would
  resolve and connect to the target outside the check.
- Saving a URL whose host is internal on its face fails with
  `webhook_url_not_public`: an address literal in a refused range,
  `localhost`, a single-label name, or a `.local`, `.internal`, or
  `.home.arpa` name. Malformed hostnames or addresses, including a numeric
  spelling such as `127.1`, fail with `invalid_webhook_url`. A port other
  than 80 or 443 fails with `webhook_url_port_not_allowed`. This is for a
  clear answer when saving; the connection-time check is the enforcement.
- The delivery log a tenant reads records only the HTTP status or a fixed
  reason: `blocked address`, `port not allowed`, `timeout`,
  `tls handshake failed`, `connection failed`, `invalid url`, or
  `delivery queue full`. The raw client
  error can name the resolved address or quote what the target sent back, so
  it goes to the panel's debug log only.

There is no switch that lets an event webhook reach a private address.

Alert channel URLs are the exception, because the operator sets them and is
inside the trust boundary. They keep the no-redirect, no-proxy, and
fixed-reason rules, but the address-class rule is lifted entirely: a channel
can reach private, loopback, and link-local addresses, including the cloud
metadata address, the panel host, fleet nodes, and any port. See [Alerting](alerting.md#delivery-target).

Each account can register at most 10 event webhooks, and the panel-wide set is
capped at 10 as well. Creating one past the cap fails with
`webhook_limit_reached`.

Deliveries run on a bounded worker pool rather than one goroutine each. At
most 4 of one account's deliveries run at once and at most 32 in total, with
accounts taking turns for free workers. Up to 1000 deliveries can wait per
account and 10000 in total; a delivery past those limits is not sent and is
recorded as `delivery queue full`. The cPanel import worker delivers the
events it emits through its own pool with the same limits. Each attempt times
out after 5 seconds, and a delivery makes at most three attempts.

## App install HTTPS probes

The app installers probe TLS on port 443 before choosing an HTTPS site URL.
They apply the same address and fleet checks as webhooks, except that all
addresses of the account's own node are allowed, including private addresses
and either address family. The exception includes its `ip_address`,
`ipv6_address`, and every address resolved from its `agent_url` host. Node
lookup, DNS, waiting for the fleet list, and the handshake share a three-second
deadline. A failed lookup or an incomplete fleet list prevents a connection.

## Reporting vulnerabilities

See [`SECURITY.md`](https://github.com/pidginhost/ph-panel/blob/main/SECURITY.md) in the repo root for the reporting channel and disclosure timeline.

## Billing credentials

Use one [service client](service-api.md) per billing integration. A service
credential is a random 256-bit bearer secret with a `phsv_` prefix. Only its
SHA-256 digest and final four characters are stored. The service API checks
the resolved peer address against the credential's allowlist on each request.
Protect the proxy path and restrict access to the panel listeners.

The panel checks the provider's role and active status on each request.
A direct integration uses one static node. Its owner grants a default plan and can grant other static plans individually. Each plan sets its own ceiling.
It cannot place accounts elsewhere if that node fills up. The billing
credential gives no access to the owner's administrative API.
A client can manage only references it created. Use opaque identifiers.
The optional `X-On-Behalf-Of` header is an audit label of up to 64 characters.
It grants no privileges. Service-created accounts have a synthetic mailbox
under `service.invalid` and no interactive login. A site token grants access
only to its site's deployment operations. Never share the billing credential
with a browser, a customer or a build job.
