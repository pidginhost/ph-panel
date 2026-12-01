# Phase 7 burn-in evidence

This directory captures the artifacts a Phase 7 sign-off run records on
the test VMs (one agent node, one panel + webmail host). Each subdirectory
holds one stage's evidence. The burn-in operator drops command output,
HAR captures, and screenshots into the matching subdirectory; the
README in each subdir documents which artifacts are expected.

Evidence captured here is never committed back to git on a feature
branch -- it lives only on the burn-in operator's working copy. The
`.gitignore` in this directory keeps raw captures out of staged
changes; keep only README files, the ignore file, and the scaffold
contract test tracked. The final `7-F2` documentation step records the
directory path + commit SHA in `docs/archive/WEBMAIL_REFACTOR_RESUME.md`.

## Stage layout

| Subdir | Owner | What lands here |
| --- | --- | --- |
| `smime/` | 7-C | upload refusal cases, cert list, sign-on-send, revoked-at-dispatch, verify-valid, verify-invalid, unknown-issuer output + UI captures |
| `openpgp/` | 7-D | generate, import, sign, verify, encrypt, decrypt, lock, logout-clears-passphrase output + UI captures |
| `scheduled-send/` | 7-E | dispatch, cancel, retry, stale recovery, terminal error, crypto failure, idempotency output + worker logs |
| `mdn-receipts/` | 7-E | matched, unmatched, malformed, duplicate Reporting-Message-ID, and forged-sender MDN rows |

## Required artifacts per stage

Every artifact MUST carry:

- the panel `git rev-parse HEAD` at capture time,
- the agent `git rev-parse HEAD` at capture time,
- the VM hostname (and IP) the capture was taken from,
- the UTC timestamp of capture.

A capture without those four fields is invalid evidence; 7-F1 refuses
to count it.

## Stage acceptance

7-F1 (operator-driven) captures the artifacts described in each
subdir's README. 7-F2 then closes out by:

1. Verifying every subdir has the required artifacts.
2. Recording the panel + agent main tip SHAs in
   `docs/archive/WEBMAIL_REFACTOR_RESUME.md` under "Phase 7 closure".
3. Running `make ci` from the repo root, capturing the output path,
   and recording it in this README.

7-F3 then submits the final codex pass + opens the wrap-up MR.

## Make-ci output path

Recorded by 7-F2 after the final `make ci` run:

    (filled in at 7-F2 capture time; leave empty until then)
