# Threat Model

This model covers the panel, its browser UIs, the panel database, the
panel-to-agent control plane, and bundled app servers. The agent's host
isolation model is documented in the server-agent book.

## Assets

- Owner, reseller, and tenant accounts, sessions, 2FA state, and API tokens.
- The panel CA private key, panel leaf key, bootstrap tokens, and agent
  certificate signing authority.
- Encrypted integration credentials, CSM HMAC secrets, S3 backup credentials,
  and app launch tokens.
- Tenant desired state: domains, DNS records, mailboxes, databases, cron
  jobs, runtime choices, quotas, backup catalog rows, and node placement.
- The integrity of `ApplyChange`, `SyncState`, runtime, backup, and update
  commands sent to agents.

## Trust Boundaries

- Browser to panel HTTP: untrusted clients reach authenticated admin,
  reseller, account, and app-session APIs.
- Panel to Postgres: the database is trusted for durable state, but private
  keys and credentials are encrypted with `ENCRYPTION_KEY`.
- Panel to agent: all normal traffic is mutual TLS; bootstrap is the only
  temporary exception and is constrained by single-use tokens plus CA
  fingerprint pinning.
- Panel to app servers: app launch tokens bind short-lived sessions to an
  account and app; apps must not trust client-supplied account identity.
- Panel to object storage: backups leave the fleet boundary and rely on
  restic encryption plus S3 credential secrecy.
- CSM to panel HTTP: each node's CSM posts findings and verdict callbacks
  to `/api/csm`, outside mTLS. Each request is HMAC-signed with a per-node
  secret the panel issued at install time.

## Primary Threats And Controls

| Threat | Control |
|---|---|
| Tenant claiming a domain it does not control to receive or send its mail | The domain's mail stays off until delegation to the fleet nameservers, a TXT record holding its token, a verified parent, an owner-run import or an owner verifies it. Delegation and TXT records cannot verify panel, node, branded or fleet nameserver hostnames or their parents. The agent drops an unverified domain from delivery, forwarders, sender permissions and DKIM signing. A verification stays until an operator withdraws it, so a lapsed registration keeps its mail. |
| Stolen deploy ticket | The holder can replace the content of one pending upload and finish that deploy. Only status remains after finish. Tickets cannot open deploys or enable hosting. Keep them out of URLs, logs and redirects. For a token-backed upload, revoke its opening token. If finish was accepted, check the live version and restore a trusted release. |
| Compromised site build or edited rules | A site token can publish files and change redirects and headers on its site and the parked names following it. Limit CI to one domain. The tenant worker extracts under quota. The agent validates paths and typed rules, checks the rendered configuration and revalidates kept rules on activation. HTTP-01 stays outside tenant content. |
| Stolen browser session or API token | JWT signing, 2FA support, active-session tracking, a revocation blocklist checked on every route group that accepts a session, rate-limited current-password checks for login email and password changes, a per-user limit on second-factor code checks, database session versions invalidating old tokens and pending 2FA challenges on password changes, per-route API-token scopes (default deny; tokens cannot manage tokens, sessions, or login credentials), allowed-IP checks, logout/rotation paths. |
| Branding the panel's own login page for phishing through a whitelabel client hostname | Only owners and resellers own whitelabel settings; a client hostname must be a DNS name that is not one of the panel's configured hostnames or a name under one, and is unique across owners in any case (unique index). The panel's own hostnames always get the installation branding. See [Operator Guide](operator-guide.md#reseller-client-hostnames). |
| Cross-site scripting in panel SPAs | CSP with `script-src 'self'`, no framing, `nosniff`, strict referrer policy, and server-side authz on every mutation. |
| Clickjacking or opener attacks | `X-Frame-Options: DENY`, `frame-ancestors 'none'`, and `Cross-Origin-Opener-Policy: same-origin`. |
| Forged agent callback or heartbeat | Agent client certificates are signed by the panel CA and mapped to node UUIDs. The TLS handshake accepts only the leaf recorded for the node (plus, for 72 hours after a renewal, the leaf it replaced) and rejects revoked or deleted nodes, so a copy of an older leaf stops working after a renewal or re-bootstrap. |
| Compromised agent answering for another node | Every panel dial to an agent requires the agent leaf's CN to be the dialed node's id, so redirecting a node's `agent_url` to another enrolled agent fails the handshake. |
| Compromised agent reporting on another node's tenants | Every control request is bound to the caller's leaf CN. Usage, certificate, and mailbox figures from events are applied only to resources homed on the reporting node, so one node cannot suspend, relabel, or skew a tenant on another. |
| Forged or replayed CSM finding or verdict | Findings and verdict requests must carry an HMAC-SHA256 signature under the node's own secret, so a node can only report for itself. A verdict request must carry a fresh nonce and a timestamp within 5 minutes; a nonce is answered once per node. The verdict reply is signed and echoes the nonce, so an on-path attacker cannot turn a block into an allow. Any refusal makes CSM block, never allow. |
| Compromised bootstrap token | Tokens are SHA-256 hashed at rest, single-use, short-lived, and paired with the agent's pinned panel CA fingerprint. |
| Panel database disclosure | Sensitive columns are AES-256-GCM encrypted; bootstrap tokens are hashed; JWT/session secrets are not stored in the DB. |
| Unauthorized tenant state change | Role-specific APIs, account ownership checks, audit logging, and agent-side tenant confinement on every file/database operation. |
| Server-side request forgery through event webhooks | Every delivery connection resolves and vets the target, refusing loopback, private, link-local, and other non-public addresses, the panel host's and fleet nodes' own addresses, and any port but 80 and 443; redirects are not followed and proxies are ignored. The tenant reads back only a status code or a fixed reason, never the client's error text. Endpoints are capped per account and deliveries run on a bounded worker pool. Operator-set alert channels may reach any address but keep the redirect, proxy, and error-text rules. See [Security](security.md#outbound-webhooks). |
| Spoofed `Host` on an app launch steering the app's panel access token | Launch tokens take every panel URL from `PHPANEL_ACCOUNT_PUBLIC_URL`; core mints none while it is unset. |
| Spoofed `Host` on an app launch steering the app's panel access token | Launch tokens take every panel URL from `PHPANEL_ACCOUNT_PUBLIC_URL`; core mints none while it is unset or is not an HTTP(S) origin. |
| Replayed or cross-site app launch | An app accepts a launch form only from the panel's normalized HTTP(S) origin. It checks expiry and consumes each token's `jti` atomically before opening a service connection. |
| Launch token that reaches the panel VM filesystem | The file-manager web server never builds a local adapter, and the local adapter refuses a filesystem root. Core stores and launches only the per-app connection protocols listed in `docs/app-contracts.md`. |
| Backup catalog or restore misuse | Restore requires a successful catalog row and a suspended account; backup/restore/forget operations emit node events. |
| Supply-chain vulnerability in Go dependencies | `gosec` and `govulncheck` run as blocking CI jobs for panel backend changes. |

## Webmail

The `apps/webmail` service authenticates against the mailbox's IMAP
credentials and runs as a separate process with its own Postgres
database. Its browser-facing surface adds the following controls.

| Threat | Mitigation |
| --- | --- |
| XSS via HTML mail | Inbound HTML is sanitised in the browser with DOMPurify against a strict tag/attribute allowlist (`frontend/src/lib/htmlsafe.ts`), then re-walked through an inert `DOMParser` document (never `innerHTML`) to force `rel="noopener noreferrer"` on links, strip tracking pixels, and proxy or block remote images. `<script>`, `<style>`, inline styles, `<iframe>`, event handlers, and `javascript:`/`data:` URLs are dropped. As a second layer the sanitised body renders inside a sandboxed `<iframe>` (no scripts, no same-origin, no top navigation; links may only open a new tab), so markup that survives sanitisation still cannot execute. The allowlist is locked by tests that replay the OWASP XSS filter-evasion fixtures (`test/fixtures/xss/`) plus mutation/obfuscation vectors and assert the sanitiser output is inert. |
| Stored XSS via attachments | Attachments are served from the webmail origin, so every download response is one no browser renders: `Content-Disposition: attachment` with a sanitised filename, `nosniff`, a `sandbox` CSP, and `application/octet-stream` unless the declared type is on a short passive allowlist (PDF, PNG, JPEG, GIF, WebP, plain text) and the bytes sniff as that type. HTML, SVG and XML are never served under their own type. The part is read over the requesting session's own IMAP connection. IDs are mailbox-local: a copied URL can only return the requesting account's attachment at that tuple, or 404 if none exists. |
| Hostile or malformed MIME | The inbound-message parser, RFC 2047 header decoder, and address parser run on untrusted fetched mail. Each is continuously fuzzed (`FuzzParseDisplayParts`, `FuzzDecodeHeader`, `FuzzParseMailbox`) to assert no panic, bounded output growth (no allocation bomb), and no structurally impossible result; a parse failure falls back to treating the body as plain text. |
| Hostile headers stalling the mailbox | Threading reads every message's References, In-Reply-To, and Subject, all chosen by the sender. References accept message IDs in the same atom and domain-literal syntax as IMAP envelopes. Each message keeps at most its 64 closest references, independently of other mail, so unrelated messages cannot rename or split a conversation by consuming its reference allowance. Linking, loop checks, and subject normalisation run in linear or near-linear time. Header scans, graph walks, and sorts check cancellation during a build, and cancelled results are discarded. |
| Thread-cache exhaustion | Cached thread lists have global and per-account byte limits. Each account also gets at most a quarter of the entry capacity, so many small lists cannot consume every cache slot. Unsupported sort properties and oversized comparator lists are rejected before mailbox access. |
| Sieve injection via mail-filter rules | Tenant filter rules become a Sieve script the mail node executes. The panel validator (`core/internal/api/account/email_filters.go`) rejects CR/LF in any field, caps lengths, and constrains field/operator/action to fixed enums (fuzzed by `FuzzNormalizeEmailFilter`); the agent generator additionally escapes Sieve quoted strings and is fuzzed to prove no value can break out of its quotes. |
| Mailbox password guessing | `Session/login` and CalDAV/CardDAV Basic auth share one limiter. Every attempt counts against the client network (the IPv4 address, or the IPv6 /64) and against the target mailbox; five failures, each within a minute of the last, lock that key for a minute. A slot is reserved before checking the credential cache or IMAP, so parallel requests cannot outrun the count, and a successful login clears only the failures of its own client and mailbox. A locked mailbox still accepts logins from a client network that signed in to it in the last 30 days, so strangers cannot lock the owner out; that network keeps its own limit, and every other address is refused until the minute passes. Mail clients talking to Dovecot directly are not affected. |
| CSRF | Double-submit cookie: a `phpanel_webmail_csrf` cookie must match a request header on every mutating call; a mismatch or missing token returns 403. An `Origin` check accepts the webmail origin and configured panel origin. Opaque (`null`) and malformed origins return 403. The one exemption, a `Session/me`-only batch that re-issues a missing csrf cookie after a hard refresh, requires an accepted `Origin`. The session cookie is `HttpOnly`, `Secure`, `SameSite=Lax`. |
| Cross-origin abuse | `Content-Security-Policy`, `Cross-Origin-Opener-Policy: same-origin`, and `Cross-Origin-Resource-Policy: same-origin` headers are set; the panel origin is interpolated into the CSP. |
| IMAP credential exposure | Credentials live in the server-side session and are revealed only per request to dial IMAP/SMTP; they are not stored in the webmail database in plaintext. |
| Session outliving the mailbox password | A database trigger deletes sessions and changes the mailbox's login version when its password changes or it leaves the active state. Login captures that version before IMAP authentication and rechecks it under a row lock before creating a session, so an in-flight login cannot bypass revocation. New requests require an active mailbox, domain and hosting account. A successful sweep closes ended sessions' IMAP connections within about a minute. |
| Forged S/MIME "Signed" badge | An inbound signature is reported valid only when the signer certificate chains to a trusted root for email protection, the signature covers the signed part, and every address in a single From header appears in the signer certificate. Quoted mailbox names are compared without discarding meaningful whitespace. The From header sits outside the signed part, so without that last check any holder of a trusted certificate could badge mail from anyone. The display check uses the reader's parsed outer headers and boundary to match the first part to the signed entity, requires the unsigned second part to remain hidden signature metadata, and rejects extra parts or a view that would fall back to raw source. Verification reruns on every read and the stored badge follows the newest verification time, even when writes arrive out of order. |
| Mis-sent crypto (believed signed/encrypted but not) | The SMTP Sender fails closed: S/MIME signing with no active certificate, an OpenPGP sign/encrypt request whose body is not armored on the inline path, a sign+encrypt send carrying (cleartext) attachments, and a server-side encrypt where any recipient has no trusted key are all rejected before submission rather than sent unprotected. |
| OpenPGP key custody on the server | Server-side PGP/MIME encryption (encrypt-only sends) uses only the recipients' public keys from the sender's trust ring; the server never holds an OpenPGP private key. Signing remains in the browser, where the private key is unwrapped from its Argon2id-derived AES-GCM bundle and never sent to the server. The server does process message plaintext during composition (drafts autosave in the clear) and at encryption time, so PGP/MIME here protects the message in transit and at rest for the recipient, not against a compromised webmail server; full end-to-end (encrypted drafts + in-browser assembly) is a tracked future project. |
| Push endpoint SSRF | `PushSubscription/upsert` validates the endpoint URL: HTTPS only, default port only, no private/reserved IP literals or private-use hostnames. Delivery enforces the same address policy when each connection is made, on the resolved address, so a name that resolves or later re-resolves to a non-public address is refused. Redirects are not followed and `HTTP_PROXY` / `HTTPS_PROXY` are ignored. |
| Push fan-out abuse | An account can hold at most 20 live push subscriptions; subscribing another browser past that is refused with a clear error. Delivery lets one account hold at most two of the shared send slots at a time, so a tenant whose push endpoints hang cannot delay notifications for everyone else. |
| Agent DAV impersonation | Webmail's DAV clients dial the one configured agent DAV URL and verify its certificate against that host name or `WEBMAIL_AGENT_DAV_TLS_SERVER_NAME`; the DAV listener serves the managed host certificate, not a panel-CA node leaf, so the node-id pin of the agent gRPC channel does not apply. |
| Service-to-core abuse | The webmail-to-core internal filter endpoint is guarded by a shared `CORE_SERVICE_TOKEN` (SHA-256 constant-time compare, fail-closed when unset); webmail maps the IMAP session to the owning core email account server-to-server. Core serves filters only for active mailboxes. |

## Assumptions

- Operators protect `ENCRYPTION_KEY`, `JWT_SECRET`, Postgres credentials,
  and the panel host's root account.
- Production deployments terminate TLS before or at the panel. HSTS is sent
  only when the request is already HTTPS or marked `X-Forwarded-Proto=https`.
- Agents are provisioned only from trusted panel-issued bootstrap commands.
- Tenants are mutually untrusted; resellers are trusted only for accounts
  they own.
- Redis is available. While it is down, an access token issued before the
  outage is accepted without the revocation check until it expires; no new
  session can start. See [Security](security.md#browser-sessions).

## Out Of Scope

- Malicious operators with database superuser access and `ENCRYPTION_KEY`.
- Physical compromise of the panel or agent host.
- Vulnerabilities in customer application code, except where PH Panel
  isolation or control-plane boundaries fail.
- Full panel high availability. The single-panel deployment model treats
  Postgres backups and disaster recovery as the availability control.

## Compromised service credential

An attacker on an allowed network can create or remove accounts, change
limits and holds, transfer accounts and publish code to sites belonging to
the client. A stolen credential can also issue longer-lived site tokens.

1. Pause the client with `phpanelctl service-client pause --client "$CLIENT"`.
   Sites remain online. Preserve the audit log and identify the first suspect request.
2. Revoke the exposed key. To revoke its derived tokens and cancel open
   tickets from the incident window include the earliest suspect UTC time.
   Use `phpanelctl service-client revoke --client "$CLIENT" --credential "$KEY" --also-created-since "$SINCE_RFC3339"`.
3. Inspect already claimed deployments and live versions. Check aliases,
   transfers, limits, removals and billing holds against billing records.
   Restore known good versions and recover missing data from backups as needed.
4. Secure the issuing host and source networks, issue a replacement credential
   and update the billing backend. Resume with
   `phpanelctl service-client resume --client "$CLIENT"`. Verify a read and
   monitor audit entries for the new credential.
