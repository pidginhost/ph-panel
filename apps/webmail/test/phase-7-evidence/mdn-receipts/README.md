# 7-E3 return-receipt burn-in evidence

| Artifact | Filename pattern | Captures |
| --- | --- | --- |
| Matched MDN | `matched.log` | inbound `multipart/report` parses, row written to `webmail_message_receipt` with `matched=true` |
| Unmatched MDN | `unmatched.log` | MDN parses but `Original-Message-Id` does not map to any send; row written with `matched=false`; UI does NOT add green check |
| Malformed MIME | `malformed.log` | parser refuses, no row written, audit-log line emitted |
| Duplicate Reporting-Message-Id | `duplicate-reporting.log` | second MDN with the same Reporting-Message-Id collides on the partial unique index; one row retained |
| Forged sender | `forged.log` | MDN matched but the UI badge shows the `reporting_from` value, not the original recipient address |

## Required envelope per file

    PANEL_SHA=<panel HEAD>
    AGENT_SHA=<agent HEAD>
    HOST=<VM hostname (IP)>
    CAPTURED_AT=<UTC ISO 8601>

## UI verification

The "Receipts" tag filter is exercised under the matched + unmatched
captures. The UI MUST display:

- the reporting sender (`reporting_from`), never the requested recipient;
- a generic status badge (`displayed`, `failed`, etc.) from the fixed
  allowlist, never a raw `Disposition` header from the inbound MDN.

7-F1 spot-checks the UI captures for those two invariants.
