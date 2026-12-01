#!/usr/bin/env bash
# phase8-burn-in.sh — operator acceptance runbook for the Phase 7-F1 + Phase 8-H
# webmail burn-in on a live VM.
#
# The burn-in is a manual UI pass (crypto badges, inline decrypt, dark-mode
# toggle, RSVP cards) that cannot be fully automated. This script does the
# parts that CAN be automated — stamp the evidence envelope (panel SHA, agent
# SHA, VM host, UTC) and smoke-check reachability of the webmail + agent DAV
# endpoints — then prints the manual checklist the operator works through and
# records under test/phase-7-evidence/.
#
# Usage:
#   scripts/phase8-burn-in.sh <vm-host> [webmail-url] [agent-dav-url]
#
# Examples:
#   scripts/phase8-burn-in.sh webmail-vm.example.test
#   scripts/phase8-burn-in.sh 192.0.2.10 https://mail.example.test https://dav.example.test
#
# Exit code: 0 if the automated smoke checks pass, 1 if any reachability check
# fails (the manual checklist still prints so the operator can proceed).

set -euo pipefail

VM_HOST="${1:-}"
if [[ -z "${VM_HOST}" ]]; then
  echo "usage: $0 <vm-host> [webmail-url] [agent-dav-url]" >&2
  exit 2
fi
WEBMAIL_URL="${2:-https://${VM_HOST}}"
AGENT_DAV_URL="${3:-}"

# --- evidence envelope (the four fields test/phase-7-evidence requires) -------
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
panel_root="$(cd "${script_dir}/../../.." && pwd)"
agent_root="${panel_root}/../phpanel-server-agent"

git_head() { git -C "$1" rev-parse HEAD 2>/dev/null || echo "unknown"; }
panel_sha="$(git_head "${panel_root}")"
agent_sha="$(git_head "${agent_root}")"
utc_ts="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

echo "================ Phase 7-F1 + 8-H burn-in ================"
echo "VM host        : ${VM_HOST}"
echo "Webmail URL    : ${WEBMAIL_URL}"
echo "Agent DAV URL  : ${AGENT_DAV_URL:-<unset>}"
echo "Panel HEAD     : ${panel_sha}"
echo "Agent HEAD     : ${agent_sha}"
echo "UTC timestamp  : ${utc_ts}"
echo "Record the four fields above with every artifact under"
echo "apps/webmail/test/phase-7-evidence/<stage>/."
echo "========================================================="

# --- automated reachability smoke checks --------------------------------------
rc=0
check_http() {
  local label="$1" url="$2"
  if [[ -z "${url}" ]]; then
    printf '  [skip] %-22s (no url)\n' "${label}"
    return 0
  fi
  # -k: VMs may still serve the bootstrap self-signed cert (AgentDAVInsecureTLS).
  # curl emits "000" for an unreachable host; || true keeps set -e from aborting.
  local code
  code="$(curl -ksS -o /dev/null -w '%{http_code}' --max-time 10 "${url}" 2>/dev/null)" || true
  code="${code:-000}"
  if [[ "${code}" =~ ^[2-4][0-9][0-9]$ ]]; then
    printf '  [ ok ] %-22s -> HTTP %s\n' "${label}" "${code}"
  else
    printf '  [FAIL] %-22s -> %s\n' "${label}" "${code}"
    rc=1
  fi
}

echo
echo "Automated reachability smoke checks:"
check_http "webmail health" "${WEBMAIL_URL%/}/api/health"
check_http "webmail root" "${WEBMAIL_URL}"
check_http "agent DAV" "${AGENT_DAV_URL}"

# --- manual acceptance checklist ----------------------------------------------
cat <<'CHECKLIST'

Manual acceptance checklist — tick each, capturing output/screenshots into the
matching test/phase-7-evidence/<stage>/ dir with the envelope above.

Phase 7-F1 (crypto pass):
  [ ] smime/          Settings -> S/MIME: upload PKCS#12, send signed; the
                      "Signed" badge renders on the receiving mailbox.
  [ ] openpgp/        Settings -> OpenPGP: generate key, send PGP-signed;
                      receive PGP-encrypted and decrypt inline.
  [ ] scheduled-send/ Compose -> schedule +5m; confirm the message lands and
                      the worker log shows dispatch.
  [ ] mdn-receipts/   Send with request-receipt; the MDN UI matches.
  [ ] (templates)     Compose -> insert template; placeholder allowlist holds.

Phase 8-H (UX parity pass):
  [ ] 8-A dark mode   Settings -> Display toggle; persists across reload and
                      cross-tab; every screen renders in both modes.
  [ ] 8-C quick-reply ThreadView footer reply: type, Cmd/Ctrl+Enter sends, ESC
                      discards; the reply threads correctly.
  [ ] 8-D contacts    /contacts: add/edit/delete round-trips to the agent
                      CardDAV backend; compose recipient autocomplete surfaces
                      the contact.
  [ ] 8-F iMIP RSVP   Open a Thunderbird-sent invite: the RSVP card renders;
                      Accept emails the reply and flips the CalDAV PARTSTAT.

Dropped (do not test): 8-B theme manifest, 8-E files screen, 8-G setup wizard.

On completion, run the 7-F2 closeout: verify each evidence subdir has the
required artifacts, record the panel + agent SHAs above in
docs/archive/WEBMAIL_REFACTOR_RESUME.md, and run `make ci` from the repo root.
CHECKLIST

exit "${rc}"
