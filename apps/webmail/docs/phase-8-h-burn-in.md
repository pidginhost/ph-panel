# Webmail Phase 8-H burn-in and sign-off

Operator-driven burn-in for the `apps/webmail` service before a release
tag. It folds in the Phase 7-F1 crypto burn-in. Run on the test VMs (one
panel + webmail host, one agent node) against a real Postfix + Dovecot mail
node, not a mock. Record pass/fail per section; any fail blocks sign-off.

This runbook covers behaviour that unit and integration tests cannot
fully exercise: a live IMAP/SMTP path, a real Dovecot full-text index,
browser push delivery, and the in-browser OpenPGP/S-MIME crypto.

## Prerequisites

- Panel + agent + webmail deployed from the release branch; both
  services `active`.
- `CORE_SERVICE_TOKEN` identical in `/etc/phpanel/env` and
  `/etc/phpanel/webmail.env`; `CORE_API_URL` points at the panel
  (`http://localhost:7979`).
- VAPID keys set in `webmail.env` (`VAPID_PRIVATE_KEY`,
  `VAPID_PUBLIC_KEY`, `VAPID_SUBJECT`, `VAPID_KEY_ID`).
- At least one mailbox with: an uploaded S/MIME PKCS#12 cert, an OpenPGP
  keypair, and a second mailbox to receive test mail.
- A browser that supports the Notifications + Push APIs over HTTPS.

## 1. Phase 7 crypto send paths

S/MIME:

- [ ] With an active cert on the identity, send a message with S/MIME
  signing on. Confirm the recipient sees a `multipart/signed` message
  and the signature verifies (per-message trust badge shows verified on
  re-open).
- [ ] Remove / disable the identity's active cert. Confirm the compose
  S/MIME toggle is hidden, and that a forced send with the bit set is
  rejected (`smime_signing_unavailable`) rather than going out unsigned.

OpenPGP:

- [ ] Send a sign-only (cleartext-signed) message; confirm the body
  carries a `BEGIN PGP SIGNED MESSAGE` block and the recipient verifies
  it.
- [ ] Send an encrypted message to a recipient whose public key is
  loaded; confirm the recipient decrypts it and the PgpBody surface
  decrypts it on re-open.
- [ ] Attempt to send an encrypted message with an attachment. Confirm
  it is rejected (`openpgp_encrypt_attachments_unsupported`) — the
  inline path cannot encrypt attachments, so this must fail closed.
- [ ] Confirm a malformed/unarmored body with an OpenPGP bit set is
  rejected (`openpgp_body_not_armored`) and nothing leaves cleartext.

## 2. Full-text search (fts-flatcurve)

Only meaningful on a Dovecot 2.4+ host (flatcurve ships in CE 2.4+).

- [ ] Confirm Dovecot version: `dovecot --version` reports `2.4.x`.
- [ ] Confirm the agent wrote `/etc/dovecot/conf.d/99.5-phpanel-fts.conf`
  and `doveconf -n` parses cleanly (no errors) and lists the `flatcurve`
  fts driver.
- [ ] Deliver a few messages, then run a body search in webmail for a
  distinctive token; confirm hits return and that results past the first
  page also match (index, not a capped scan).
- [ ] On a 2.3 host, confirm NO fts conf file is written and body search
  still works via the plain-SEARCH fallback.

## 3. Web push (RFC 8030 + VAPID)

- [ ] In `/settings/notifications`, subscribe; confirm the browser
  registers and `PushSubscription/upsert` succeeds.
- [ ] With the tab backgrounded, deliver mail to the active mailbox;
  confirm a desktop notification arrives and clicking it focuses the
  app.
- [ ] Unsubscribe; confirm `PushSubscription/delete` and that no further
  notifications arrive.
- [ ] Confirm `GET /api/push/public-key` returns the VAPID key (and 503
  when the keys are unset).

Note: native mobile push (APNs/FCM) is deferred and out of scope here.

## 4. Accessibility and i18n

- [ ] Keyboard-only pass through login, inbox, compose, settings: every
  control reachable and operable, visible focus ring throughout.
- [ ] Screen-reader smoke (VoiceOver/NVDA) on inbox + compose: labelled
  controls, sensible reading order.
- [ ] Switch the UI language and confirm the converted surfaces render
  in the selected language and persist across reload.

## 5. Core mail + calendar + contacts + filters

- [ ] Send / reply / forward / attachments round-trip against the live
  node.
- [ ] Download a received PDF and a received `.html` attachment from the
  message view. Both save as files with their original names, the HTML one
  never opens in a tab, the message stays unread, and the same download URL
  opened in a second mailbox's session returns 404.
- [ ] Delete / move / archive (single + bulk) reflect on the server.
- [ ] Folder create / rename / delete via the sidebar.
- [ ] Calendar event create / edit / delete; iMIP invite + RSVP.
- [ ] Contacts CRUD via the CardDAV-backed SPA.
- [ ] Mail filters (8-K) save and re-render the managed Sieve script on
  the node; a matching message is filed/redirected/discarded as set.

## 6. Regression + resource

- [ ] No panics or 5xx in the webmail logs over a 24h soak.
- [ ] IMAP IDLE reconnect after a forced Dovecot restart.
- [ ] Memory/file-descriptor counts stable over the soak.

## Sign-off

Record the date, branch, commit, VM, Dovecot version, and the operator
who ran it. File the completed checklist alongside the prior phase
evidence under `/srv/phpanel/dist/release-evidence/`.
