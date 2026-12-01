#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

log_file="$tmp/commands.log"
: >"$log_file"

# Stands in for the webmail server. Only /api/health and the JMAP-shaped
# POST /api/rpc exist on the real app; anything else must fail the smoke
# so a script that drifts back to a removed REST route cannot pass.
cat >"$tmp/fake-curl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
out=""
method="GET"
body=""
url=""
csrf=""
mode="${PHPANEL_TEST_WEBMAIL_MODE:-ok}"
while [[ $# -gt 0 ]]; do
  case "$1" in
    -o)
      out="$2"
      shift 2
      ;;
    -X)
      method="$2"
      shift 2
      ;;
    -d)
      body="$2"
      shift 2
      ;;
    -H)
      case "$2" in
        X-CSRF-Token:*) csrf="${2#X-CSRF-Token: }" ;;
      esac
      shift 2
      ;;
    -c|-b|-w)
      shift 2
      ;;
    -sS)
      shift
      ;;
    http*)
      url="$1"
      shift
      ;;
    *)
      shift
      ;;
  esac
done
printf 'curl %s %s %s csrf=%s\n' "$method" "$url" "$body" "$csrf" >>"$PHPANEL_TEST_WEBMAIL_LOG"
case "$url" in
  */api/health)
    printf '{"status":"ok"}' >"$out"
    printf '200'
    ;;
  */api/rpc)
    case "$body" in
      *'"Session/login"'*)
        if [[ "$mode" == "wrong-login-method" ]]; then
          printf '{"method_responses":[["Session/me",{"csrf_token":"csrf-token"},"c0"]]}' >"$out"
        else
          printf '{"method_responses":[["Session/login",{"session_state":"s1","csrf_token":"csrf-token","email":"__smoketest@example.test"},"c0"]]}' >"$out"
        fi
        printf '200'
        ;;
      *'"Mailbox/get"'*)
        if [[ -z "$csrf" ]]; then
          # The real CSRF middleware engages once a session cookie exists.
          printf '{"type":"urn:phpanel:webmail:problem:forbidden","title":"csrf"}' >"$out"
          printf '403'
        elif [[ "$mode" == "wrong-mailbox-method" ]]; then
          printf '{"method_responses":[["Email/get",{"preview":"INBOX unavailable"},"c0"]]}' >"$out"
          printf '200'
        elif [[ "$mode" == "mailbox-problem" ]]; then
          printf '{"method_responses":[["Mailbox/get",{"type":"urn:phpanel:webmail:problem:internalError","title":"imap-store-error"},"c0"]]}' >"$out"
          printf '200'
        elif [[ "$mode" == "problem-text" ]]; then
          printf '{"method_responses":[["Mailbox/get",{"list":[{"id":"1","name":"INBOX"},{"id":"2","name":"urn:phpanel:webmail:problem:archive"}]},"c0"]]}' >"$out"
          printf '200'
        else
          printf '{"method_responses":[["Mailbox/get",{"list":[{"id":"1","name":"INBOX"},{"id":"2","name":"Sent"}]},"c0"]]}' >"$out"
          printf '200'
        fi
        ;;
      *)
        printf '{"method_responses":[["error",{"type":"urn:phpanel:webmail:problem:unknownMethod"},"c0"]]}' >"$out"
        printf '200'
        ;;
    esac
    ;;
  *)
    printf '{"error":"unexpected"}' >"$out"
    printf '404'
    ;;
esac
SH

chmod +x "$tmp/fake-curl"

PHPANEL_WEBMAIL_CURL="$tmp/fake-curl" \
PHPANEL_TEST_WEBMAIL_LOG="$log_file" \
PHPANEL_WEBMAIL_URL="https://webmail.example.test" \
PHPANEL_WEBMAIL_MAILBOX="__smoketest@example.test" \
PHPANEL_WEBMAIL_PASSWORD="secret" \
  "$ROOT_DIR/scripts/smoke-test-webmail.sh" >"$tmp/out"

grep -q "webmail: health ok" "$tmp/out"
grep -q "webmail: login ok" "$tmp/out"
grep -q "webmail: folders visible" "$tmp/out"

# The smoke must drive the RPC endpoint, never the REST routes the app
# dropped when it moved to the JMAP envelope.
grep -q '/api/rpc' "$log_file"
if grep -q '/api/login' "$log_file"; then
  echo "smoke script still calls the removed /api/login route" >&2
  exit 1
fi
if grep -q '/api/folders' "$log_file"; then
  echo "smoke script still calls the removed /api/folders route" >&2
  exit 1
fi
grep -q '"Session/login"' "$log_file"
grep -q '"Mailbox/get"' "$log_file"
grep -q '"using":\["urn:phpanel:webmail:core"\]' "$log_file"
# Mailbox/get must carry the token login handed back, or a real server
# answers 403 and the smoke reports a false pass.
grep -q 'Mailbox/get.*csrf=csrf-token' "$log_file"

assert_smoke_fails() {
  local mode="$1" message="$2"
  if PHPANEL_TEST_WEBMAIL_MODE="$mode" \
     PHPANEL_WEBMAIL_CURL="$tmp/fake-curl" \
     PHPANEL_TEST_WEBMAIL_LOG="$log_file" \
     PHPANEL_WEBMAIL_URL="https://webmail.example.test" \
     PHPANEL_WEBMAIL_MAILBOX="__smoketest@example.test" \
     PHPANEL_WEBMAIL_PASSWORD="secret" \
       "$ROOT_DIR/scripts/smoke-test-webmail.sh" >/dev/null 2>&1; then
    echo "$message" >&2
    exit 1
  fi
}

assert_smoke_fails wrong-login-method \
  "smoke accepted a different method as Session/login"
assert_smoke_fails wrong-mailbox-method \
  "smoke accepted INBOX text from a different method"
assert_smoke_fails mailbox-problem \
  "smoke passed despite a problem response on Mailbox/get"

PHPANEL_TEST_WEBMAIL_MODE=problem-text \
PHPANEL_WEBMAIL_CURL="$tmp/fake-curl" \
PHPANEL_TEST_WEBMAIL_LOG="$log_file" \
PHPANEL_WEBMAIL_URL="https://webmail.example.test" \
PHPANEL_WEBMAIL_MAILBOX="__smoketest@example.test" \
PHPANEL_WEBMAIL_PASSWORD="secret" \
  "$ROOT_DIR/scripts/smoke-test-webmail.sh" >/dev/null

# A method-level problem inside a 200 envelope has to fail the smoke.
cat >"$tmp/fake-curl-problem" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
out=""
url=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    -X|-d|-H|-c|-b|-w) shift 2 ;;
    -sS) shift ;;
    http*) url="$1"; shift ;;
    *) shift ;;
  esac
done
case "$url" in
  */api/health)
    printf '{"status":"ok"}' >"$out"
    printf '200'
    ;;
  *)
    printf '{"method_responses":[["Session/login",{"type":"urn:phpanel:webmail:problem:internalError","title":"imap-store-error"},"c0"]]}' >"$out"
    printf '200'
    ;;
esac
SH
chmod +x "$tmp/fake-curl-problem"

if PHPANEL_WEBMAIL_CURL="$tmp/fake-curl-problem" \
   PHPANEL_TEST_WEBMAIL_LOG="$log_file" \
   PHPANEL_WEBMAIL_URL="https://webmail.example.test" \
   PHPANEL_WEBMAIL_MAILBOX="__smoketest@example.test" \
   PHPANEL_WEBMAIL_PASSWORD="secret" \
     "$ROOT_DIR/scripts/smoke-test-webmail.sh" >/dev/null 2>&1; then
  echo "smoke passed despite a problem response on Session/login" >&2
  exit 1
fi

printf 'webmail smoke tests passed\n'
