# 7-E2 send-later burn-in evidence

| Artifact | Filename pattern | Captures |
| --- | --- | --- |
| Schedule + dispatch | `dispatch-ok.log` | row inserted `scheduled` -> claimed `dispatching` -> stamped `dispatched` within one poll of `send_after_at` |
| Cancel before dispatch | `cancel.log` | `status='cancelled'` set; subsequent worker tick is a no-op |
| Transient retry | `retry-transient.log` | first attempt fails (SMTP 4xx), `attempts` incremented, retry backoff matches base 30s + cap 30m |
| Stale dispatching recovery | `stale-recovery.log` | row stuck `dispatching` with `locked_at` older than 15 minutes becomes retryable |
| Terminal error | `delivery-error.log` | row past `send_after_at + 24h` moves to `delivery_error` and no further attempts |
| S/MIME revoked at dispatch | `smime-revoked-dispatch.log` | cert revoked after schedule + before dispatch -> `delivery_error` with audit-log line |
| OpenPGP missing recipient key | `openpgp-missing-recipient.log` | encryption request with no recipient pubkey -> typed UI error, no plaintext send |
| Idempotency replay | `idempotent.log` | duplicate `Email/scheduleSend` with same `idempotency_key` returns the original row |

## Required envelope per file

    PANEL_SHA=<panel HEAD>
    AGENT_SHA=<agent HEAD>
    HOST=<VM hostname (IP)>
    CAPTURED_AT=<UTC ISO 8601>

## Worker log capture

Each scheduled-send capture MUST be paired with the worker log line(s)
that drove the transition. Format:

    YYYY-MM-DDTHH:MM:SSZ webmail.scheduledsend INFO claim id=<uuid> attempt=<n>
    YYYY-MM-DDTHH:MM:SSZ webmail.scheduledsend INFO dispatch_ok id=<uuid>

Capture by tailing the panel's slog JSON output filtered to the
`webmail.scheduledsend` logger.
