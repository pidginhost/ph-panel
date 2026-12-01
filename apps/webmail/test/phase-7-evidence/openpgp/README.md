# 7-D OpenPGP burn-in evidence

| Artifact | Filename pattern | Captures |
| --- | --- | --- |
| Generate (browser) | `generate.har` | HAR showing wrap + upload; private key never leaves the browser in cleartext |
| Generate (server view) | `generate-server.log` | `webmail_user_openpgp_key` row insert; ciphertext + nonce + KDF params present |
| Import recipient key | `ring-import.log` | `webmail_user_openpgp_pubkey_ring` row with `trust_state='trusted'` |
| Encrypt outbound | `encrypt.har` | recipient pubkey fetched, ciphertext built, original plaintext never sent |
| Decrypt inbound | `decrypt.har` | passphrase unwraps private key in-page, message decrypts cleanly |
| Sign (detached) | `sign.log` | signature blob present, verify returns true |
| Verify (matching pubkey) | `verify-valid.log` | trust badge `trusted` |
| Verify (revoked recipient) | `verify-revoked.log` | UI refuses to encrypt, no plaintext leak |
| Logout clears passphrase | `logout-clear.log` | DevTools heap snapshot shows no `Uint8Array` carrying the passphrase post-logout |
| Cross-tab lock | `lock.log` | second tab cannot reuse unwrapped key from first tab |

## Required envelope per file

    PANEL_SHA=<panel HEAD>
    AGENT_SHA=<agent HEAD>
    HOST=<VM hostname (IP)>
    CAPTURED_AT=<UTC ISO 8601>

## Capture notes

- HAR captures use Chromium's "Save all as HAR with content" so the
  ciphertext is part of the artifact; do NOT post-process the HAR.
- The `decrypt.har` capture MUST run on a fresh page load so the
  passphrase prompt is part of the trace.
- 7-F1 spot-checks the HARs for cleartext leakage. Any request or
  response value containing the raw passphrase, an ASCII-armored
  private key, or the known plaintext marker fails the evidence.
  `privkey_ciphertext`, nonce, KDF params, public keys, and encrypted
  MIME bodies are expected.
