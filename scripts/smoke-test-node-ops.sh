#!/usr/bin/env bash
set -euo pipefail

PANEL_URL="${PHPANEL_NODE_OPS_PANEL_URL:-http://127.0.0.1:7980}"
ADMIN_TOKEN="${PHPANEL_NODE_OPS_ADMIN_TOKEN:-}"
ACCOUNT_ID="${PHPANEL_NODE_OPS_ACCOUNT_ID:-}"
ORPHAN_NODE_ID="${PHPANEL_NODE_OPS_ORPHAN_NODE_ID:-}"
ORPHAN_TENANT_ID="${PHPANEL_NODE_OPS_ORPHAN_TENANT_ID:-}"
ORPHAN_RESOURCE_TYPE="${PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE:-}"
ORPHAN_RESOURCE_ID="${PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID:-}"
ADOPT_RESOURCE_TYPE="${PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE:-}"
ADOPT_RESOURCE_ID="${PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID:-}"
ADOPT_DOMAIN_TYPE="${PHPANEL_NODE_OPS_ADOPT_DOMAIN_TYPE:-}"
ADOPT_DOCUMENT_ROOT="${PHPANEL_NODE_OPS_ADOPT_DOCUMENT_ROOT:-}"
DATABASE_URL="${PHPANEL_NODE_OPS_DATABASE_URL:-${DATABASE_URL:-}}"
STALE_INTERVAL="${PHPANEL_NODE_OPS_STALE_INTERVAL:-10 minutes}"
PSQL="${PHPANEL_NODE_OPS_PSQL:-psql}"
CURL="${PHPANEL_NODE_OPS_CURL:-curl}"

usage() {
  cat <<USAGE
usage: PHPANEL_NODE_OPS_* $0

Exercises node outage write-gating plus disposable orphan adoption and cleanup
against a live validation panel.

Required environment:
  PHPANEL_NODE_OPS_ADMIN_TOKEN              owner JWT for the validation panel
  PHPANEL_NODE_OPS_ACCOUNT_ID               placed account used for NodeGate smoke
  PHPANEL_NODE_OPS_ORPHAN_NODE_ID           node owning a disposable orphan
  PHPANEL_NODE_OPS_ORPHAN_TENANT_ID         tenant id carried by orphan metadata
  PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE     disposable cleanup resource type
  PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID       disposable cleanup resource id
  PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE      disposable adoption resource type
  PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID        disposable adoption resource id
  DATABASE_URL or PHPANEL_NODE_OPS_DATABASE_URL

Optional:
  PHPANEL_NODE_OPS_ADOPT_DOMAIN_TYPE        domain adoption type override
  PHPANEL_NODE_OPS_ADOPT_DOCUMENT_ROOT      domain adoption document root override
  PHPANEL_NODE_OPS_PANEL_URL                default: http://127.0.0.1:7980
  PHPANEL_NODE_OPS_STALE_INTERVAL           default: 10 minutes
  PHPANEL_NODE_OPS_PSQL                     default: psql
  PHPANEL_NODE_OPS_CURL                     default: curl
USAGE
}

die() {
  echo "node-ops smoke: $*" >&2
  exit 1
}

require_env() {
  local name="$1"
  if [[ -z "${!name:-}" ]]; then
    die "$name is required"
  fi
}

is_uuid() {
  [[ "$1" =~ ^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$ ]]
}

validate_resource_type() {
  case "$1" in
    domain|email|database|subdomain|email_forwarder) ;;
    *) die "unsupported resource type for $2: $1" ;;
  esac
}

sql_literal() {
  printf "'%s'" "${1//\'/\'\'}"
}

psql_scalar() {
  "$PSQL" "$DATABASE_URL" -XAt -v ON_ERROR_STOP=1 -c "$1"
}

psql_exec() {
  "$PSQL" "$DATABASE_URL" -XAt -v ON_ERROR_STOP=1 -c "$1" >/dev/null
}

request() {
  local method="$1"
  local url="$2"
  local body="$3"
  local out
  out="$(mktemp)"
  local code
  code="$("$CURL" -sS -o "$out" -w '%{http_code}' \
    -X "$method" \
    -H "Authorization: Bearer $ADMIN_TOKEN" \
    -H "Content-Type: application/json" \
    -d "$body" \
    "$url")"
  printf '%s\t%s\n' "$code" "$out"
}

json_string() {
  local s="$1"
  s="${s//\\/\\\\}"
  s="${s//\"/\\\"}"
  s="${s//$'\n'/\\n}"
  printf '"%s"' "$s"
}

cleanup() {
  if [[ -n "${ACCOUNT_NODE_ID:-}" && -n "${ORIGINAL_RECEIVED_AT:-}" ]]; then
    psql_exec "UPDATE node_health
      SET received_at = CASE
        WHEN received_at < $(sql_literal "$ORIGINAL_RECEIVED_AT")::timestamptz
          THEN $(sql_literal "$ORIGINAL_RECEIVED_AT")::timestamptz
        ELSE received_at
      END
      WHERE node_id = $(sql_literal "$ACCOUNT_NODE_ID")::uuid" || true
  fi
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi

require_env ADMIN_TOKEN
require_env ACCOUNT_ID
require_env ORPHAN_NODE_ID
require_env ORPHAN_TENANT_ID
require_env ORPHAN_RESOURCE_TYPE
require_env ORPHAN_RESOURCE_ID
require_env ADOPT_RESOURCE_TYPE
require_env ADOPT_RESOURCE_ID
require_env DATABASE_URL

is_uuid "$ACCOUNT_ID" || die "PHPANEL_NODE_OPS_ACCOUNT_ID must be a UUID"
is_uuid "$ORPHAN_NODE_ID" || die "PHPANEL_NODE_OPS_ORPHAN_NODE_ID must be a UUID"
is_uuid "$ORPHAN_TENANT_ID" || die "PHPANEL_NODE_OPS_ORPHAN_TENANT_ID must be a UUID"
validate_resource_type "$ORPHAN_RESOURCE_TYPE" "PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE"
validate_resource_type "$ADOPT_RESOURCE_TYPE" "PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE"

base="${PANEL_URL%/}"
case "$base" in
  */api)
    api="$base"
    ;;
  *)
    api="$base/api"
    ;;
esac

ACCOUNT_NODE_ID="$(psql_scalar "SELECT node_id FROM accounts WHERE id = $(sql_literal "$ACCOUNT_ID")::uuid AND status <> 'deleted'")"
if [[ -z "$ACCOUNT_NODE_ID" ]]; then
  die "account $ACCOUNT_ID does not exist, is deleted, or is not placed on a node"
fi
is_uuid "$ACCOUNT_NODE_ID" || die "account $ACCOUNT_ID returned invalid node_id $ACCOUNT_NODE_ID"

ORIGINAL_RECEIVED_AT="$(psql_scalar "SELECT received_at FROM node_health WHERE node_id = $(sql_literal "$ACCOUNT_NODE_ID")::uuid")"
if [[ -z "$ORIGINAL_RECEIVED_AT" ]]; then
  die "node $ACCOUNT_NODE_ID has no heartbeat row; cannot safely simulate outage"
fi

trap cleanup EXIT

psql_exec "UPDATE node_health SET received_at = NOW() - interval $(sql_literal "$STALE_INTERVAL") WHERE node_id = $(sql_literal "$ACCOUNT_NODE_ID")::uuid"

write_gate_body="$(printf '{"node_id":%s}' "$(json_string "$ACCOUNT_NODE_ID")")"
read -r code body_file < <(request "PUT" "$api/admin/accounts/$ACCOUNT_ID" "$write_gate_body")
if [[ "$code" != "503" ]]; then
  echo "unexpected write-gate response body:" >&2
  cat "$body_file" >&2 || true
  die "expected stale-node write to return 503, got $code"
fi
rm -f "$body_file"
printf 'write-gate: stale heartbeat returned 503\n'

cleanup
trap - EXIT

orphan_body="$(printf '{"node_id":%s,"tenant_id":%s,"resource_type":%s,"resource_id":%s}' \
  "$(json_string "$ORPHAN_NODE_ID")" \
  "$(json_string "$ORPHAN_TENANT_ID")" \
  "$(json_string "$ORPHAN_RESOURCE_TYPE")" \
  "$(json_string "$ORPHAN_RESOURCE_ID")")"

adopt_body="$(printf '{"node_id":%s,"tenant_id":%s,"resource_type":%s,"resource_id":%s' \
  "$(json_string "$ORPHAN_NODE_ID")" \
  "$(json_string "$ORPHAN_TENANT_ID")" \
  "$(json_string "$ADOPT_RESOURCE_TYPE")" \
  "$(json_string "$ADOPT_RESOURCE_ID")")"
if [[ -n "$ADOPT_DOMAIN_TYPE" ]]; then
  adopt_body+=",\"domain_type\":$(json_string "$ADOPT_DOMAIN_TYPE")"
fi
if [[ -n "$ADOPT_DOCUMENT_ROOT" ]]; then
  adopt_body+=",\"document_root\":$(json_string "$ADOPT_DOCUMENT_ROOT")"
fi
adopt_body+="}"

read -r code body_file < <(request "POST" "$api/admin/fleet/orphans/adopt" "$adopt_body")
if [[ "$code" != "201" ]]; then
  echo "unexpected orphan adopt response body:" >&2
  cat "$body_file" >&2 || true
  die "expected first orphan adopt to return 201, got $code"
fi
rm -f "$body_file"
printf 'orphan-adopt: disposable orphan adopt returned 201\n'

read -r code body_file < <(request "POST" "$api/admin/fleet/orphans/adopt" "$adopt_body")
if [[ "$code" != "409" ]]; then
  echo "unexpected second orphan adopt response body:" >&2
  cat "$body_file" >&2 || true
  die "expected second orphan adopt to return 409 after resolution, got $code"
fi
rm -f "$body_file"
printf 'orphan-adopt: resolved orphan is rejected on second adopt\n'

read -r code body_file < <(request "POST" "$api/admin/fleet/orphans/delete" "$orphan_body")
if [[ "$code" != "204" ]]; then
  echo "unexpected orphan delete response body:" >&2
  cat "$body_file" >&2 || true
  die "expected first orphan delete to return 204, got $code"
fi
rm -f "$body_file"
printf 'orphan-delete: disposable orphan delete returned 204\n'

read -r code body_file < <(request "POST" "$api/admin/fleet/orphans/delete" "$orphan_body")
if [[ "$code" != "409" ]]; then
  echo "unexpected second orphan delete response body:" >&2
  cat "$body_file" >&2 || true
  die "expected second orphan delete to return 409 after resolution, got $code"
fi
rm -f "$body_file"
printf 'orphan-delete: resolved orphan is rejected on second delete\n'

printf 'node ops smoke passed\n'
