#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

account_id="00000000-0000-0000-0000-000000000001"
node_id="00000000-0000-0000-0000-000000000002"
tenant_id="00000000-0000-0000-0000-000000000003"
delete_resource_id="delete-ghost.example"
adopt_resource_id="adopt-ghost.example"
log_file="$tmp/commands.log"
: >"$log_file"

cat >"$tmp/fake-psql" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
sql="${*: -1}"
printf 'psql %s\n' "$sql" >>"$PHPANEL_TEST_NODE_OPS_LOG"
case "$sql" in
  *"SELECT node_id FROM accounts"*)
    printf '%s\n' "$PHPANEL_TEST_ACCOUNT_NODE_ID"
    ;;
  *"SELECT received_at FROM node_health"*)
    printf '2026-05-10 10:00:00+00\n'
    ;;
esac
SH

cat >"$tmp/fake-curl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
out=""
method="GET"
url=""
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
      printf 'body %s\n' "$2" >>"$PHPANEL_TEST_NODE_OPS_LOG"
      shift 2
      ;;
    -H|-w)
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
printf 'curl %s %s\n' "$method" "$url" >>"$PHPANEL_TEST_NODE_OPS_LOG"
if [[ -n "$out" ]]; then
  : >"$out"
fi
if [[ "$method" == "PUT" && "$url" == *"/api/admin/accounts/"* ]]; then
  printf '503'
  exit 0
fi
if [[ "$method" == "POST" && "$url" == *"/api/admin/fleet/orphans/delete" ]]; then
  count_file="$PHPANEL_TEST_NODE_OPS_DELETE_COUNT"
  count=0
  if [[ -f "$count_file" ]]; then
    count="$(cat "$count_file")"
  fi
  count=$((count + 1))
  printf '%s' "$count" >"$count_file"
  if [[ "$count" -eq 1 ]]; then
    printf '204'
  else
    printf '409'
  fi
  exit 0
fi
if [[ "$method" == "POST" && "$url" == *"/api/admin/fleet/orphans/adopt" ]]; then
  count_file="$PHPANEL_TEST_NODE_OPS_ADOPT_COUNT"
  count=0
  if [[ -f "$count_file" ]]; then
    count="$(cat "$count_file")"
  fi
  count=$((count + 1))
  printf '%s' "$count" >"$count_file"
  if [[ "$count" -eq 1 ]]; then
    printf '201'
  else
    printf '409'
  fi
  exit 0
fi
printf '500'
SH

chmod +x "$tmp/fake-psql" "$tmp/fake-curl"

export PHPANEL_TEST_NODE_OPS_LOG="$log_file"
export PHPANEL_TEST_NODE_OPS_DELETE_COUNT="$tmp/delete-count"
export PHPANEL_TEST_NODE_OPS_ADOPT_COUNT="$tmp/adopt-count"
export PHPANEL_TEST_ACCOUNT_NODE_ID="$node_id"
export PHPANEL_NODE_OPS_PSQL="$tmp/fake-psql"
export PHPANEL_NODE_OPS_CURL="$tmp/fake-curl"
export PHPANEL_NODE_OPS_DATABASE_URL="postgres://example"
export PHPANEL_NODE_OPS_PANEL_URL="http://panel.test"
export PHPANEL_NODE_OPS_ADMIN_TOKEN="token"
export PHPANEL_NODE_OPS_ACCOUNT_ID="$account_id"
export PHPANEL_NODE_OPS_ORPHAN_NODE_ID="$node_id"
export PHPANEL_NODE_OPS_ORPHAN_TENANT_ID="$tenant_id"
export PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE="domain"
export PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID="$delete_resource_id"
export PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE="domain"
export PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID="$adopt_resource_id"
export PHPANEL_NODE_OPS_ADOPT_DOMAIN_TYPE="parked"
export PHPANEL_NODE_OPS_ADOPT_DOCUMENT_ROOT="/srv/$adopt_resource_id"

"$ROOT_DIR/scripts/smoke-test-node-ops.sh"

grep -q "UPDATE node_health SET received_at = NOW() - interval '10 minutes'" "$log_file"
grep -q "SET received_at = CASE" "$log_file"
grep -qx "curl PUT http://panel.test/api/admin/accounts/$account_id" "$log_file"
grep -qx "curl POST http://panel.test/api/admin/fleet/orphans/delete" "$log_file"
grep -qx "curl POST http://panel.test/api/admin/fleet/orphans/adopt" "$log_file"
grep -qx "body {\"node_id\":\"$node_id\"}" "$log_file"
grep -q "\"resource_id\":\"$delete_resource_id\"" "$log_file"
grep -q "\"resource_id\":\"$adopt_resource_id\"" "$log_file"
grep -q '"domain_type":"parked"' "$log_file"
grep -q "\"document_root\":\"/srv/$adopt_resource_id\"" "$log_file"

printf 'node ops smoke tests passed\n'
