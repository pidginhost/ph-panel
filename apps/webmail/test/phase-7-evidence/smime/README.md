# 7-C S/MIME burn-in evidence

Drop one file per row below. The expected filename ends in `.log` for
command output, `.har` for HAR captures, or `.png` for UI screenshots.

| Artifact | Filename pattern | Captures |
| --- | --- | --- |
| Cert upload (happy path) | `upload-ok.log` | `Smime/cert/upload` RPC response, audit-log line, `webmail_user_smime_cert` row hash |
| Cert upload (wrong passphrase) | `upload-bad-passphrase.log` | RPC + UI error mapping |
| Cert upload (expired cert) | `upload-expired.log` | RPC refusal + UI error |
| Cert upload (weak key) | `upload-weak-key.log` | RPC refusal + UI error |
| Cert list (UI) | `list.png` | composer cert dropdown with valid + revoked rows |
| Sign-on-send (valid path) | `sign-valid.log` | outbound MIME `Content-Type: multipart/signed` + recipient verify pass |
| Sign-on-send (revoked cert at dispatch) | `sign-revoked.log` | `delivery_error` row in `webmail_scheduled_send` + audit-log line |
| Verify-on-read (matching cert) | `verify-valid.log` | `webmail_signature_record` row, `status='valid'`, UI badge |
| Verify-on-read (modified body) | `verify-invalid.log` | `webmail_signature_record` row, `status='invalid'` |
| Verify-on-read (unknown issuer) | `verify-unknown-issuer.log` | `status='unknown_issuer'` distinct from `invalid` |

## Required envelope per file

Every file MUST begin with the four-line header:

    PANEL_SHA=<git rev-parse HEAD on panel>
    AGENT_SHA=<git rev-parse HEAD on agent>
    HOST=<VM hostname (IP)>
    CAPTURED_AT=<UTC ISO 8601>

## Capture commands

For each row, create the expected file with the four-line header first,
then append the RPC response, audit line, relevant database row, and UI
capture path. Example:

    {
      printf 'PANEL_SHA=%s\n' "$(git rev-parse HEAD)"
      printf 'AGENT_SHA=%s\n' "$(git -C ../phpanel-server-agent rev-parse HEAD)"
      printf 'HOST=%s (%s)\n' "$(hostname -f)" "$(hostname -I | awk '{print $1}')"
      printf 'CAPTURED_AT=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
      # Append the row-specific RPC, audit, and SQL output here.
    } > apps/webmail/test/phase-7-evidence/smime/upload-ok.log

Repeat per row. 7-F1 verifies the header on each artifact.
