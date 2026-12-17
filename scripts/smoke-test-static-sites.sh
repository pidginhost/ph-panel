#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'HELP'
Run on a validation panel with two static-capable nodes, working backups,
DNS routed to the active node and HTTP-01 renewal due during this test.
This test MOVES THE WHOLE ACCOUNT and DELETES ITS ADDON DOMAIN, including
mail and subdomains. Use a disposable account. It is left on the new node.

Required environment:
  PHPANEL_ACCOUNT_URL             account origin, e.g. https://panel.example
  PHPANEL_ACCOUNT_TOKEN           disposable account's full-access API token
  PHPANEL_STATIC_ACCOUNT_ID       disposable account UUID
  PHPANEL_STATIC_DOMAIN_ID        fresh addon domain UUID, ACME enabled
  PHPANEL_STATIC_TO_NODE          destination node UUID
  PHPANEL_STATIC_CONFIRM_DELETE   exact addon hostname to remove

Optional:
  PHPANELCTL_BIN                  path to configured phpanelctl
  PHPANEL_STATIC_WAIT             seconds to wait for renewal (default 600)
Requires curl, tar, jq, sha256sum and the same panel configuration as phpanelctl.
HELP
}

die() { echo "static sites: $*" >&2; exit 1; }
if [[ "${1:-}" == -h || "${1:-}" == --help ]]; then usage; exit 0; fi
[[ $# == 0 ]] || die 'unexpected arguments (see --help)'
origin="${PHPANEL_ACCOUNT_URL:-}"
account="${PHPANEL_STATIC_ACCOUNT_ID:-}"
domain="${PHPANEL_STATIC_DOMAIN_ID:-}"
dest="${PHPANEL_STATIC_TO_NODE:-}"
host="${PHPANEL_STATIC_CONFIRM_DELETE:-}"
ctl="${PHPANELCTL_BIN:-phpanelctl}"
wait="${PHPANEL_STATIC_WAIT:-600}"
token="${PHPANEL_ACCOUNT_TOKEN:-}"
unset PHPANEL_ACCOUNT_TOKEN
[[ "$origin" =~ ^https://[a-zA-Z0-9.-]+(:[0-9]+)?$ ]] || die 'expected an HTTPS account origin'
[[ "$token" =~ ^phpt_[A-Za-z0-9_-]+=?$ ]] || die 'missing or malformed account token'
[[ "$wait" =~ ^[1-9][0-9]*$ ]] || die 'invalid renewal wait'
[[ "$host" =~ ^[a-z0-9-]+(\.[a-z0-9-]+)+$ ]] || die 'set PHPANEL_STATIC_CONFIRM_DELETE to the disposable addon hostname'
for id in "$account" "$domain" "$dest"; do
  [[ "$id" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] || die 'set the three UUIDs (see --help)'
done
for tool in curl jq tar sha256sum "$ctl"; do command -v "$tool" >/dev/null || die "missing $tool"; done
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
base="$origin/api/account/domains/$domain"
site="$base/static-site"
http=(curl -q -fsS --connect-timeout 10 --max-time 90)
# Pass secrets on stdin, never in the process list. Do not follow redirects.
request() {
  local secret="$1"
  shift
  printf 'Authorization: Bearer %s\n' "$secret" | "${http[@]}" -H @- "$@"
}
api() { request "$token" -H 'Content-Type: application/json' "$@"; }

api "$base" | jq -e --arg host "$host" --arg account "$account" '
  .data.domain | .name == $host and .type == "addon" and .account_id == $account and
  .ssl_enabled == true and (.ssl_mode // "acme") == "acme"
' >/dev/null || die 'expected a disposable ACME-enabled addon matching the account and confirmation'
api "$site" | jq -e '.data.available and .data.enabled == false' >/dev/null || die 'use a fresh domain with static hosting off'
api -X PUT -d '{"spa":"auto"}' "$site" | jq -e '.data.enabled' >/dev/null
echo 'ok: enabled'

publish() {
  local v="$1" opened ticket id target size hash state reply
  printf 'version-%s\n' "$v" >"$tmp/index.html"
  cat >"$tmp/pidgin.toml" <<TOML
spa = true
[[redirects]]
from = "/old"
to = "/new-$v"
status = 302
[[headers]]
for = "/*"
values = { X-Static-Version = "$v" }
TOML
  tar -czf "$tmp/site.tar.gz" -C "$tmp" index.html pidgin.toml
  size="$(wc -c <"$tmp/site.tar.gz" | tr -d ' ')"
  hash="$(sha256sum "$tmp/site.tar.gz" | cut -d' ' -f1)"
  opened="$(api -d '{"note":"validation"}' "$site/deploys")"
  ticket="$(jq -er '.data.ticket' <<<"$opened")"
  id="$(jq -er '.data.id' <<<"$opened")"
  target="$(jq -er '.data.upload_url' <<<"$opened")"
  [[ "$target" == "/api/static-deploys/$id" && "$id" =~ ^[a-f0-9-]{36}$ ]] || die 'unexpected upload URL'
  request "$ticket" -X PUT -H 'Content-Type: application/octet-stream' \
    -H "Content-Range: bytes 0-$((size-1))/$size" --data-binary "@$tmp/site.tar.gz" "$origin$target/archive" |
    jq -e --argjson size "$size" '.data.received_bytes == $size' >/dev/null
  request "$ticket" -H 'Content-Type: application/json' -d "{\"sha256\":\"$hash\"}" "$origin$target/finish" >/dev/null
  for ((i=0;i<120;i++)); do
    reply="$(request "$ticket" "$origin$target")"
    state="$(jq -er '.data.state' <<<"$reply")"
    case "$state" in
      active) published="$id"; echo "ok: published $v"; return ;;
      applying) sleep 2 ;;
      *) die "deploy $state: $(jq -r '.data.error.code' <<<"$reply")" ;;
    esac
  done
  die 'timeout waiting for deploy'
}

check_site() {
  local v="$1" reply redirect
  reply="$("${http[@]}" -i "https://$host/deep/link")" || return 1
  [[ "$(tail -1 <<<"$reply")" == "version-$v" ]] || return 1
  tr -d '\r' <<<"$reply" | grep -iq "^x-static-version: $v$" || return 1
  redirect="$("${http[@]}" -o /dev/null -w '%{http_code} %{redirect_url}' "https://$host/old")" || return 1
  [[ "$redirect" == "302 https://$host/new-$v" ]]
}
await_site() {
  for ((i=0;i<60;i++)); do
    if check_site "$1"; then echo "ok: deep link, header and redirect for $1"; return; fi
    sleep 2
  done
  die "version $1 or its rules did not reach the public site"
}

publish 1
first="$published"
await_site 1
publish 2
await_site 2
api -d '{}' "$site/releases/$first/activate" >/dev/null
await_site 1
echo 'ok: rollback'

# This move takes a fresh backup and restores it on the destination. Do not
# trigger the fleet-wide scheduler just to exercise one disposable account.
since=$SECONDS
"$ctl" migrate-account --to-node "$dest" --yes "$account" >"$tmp/move"
grep -q '^[[:space:]]*backup:' "$tmp/move" || die 'move did not record a snapshot'
api "$site" | jq -e --arg first "$first" '.data.live.id == $first' >/dev/null
echo 'ok: backup, restore and move'

deadline=$((SECONDS+wait))
until "$ctl" domain-dns-ssl-smoke --domain-id "$domain" --require-dns=false \
    --require-ssl-mode=acme --require-renewal-event=true --renewal-event-since="$((SECONDS-since+1))s" >"$tmp/renew" 2>&1; do
  if (( SECONDS >= deadline )); then cat "$tmp/renew" >&2; die 'no fresh ACME renewal'; fi
  sleep 10
done
await_site 1
echo 'ok: ACME renewal'
api -X DELETE "$base?keep_files=true" | jq -e '.data.status == "deleted" and .data.files == "kept"' >/dev/null
file="sites/$host/releases/$first/index.html"
[[ "$(api "$origin/api/account/agent-files/read?path=$file")" == version-1 ]] || die 'missing restored file after domain removal'
echo 'ok: kept files'
