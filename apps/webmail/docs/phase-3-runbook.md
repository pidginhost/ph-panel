# Webmail Phase 3 runbook

Operational notes for running the Phase 3 push + live state additions to
`apps/webmail`. See
`../../../docs/superpowers/specs/2026-05-24-webmail-phase-3-push-design.md`
for the design and
`../../../docs/superpowers/plans/2026-05-24-webmail-phase-3-push.md`
for the implementation history.

## Required env vars

All Phase 1 + Phase 2 vars still apply. Phase 3 adds:

- `VAPID_PRIVATE_KEY` (optional): unpadded base64url-encoded P-256 EC
  private scalar (32 raw bytes). Generated with
  `webmail gen-vapid-keys`.
- `VAPID_PUBLIC_KEY` (optional): unpadded base64url-encoded P-256
  uncompressed public point (65 raw bytes, leading `0x04`).
- `VAPID_SUBJECT` (optional): RFC 8292 subject claim. Must start with
  `mailto:` or `https://`; `http://` is rejected.
- `VAPID_KEY_ID` (optional): free-form identifier the server stamps on
  every push_subscription row for rotation diagnostics. Must not
  contain whitespace.

All four must be set together. Missing or invalid VAPID config is
non-fatal -- webmail still boots with the SSE channel only, and
`GET /api/push/public-key` returns 503 so the SPA disables the push UI.
When configured, that endpoint returns `public_key` and `key_id`.

## VAPID key generation

```sh
webmail gen-vapid-keys
```

It prints `VAPID_PRIVATE_KEY`, `VAPID_PUBLIC_KEY`, and a `VAPID_KEY_ID`
derived from the public key, as env lines, without reading any other
config. Add them and `VAPID_SUBJECT` to the webmail env file. The bare-VM
`deploy/bare-vm/install-apps.sh` does this on first install and leaves an
existing pair alone.

## Rotation

To rotate the VAPID keypair:

  1. Update the four env vars on the host. Pick a new `VAPID_KEY_ID`.
  2. Restart webmail.
  3. New subscriptions use the new key immediately. Existing browser
     subscriptions are bound to the public key used when the browser
     subscribed, so deliveries to old rows can return 400/401/403
     depending on the push provider.
  4. Ask affected users to disable and re-enable Notifications. Browsers
     that still have notification permission granted should not show a
     permission prompt again, but the PushManager subscription must be
     recreated under the new public key.

Hard rotation (compromised key): set new VAPID env vars, run a
maintenance query to `DELETE FROM webmail_push_subscription`, and tell
users to disable and re-enable Notifications or clear this site's
notification subscription in the browser. Deleting the server rows does
not remove the browser-side PushManager subscription.

## SSE endpoint

`GET /api/events?stream_token=<aead-sealed-token>`

Tokens are minted via the `EventStreamToken/create` RPC; TTL 120s.
Replay ring keeps the last 60 seconds (cap 256 entries). Reconnects
that fall outside the window get a `resync` event so the SPA
invalidates its caches.

Behind nginx, ensure `proxy_buffering off` for the SSE location so
events flush immediately:

```
location /api/events {
    proxy_pass http://webmail;
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_buffering off;
    chunked_transfer_encoding off;
    proxy_read_timeout 1h;
}
```

Cloudflare / similar CDNs strip Server-Sent Events by default; either
exclude `/api/events` from caching or route around the CDN for the
push subdomain.

## Push delivery semantics

The DeliveryHub fans out to every live subscription for the IDLE
event's account, unless the foreground SSE already has a consumer
for the same (account, mailbox) pair. Outcomes:

  - HTTP 200 / 201: subscription stays live; `last_seen_at` is
    bumped.
  - HTTP 404 / 410: subscription is flagged failed and skipped on
    subsequent rounds. A separate janitor (operator-driven for v1)
    deletes rows whose `failed_at` is older than the grace window.
  - HTTP 401 / 429 / 5xx: transient. v1 has no retry queue; the
    next IDLE event provides the next attempt. Retry-After header
    is parsed but currently only logged.
  - HTTP 413: payload too large. Mailbox-change payloads are
    well under the typical 4 KB push-service cap; if this fires,
    inspect the encoder.
  - HTTP 400 / 403: VAPID misconfig or a row still tied to an old
    application server key. Subscription is kept; verify
    `VAPID_SUBJECT` and key correctness, then re-subscribe affected
    browsers after rotation.

## Background watch limit

The dedicated watcher exists per (session, mailbox) while at least one
SSE stream subscribes. It remains open for 30 seconds after the last
subscriber leaves so the SPA's two-minute stream-token rotation does
not force another IMAP login. Pool eviction, logout, session pruning,
and shutdown close it immediately.

There is no always-on observer in v1. After the linger window ends,
WebPush has no IMAP event source until another foreground stream opens.

## SSE / push observability

The webmail logger emits structured delivery records under:

  - `subsys=push.delivery`: fan-out outcomes, store errors, missed
    deadlines.
  - `subsys=mail.idle`: watcher dial failures, authentication rejection,
    reconnect delay, folder-resolution misses, and close failures.
