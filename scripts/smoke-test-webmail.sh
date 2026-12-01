#!/usr/bin/env bash
set -euo pipefail

WEBMAIL_URL="${PHPANEL_WEBMAIL_URL:-}"
MAILBOX="${PHPANEL_WEBMAIL_MAILBOX:-}"
PASSWORD="${PHPANEL_WEBMAIL_PASSWORD:-}"
CURL="${PHPANEL_WEBMAIL_CURL:-curl}"
CURL_INSECURE="${PHPANEL_WEBMAIL_CURL_INSECURE:-0}"

usage() {
  cat <<USAGE
usage: PHPANEL_WEBMAIL_URL=... PHPANEL_WEBMAIL_MAILBOX=... PHPANEL_WEBMAIL_PASSWORD=... $0

Logs into the webmail app and verifies the authenticated folder list is usable.

The app speaks a JMAP-shaped envelope on a single POST /api/rpc endpoint;
this drives Session/login followed by Mailbox/get. The IMAP and SMTP hosts
are server-side configuration (IMAP_HOST / SMTP_HOST on the webmail unit),
not login parameters, so there is nothing to override from here.

Required environment:
  PHPANEL_WEBMAIL_URL        base URL for the webmail app
  PHPANEL_WEBMAIL_MAILBOX    mailbox address used for login
  PHPANEL_WEBMAIL_PASSWORD   mailbox password

Optional:
  PHPANEL_WEBMAIL_CURL       default: curl
  PHPANEL_WEBMAIL_CURL_INSECURE=1 passes -k to curl
USAGE
}

die() {
  echo "webmail smoke: $*" >&2
  exit 1
}

require_env() {
  local name="$1"
  if [[ -z "${!name:-}" ]]; then
    die "$name is required"
  fi
}

json_string() {
  local s="$1"
  s="${s//\\/\\\\}"
  s="${s//\"/\\\"}"
  s="${s//$'\n'/\\n}"
  printf '"%s"' "$s"
}

# request <method> <path> [body] [extra-header]
request() {
  local method="$1"
  local path="$2"
  local body="${3:-}"
  local extra_header="${4:-}"
  local out
  out="$(mktemp)"
  local -a args=(-sS -o "$out" -w '%{http_code}' -b "$COOKIE_JAR" -c "$COOKIE_JAR" -X "$method")
  if [[ "$CURL_INSECURE" == "1" ]]; then
    args+=(-k)
  fi
  # The RPC handler rejects a cross-origin POST, so present the app's own
  # origin the way the SPA does.
  args+=(-H "Origin: $BASE_URL")
  if [[ -n "$extra_header" ]]; then
    args+=(-H "$extra_header")
  fi
  if [[ -n "$body" ]]; then
    args+=(-H "Content-Type: application/json" -d "$body")
  fi
  local code
  code="$("$CURL" "${args[@]}" "$BASE_URL$path")"
  printf '%s\t%s\n' "$code" "$out"
}

# rpc_envelope <method> <args-json>
rpc_envelope() {
  printf '{"using":["urn:phpanel:webmail:core"],"method_calls":[[%s,%s,"c0"]]}' \
    "$(json_string "$1")" "$2"
}

# A method that fails comes back inside the envelope as a problem object
# with a "type" of urn:phpanel:webmail:problem:... — HTTP is still 200, so
# the status code alone proves nothing.
rpc_failed() {
  grep -q '"type"[[:space:]]*:[[:space:]]*"urn:phpanel:webmail:problem:' <<<"$1"
}

rpc_has_method_response() {
  local method="$1" body="$2" compact
  compact="$(printf '%s' "$body" | tr -d '[:space:]')"
  [[ "$compact" == *"[[\"${method}\","* ]]
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi

require_env WEBMAIL_URL
require_env MAILBOX
require_env PASSWORD

BASE_URL="${WEBMAIL_URL%/}"
COOKIE_JAR="$(mktemp)"
trap 'rm -f "$COOKIE_JAR"' EXIT

read -r code body_file < <(request "GET" "/api/health")
if [[ "$code" != "200" ]]; then
  cat "$body_file" >&2 || true
  die "expected /api/health to return 200, got $code"
fi
rm -f "$body_file"
printf 'webmail: health ok\n'

login_args="$(printf '{"email":%s,"password":%s}' \
  "$(json_string "$MAILBOX")" "$(json_string "$PASSWORD")")"

read -r code body_file < <(request "POST" "/api/rpc" "$(rpc_envelope "Session/login" "$login_args")")
login_body_text="$(cat "$body_file")"
rm -f "$body_file"
if [[ "$code" != "200" ]]; then
  printf '%s\n' "$login_body_text" >&2
  die "expected /api/rpc Session/login to return 200, got $code"
fi
if rpc_failed "$login_body_text"; then
  printf '%s\n' "$login_body_text" >&2
  die "Session/login returned a problem response"
fi
if ! rpc_has_method_response "Session/login" "$login_body_text"; then
  printf '%s\n' "$login_body_text" >&2
  die "Session/login response envelope did not contain Session/login"
fi
csrf="$(printf '%s\n' "$login_body_text" | sed -n 's/.*"csrf_token"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -1)"
if [[ -z "$csrf" ]]; then
  printf '%s\n' "$login_body_text" >&2
  die "login response did not include csrf_token"
fi
printf 'webmail: login ok\n'

# Now that a session cookie exists the CSRF middleware engages, so mirror
# the token the way the SPA does.
read -r code body_file < <(request "POST" "/api/rpc" \
  "$(rpc_envelope "Mailbox/get" '{"ids":null}')" "X-CSRF-Token: $csrf")
folders_body="$(cat "$body_file")"
rm -f "$body_file"
if [[ "$code" != "200" ]]; then
  printf '%s\n' "$folders_body" >&2
  die "expected /api/rpc Mailbox/get to return 200, got $code"
fi
if rpc_failed "$folders_body"; then
  printf '%s\n' "$folders_body" >&2
  die "Mailbox/get returned a problem response"
fi
if ! rpc_has_method_response "Mailbox/get" "$folders_body"; then
  printf '%s\n' "$folders_body" >&2
  die "Mailbox/get response envelope did not contain Mailbox/get"
fi
if ! grep -q '"name"[[:space:]]*:[[:space:]]*"INBOX"' <<<"$folders_body"; then
  printf '%s\n' "$folders_body" >&2
  die "folder list did not include INBOX"
fi
printf 'webmail: folders visible\n'
printf 'webmail smoke passed\n'
