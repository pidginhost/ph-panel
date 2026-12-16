#!/usr/bin/env bash
# No network or node. Follow two deploy tickets, restore the first version,
# and prove that failures stop the test before domain removal.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
smoke="$root/scripts/smoke-test-static-sites.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export PATH="$tmp:$PATH" RUN="$tmp" PHPANELCTL_BIN="$tmp/phpanelctl" PHPANEL_STATIC_WAIT=1
export PHPANEL_ACCOUNT_URL=https://panel.example PHPANEL_ACCOUNT_TOKEN=phpt_test=
export PHPANEL_STATIC_DOMAIN_ID=11111111-1111-4111-8111-111111111111
export PHPANEL_STATIC_ACCOUNT_ID=22222222-2222-4222-8222-222222222222
export PHPANEL_STATIC_TO_NODE=33333333-3333-4333-8333-333333333333
export PHPANEL_STATIC_CONFIRM_DELETE=static.example

cat >"$tmp/phpanelctl" <<'STUB'
#!/usr/bin/env bash
set -eu
echo "$*" >>"$RUN/calls"
case "$1" in
  migrate-account)
    [[ "$*" == "migrate-account --to-node $PHPANEL_STATIC_TO_NODE --yes $PHPANEL_STATIC_ACCOUNT_ID" ]]
    echo "  backup:    test-snapshot"
    ;;
  domain-dns-ssl-smoke)
    [[ "$*" == *"--require-renewal-event=true"* && "$*" == *"--require-ssl-mode=acme"* ]]
    ;;
  *) exit 1 ;;
esac
STUB
cat >"$tmp/curl" <<'STUB'
#!/usr/bin/env bash
set -eu
url="${*: -1}"
echo "$url" >>"$RUN/calls"
case "$url" in
  https://panel.example/api/account/*)
    [[ "$(cat)" == "Authorization: Bearer phpt_test=" ]] ;;
  https://panel.example/api/static-deploys/*)
    [[ "$(cat)" == "Authorization: Bearer phsd_test" ]] ;;
esac
case "$url" in
  */domains/"$PHPANEL_STATIC_DOMAIN_ID")
    echo '{"data":{"domain":{"type":"addon","name":"static.example","account_id":"'$PHPANEL_STATIC_ACCOUNT_ID'","ssl_enabled":true,"ssl_mode":"'${MODE:-acme}'"}}}' ;;
  */static-site)
    if [[ "$*" == *"PUT"* ]]; then echo '{"data":{"enabled":true}}'
    elif [[ -s "$RUN/live" ]]; then echo '{"data":{"live":{"id":"'$(cat "$RUN/live")'"}}}'
    else echo '{"data":{"available":true,"enabled":false}}'; fi ;;
  */deploys)
    n=1
    if [[ -s "$RUN/live" ]]; then n=2; fi
    id="44444444-4444-4444-8444-44444444444$n"
    printf '%s' "$id" >"$RUN/id"
    echo '{"data":{"id":"'$id'","ticket":"phsd_test","upload_url":"/api/static-deploys/'$id'"}}' ;;
  */archive)
    [[ "$*" == *'Content-Range: bytes 0-'* && "$*" == *'application/octet-stream'* ]]
    size="$(echo "$*" | sed -E 's#.*bytes 0-[0-9]+/([0-9]+).*#\1#')"
    echo '{"data":{"received_bytes":'$size'}}' ;;
  */finish)
    [[ "$*" == *sha256* ]]
    cp "$RUN/id" "$RUN/live"
    echo '{"data":{"state":"applying"}}' ;;
  */static-deploys/*)
    echo '{"data":{"state":"'${RESULT:-active}'"}}' ;;
  */activate)
    echo '44444444-4444-4444-8444-444444444441' >"$RUN/live"
    echo '{"data":{"live":true}}' ;;
  https://static.example/*)
    v="$(tail -c 2 "$RUN/live" | tr -d '\n' | tail -c 1)"
    case "$url" in
      */old) echo "302 https://static.example/new-$v" ;;
      *) printf 'HTTP/2 200\r\nx-static-version: %s\r\n\r\nversion-%s\n' "$v" "$v" ;;
    esac ;;
  *'?keep_files=true') echo '{"data":{"status":"deleted","files":"kept"}}' ;;
  */agent-files/read*) echo 'version-1' ;;
  *) exit 1 ;;
esac
STUB
chmod +x "$tmp/curl" "$tmp/phpanelctl"
"$smoke" --help >/dev/null
if PHPANEL_STATIC_CONFIRM_DELETE=elsewhere.example "$smoke" >/dev/null 2>&1; then
  echo 'accepted an unrelated domain' >&2
  exit 1
fi
if MODE=custom "$smoke" >/dev/null 2>&1; then
  echo 'accepted a custom certificate for an ACME test' >&2
  exit 1
fi
if grep -q static-site "$tmp/calls"; then exit 1; fi
if RESULT=failed "$smoke" >/dev/null 2>&1; then
  echo 'accepted a failed deploy' >&2
  exit 1
fi
grep -q /finish "$tmp/calls"
if grep -q keep_files "$tmp/calls"; then exit 1; fi
: >"$tmp/live"
"$smoke" >"$tmp/out"
grep -q 'keep_files=true' "$tmp/calls"
grep -q '/agent-files/read' "$tmp/calls"
grep -q 'migrate-account' "$tmp/calls"
grep -q 'domain-dns-ssl-smoke' "$tmp/calls"
grep -q 'ok: kept files' "$tmp/out"
echo 'Static site smoke tests passed'
