# Webmail

PH Panel ships an in-house webmail client (`apps/webmail`): a Go backend
over the tenant's Postfix/Dovecot mailbox with a React PWA front end. It
covers mail, threading, search, server-side drafts, calendar (CalDAV),
contacts (CardDAV), mail filters, S/MIME and OpenPGP, and web push.

## Deployment model

Webmail is a separate service from the panel. It authenticates each user
with their IMAP credentials and stores sessions in the panel's Postgres
database. A deploy that changes webmail-to-core features (for example mail filters) is
therefore **multi-service**: the panel binary and the webmail binary plus
its built SPA all ship together.
Start the upgraded panel and let its database migrations finish before
starting upgraded webmail. Login requires migration 000179.

Run it behind TLS at its own origin. The SPA is served from the same
origin as the API.

Each signed-in session holds one IMAP connection to Dovecot. It closes
at logout, and within about a minute after the session expires or is
revoked, so Dovecot's per-user connection limits track live sessions.
Resetting the mailbox password, or suspending or deleting the mailbox,
revokes its sessions and cancels logins already checking credentials.
Suspending its domain or hosting account refuses sessions until it is
active again.

A browser tab holds the data of one mailbox. Signing out or signing in
drops it. When another tab signs in, the older tab opens the new inbox
instead of saving a draft or uploading an attachment to the new mailbox.
Losing the readable session cookie alone does not force a reload.
The offline cache holds the app shell and static assets only.

Cleanup interrupts active IMAP commands and reconnects without waiting
for a LOGOUT response, so a stalled server cannot hold up other sessions.
Deletion and liveness queries have separate time limits. A blocked deletion
does not prevent connection cleanup; a failed liveness query leaves clients
open until a later pass can confirm their sessions have ended.

## Configuration

Set these in the webmail environment file (for example
`/etc/phpanel/webmail.env`):

| Variable | Purpose |
| --- | --- |
| `CORE_API_URL` | Base URL of the panel API. The panel listens on `7979`, so set `http://localhost:7979` — the `8080` default is wrong for a standard install. |
| `CORE_SERVICE_TOKEN` | Shared bearer token for the webmail-to-core internal filter endpoint. Must be **identical** in the panel env (`/etc/phpanel/env`) and the webmail env. Unset → mail-filter features fail closed. |
| `ENCRYPTION_KEY` | Backs the CalDAV/CardDAV HMAC credential cache and other sealed values. |
| `VAPID_PRIVATE_KEY`, `VAPID_PUBLIC_KEY`, `VAPID_SUBJECT`, `VAPID_KEY_ID` | Web push (RFC 8030 + RFC 8291). Without them the push UI disables itself; `GET /api/push/public-key` returns 503. |
| `TRUSTED_PROXY_CIDRS` | Proxies whose `X-Forwarded-For` and `X-Forwarded-Proto` headers webmail believes. From any other peer both headers are ignored, so a TLS-terminating proxy must be listed: otherwise webmail sees plain HTTP, refuses the SPA's `https` Origin and drops the `Secure` cookie flag. The bare-VM installer sets `127.0.0.1/32`. |

The bare-VM installer auto-provisions a matching `CORE_SERVICE_TOKEN`
into both environment files; pre-existing installs need it added by hand.

## Message display and downloads

Message bodies in supported legacy charsets are decoded to UTF-8 for
display. Attachment downloads retain the original file bytes after MIME
transfer decoding; their listed sizes use those bytes. Corrupt attachment
data produces an error instead of a successful partial download. Messages
nested more than 100 multipart levels deep (Postfix's default
`mime_nesting_limit`) are shown as raw source and their attachments cannot
be downloaded.

## Full-text search

Search uses Dovecot full-text search when the mail node has it. The
supported backend is **fts-flatcurve**, bundled in Dovecot CE 2.4+. The
agent provisions it automatically and version-gated: on Dovecot 2.4+ it
writes the flatcurve config, and on 2.3 it writes nothing and IMAP
`SEARCH` falls back to a server-side scan. The webmail search path is
backend-agnostic, so no webmail setting controls it.

## Web push

Push is W3C Web Push for desktop and mobile **browsers and installed
PWAs**. `webmail gen-vapid-keys` prints a new `VAPID_PRIVATE_KEY`,
`VAPID_PUBLIC_KEY`, and matching `VAPID_KEY_ID` as env lines; add
`VAPID_SUBJECT` (a `mailto:` or `https://` contact) and users subscribe
from `/settings/notifications`. The bare-VM `install-apps.sh` does this on
first install, with `VAPID_SUBJECT=mailto:$PHPANEL_ADMIN_EMAIL` (default
`postmaster@<public-host>`), and never replaces existing keys. Rotating
the key requires a new `VAPID_KEY_ID`; existing browser subscriptions are
bound to the old public key, so affected users must disable and re-enable
notifications.

Deliveries connect straight to the browser's push service on port 443
and only to public addresses. Scoped and deprecated site-local IPv6
addresses are refused. They do not follow redirects and do not
use `HTTP_PROXY` / `HTTPS_PROXY`, so the webmail host needs direct
outbound HTTPS to the push services.

Native mobile push (APNs/FCM) is not implemented; it is a tracked
follow-up.

## Replies and forwards

Reply, Reply all and Forward open the composer with the recipients, the
subject and the quoted message. The quote passes the same sanitiser as the
reading pane and carries no images or sender-defined styles or classes.
Messages allow mailto links and absolute HTTP and HTTPS links to other
hosts. Web links open in a new tab.

Reply uses Reply-To or the sender. Only replies to your own messages
fall back to the original recipients. Quick reply text and recipients
move to the composer without entering browser history. A forward
carries the original attachments. The composer copies them into the new
message, keeps Send disabled until that is done, and names each file it
could not attach. Leaving the composer stops copying the remaining files.
If you return to that open draft, it lists the missing files.
When a message is delivered but its copy cannot be saved
in Sent, webmail says so and does not ask to send it again. An unfinished
message in the composer is saved to Drafts first. Saved drafts do not keep
the link to the conversation.

## Remote images

The image proxy checks the upstream `Content-Type` before reading the
body. If present, it must give a single image type. Empty, repeated or
malformed fields, wildcards and XML image types return HTTP 415.

The proxy serves the type it detects from the image bytes. For unknown
binary formats it uses the declared image type without parameters. If the
server omits `Content-Type`, the proxy must recognize the image. Image
responses use a sandbox policy and `nosniff`.

## Received attachments

Email/get lists each attachment with a `download_url` of the form
`/api/attachment/{mailbox}/{uidvalidity}/{uid}/{part}`. The route needs a
session cookie and reads the part over that session's own IMAP connection.
IDs are mailbox-local: a copied URL can only retrieve the requesting
account's attachment at that tuple, or return 404 if none exists. A restored
session discovers its folders before resolving an uncached mailbox slug.
The download is read-only (the message is not marked read), so it is a plain
GET without the CSRF header.

An unknown text charset leaves the part's bytes in their original charset
without hiding attachments. An unknown transfer encoding still rejects the
part, even when its charset is also unknown or it is a multipart container.
Encoding names accept MIME folding, spaces and tabs around the value;
other whitespace is not stripped to turn an invalid name into a valid one.
The listing and download use the same MIME walker, with at most 100 nested
multipart containers and 1 MiB of headers per part. Reads while scanning
multipart framing and headers are also bounded. Attachments retain their
original bytes after transfer decoding, including attached messages and
text in legacy charsets.

Every download is a forced save that no browser renders:
`Content-Disposition: attachment` with a sanitised UTF-8 filename,
`X-Content-Type-Options: nosniff`, a `sandbox` Content-Security-Policy, and
`Cache-Control: private, no-store`. The content type is
`application/octet-stream` unless the part declares PDF, PNG, JPEG, GIF,
WebP or plain text and its bytes match that type. HTML, SVG and XML
attachments are never served under their own type.

Parts are streamed from IMAP rather than buffered and are capped at 100 MiB.
A larger part is cut off and the transfer aborted, so the browser reports a
failed download instead of saving a truncated file. MIME validation continues
after the requested part: a malformed later part aborts the download, just
as it makes the listing fall back to raw source without attachments.
A failed transfer or MIME parse cancels the IMAP fetch instead of draining
the remaining message; the next mail request reconnects. While a download
streams it holds the session's
IMAP connection: other mail requests from the same session wait for it,
and a client that stops reading for 30 seconds is dropped.

## Calendar limits

A calendar view can cover up to 400 days. It shows at most 2,000
occurrences and 1 MiB of data for one event, and 16 MiB in all. Simple
hourly, minutely and secondly intervals with an explicit count of up to
2,000 and no BY filters can expand. Other subdaily rules and rules with
more than 24 times a day show only the first date. Explicit extra dates
and exclusions still apply. The calendar shows a notice when it leaves
something out. Repeated occurrences carry shortened titles and locations;
the first one keeps the full text for editing.

CalDAV clients receive complete events. When a time-range filter would
cost too much to evaluate for an object, webmail returns the object and
the client filters it.

Invitations and events that use a Windows time zone name, as Outlook and
Exchange write them, are read with the matching IANA zone.

Accepting an invitation stores its event and declining removes it. A
stored event changes only when the invitation names the same UID and
organizer and does not have a lower sequence number. A reply to a single
occurrence leaves the stored series alone. An ambiguous invitation or an
invitation for an event you created also leaves the calendar unchanged.
Webmail still sends the reply, and the invitation card says that the calendar
was not changed.

## Encryption (S/MIME and OpenPGP)

S/MIME signing uses a user-uploaded PKCS#12 certificate; the server
wraps outgoing mail in `multipart/signed`. Inbound S/MIME signatures are
verified each time a message is opened. A message shows as signed only
when the certificate chains to a trusted root and names every From
address, and when the message view shows exactly the parts the
signature covers. Verification uses the reader's interpretation of the
outer MIME headers and boundary; the unsigned second part must remain
hidden signature metadata. A valid signature from a certificate for another
address, or one wrapped in a MIME structure the view would read
differently, shows as an invalid signature. Duplicate From headers are
rejected; quoted mailbox names retain their significant whitespace.
A delayed verification write cannot replace a newer stored verdict.

OpenPGP signing runs in the browser (openpgpjs), where the private key is
unlocked from its passphrase-wrapped bundle and never leaves the client;
the server transmits the resulting cleartext-signed or inline-encrypted
armor as-is.

Webmail checks cleartext OpenPGP signatures in the browser. Verification
requires one From address and a trusted, unrevoked public key saved for
that address. Its fingerprint must match the keyring entry, and the key
must have a valid user ID for the address. A display name alone cannot
identify a sender. Webmail checks signed revocations across saved copies
of the same key. It ignores keys included in the message, even before
the signed text. A lone signed message header stays in the plain text.

A verified message shows only the signed text. A bad signature or a
signature from another sender shows a warning. A key outside the trusted
ring leaves the signature unverified. Webmail rechecks the active
mailbox's keyring when you reopen mail or switch accounts. It hides the
verified badge during a refresh and warns if the refresh fails. The badge
next to the sender only describes the saved key.

Browser-side key management, signing, and decryption require WebCrypto,
available over HTTPS or on localhost. Ordinary mail views and composition
remain usable when WebCrypto is unavailable; crypto operations report an
error when requested.

Import private keys one at a time. Browser-side signing and encryption
also require one key per recipient entry; multi-key blocks are rejected
instead of selecting only the first key.

OpenPGP encrypt-only sends (encryption without a signature) are handled
server-side: the browser posts the body in the clear and the server
encrypts the whole built MIME entity (body and attachments) to the
recipients' trusted public keys, wrapping it in RFC 3156
`multipart/encrypted`. Encryption needs only public keys, so the server
never holds a private key, and unlike the inline path this covers
attachments. The recipients' keys come from the sender's OpenPGP trust
ring; if any recipient has no trusted key the send is refused.

All paths fail closed: a signing request with no usable key, an unarmored
body on the inline path, a sign+encrypt send carrying attachments, or an
encrypt-only send to a recipient with no trusted key is rejected rather
than sent unprotected.

## Storage-locality migration

Webmail calendars, contacts, recipient history, and drafts moved from panel
Postgres to the tenant's node agent. A panel build carrying the Phase 7-A
migrations drops the legacy panel tables, and each drop migration runs an
inlined preflight that refuses to run (failing the deploy) while any
non-deleted mailbox still has legacy rows without a complete
`webmail_migration_ledger` entry for all seven kinds, or whose account has no
`node_id`. This fails closed: unmigrated data is never silently dropped.

Migrate before deploying that build:

1. Run the migrator for the tenants that still have legacy rows:

   ```bash
   phpanelctl migrate-webmail-tenant --tenant <account-id> \
     --email-account <email-account-id> --apply
   # or every active mailbox under the tenant:
   phpanelctl migrate-webmail-tenant --tenant <account-id> --all-active --apply
   ```

   The migrator is idempotent: a kind already marked complete is skipped, and a
   re-run after a failure relies on the agent's import idempotency.

2. Confirm no mailbox will block the drops:

   ```bash
   phpanelctl audit-webmail-migration
   ```

   It exits non-zero and lists the blocking mailboxes with the account and email
   account IDs needed by the migrator. If a blocker says the account has no
   `node_id`, assign the account to a node or delete the legacy rows before
   migrating it. Re-run the migrator for the listed mailboxes, including any
   non-deleted mailbox that `--all-active` does not cover, then re-run the audit
   until it is clean.

3. Deploy the build with the Phase 7-A drops. With a clean audit the preflight
   passes and the legacy tables drop.

## Security

See the [Threat Model](threat-model.md) "Webmail" section for the XSS
(DOMPurify), CSRF (double-submit cookie + Origin allowlist), session and
IMAP-credential handling, push SSRF, and service-token controls.
