#!/usr/bin/env bash
# Collects per-host release validation logs for the supported distro matrix.
# Run this on disposable validation hosts after installing the panel/agent
# artifacts. It records one log per check plus a TSV summary that can be
# attached to the release issue.

set -uo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
AGENT_REPO="${AGENT_REPO:-$ROOT_DIR/../phpanel-server-agent}"
PHPANEL_AGENT_BIN="${PHPANEL_AGENT_BIN:-phpanel-agent}"
PHPANELCTL_BIN="${PHPANELCTL_BIN:-phpanelctl}"
GO_BIN="${PHPANEL_GO_BIN:-$(command -v go 2>/dev/null || printf /usr/local/go/bin/go)}"
# sudo resets PATH to secure_path, which drops /usr/local/go/bin. Agent Go
# tests run the absolute GO_BIN with this PATH passed explicitly, so go and
# tests that call go themselves still find the toolchain as root.
GO_PATH_ENV="PATH=${GO_BIN%/*}:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
DISTRO_LABEL=""
OUT_DIR=""
PRINT_PLAN=0
DRY_RUN=0
ENV_TEMPLATE=0
REQUIRE_COMPLETE_INPUTS=0

usage() {
  cat <<USAGE
usage: $0 [options]

Options:
  --agent-repo DIR   phpanel-server-agent checkout (default: ../phpanel-server-agent)
  --distro LABEL     label written to summary.tsv (default: /etc/os-release PRETTY_NAME)
  --output DIR       output directory (default: dist/release-evidence/<timestamp>)
  --dry-run          create logs/summary but do not execute checks
  --print-plan       print checks and skip reasons, then exit
  --require-complete-inputs
                    fail fast if any collector row would be skipped because
                    required release evidence inputs are missing
  --env-template     print a fillable env file for live validation, then exit
  -h, --help         show this help

Optional inputs that enable extra checks:
  PHPANEL_HEALTH_URL                  panel health URL for bare install smoke
  PHPANEL_BARE_INSTALL_CMD            override bare install smoke command
  PHPANEL_BOOTSTRAP_NODE_TOKENS       node-id=token pairs for bootstrap + mTLS smoke (minimum two)
  PHPANEL_BOOTSTRAP_MTLS_CMD          override bootstrap + mTLS smoke command
  PHPANEL_TENANT_NODE_ID              node id for tenant lifecycle smoke
  PHPANEL_TENANT_OWNER_ID             optional owner/reseller id for lifecycle smoke
  PHPANEL_TENANT_PLAN_ID              optional plan id for lifecycle smoke
  PHPANEL_TENANT_DOMAIN_SUFFIX        optional domain suffix for lifecycle smoke
  PHPANEL_TENANT_LIFECYCLE_CMD        override tenant lifecycle smoke command
  PHPANEL_CONTROL_PLANE_NODE_ID       node id for control-plane smoke
  PHPANEL_CONTROL_PLANE_HEARTBEAT_WINDOW heartbeat freshness window (default: 5m)
  PHPANEL_CONTROL_PLANE_EVENT_TYPE    required drained event type (default: cert_renewed; none to skip)
  PHPANEL_CONTROL_PLANE_EVENT_SINCE   required event lookback window (default: 24h)
  PHPANEL_CONTROL_PLANE_CMD           override heartbeat/event drain/cert renewal smoke
  PHPANEL_DOMAIN_DNS_SSL_DOMAIN_ID    domain id for domain/DNS/SSL smoke
  PHPANEL_DOMAIN_DNS_SSL_DNS_NODE_ID  DNS-enabled node id for ZoneHealth
  PHPANEL_DOMAIN_DNS_SSL_REQUIRE_DNS  require DNS zone health (default: true)
  PHPANEL_DOMAIN_DNS_SSL_REQUIRE_SSL  require current SSL metadata (default: true)
  PHPANEL_DOMAIN_DNS_SSL_SSL_MODE     optional required SSL mode: acme or custom
  PHPANEL_DOMAIN_DNS_SSL_REQUIRE_RENEWAL_EVENT require matching ACME cert_renewed event (default: true)
  PHPANEL_DOMAIN_DNS_SSL_RENEWAL_EVENT_SINCE renewal event lookback window (default: 24h)
  PHPANEL_DOMAIN_DNS_SSL_CMD          override domain, DNS, ACME/custom SSL smoke
  PHPANEL_DNS_RECORD_DOMAIN_ID        domain id for disposable DNS record lifecycle smoke
  PHPANEL_DNS_RECORD_DNS_NODE_ID      DNS-enabled node id for ZoneHealth
  PHPANEL_DNS_RECORD_REQUIRE_ZONE_HEALTH require DNS ZoneHealth (default: true)
  PHPANEL_DNS_RECORD_NAME             optional disposable TXT owner, _phpanel-smoke-* only
  PHPANEL_DNS_RECORD_CMD              override DNS record lifecycle smoke
  PHPANEL_DNS_ZONE_NODE_ID            DNS node id for direct zone create/update/delete smoke
  PHPANEL_DNS_ZONE_NAME               optional disposable zone, phpanel-smoke-*.test only
  PHPANEL_DNS_ZONE_CMD                override DNS zone lifecycle smoke
  PHPANEL_CUSTOM_SSL_DOMAIN_ID        custom SSL domain id for custom-cert smoke
  PHPANEL_CUSTOM_SSL_DNS_NODE_ID      optional DNS-enabled node id for custom SSL smoke
  PHPANEL_CUSTOM_SSL_REQUIRE_DNS      require DNS zone health for custom SSL (default: false)
  PHPANEL_CUSTOM_SSL_CMD              override custom SSL smoke command
  PHPANEL_DATABASE_APP_ACCOUNT_ID     account id for DB create/delete plus db-manager smoke
  PHPANEL_DATABASE_APP_ENGINES        space-separated engines (default: mariadb postgresql)
  PHPANEL_DATABASE_APP_NAME_PREFIX    optional disposable database/user name prefix
  PHPANEL_DATABASE_APP_CMD            DB create/delete plus db-manager smoke
  PHPANEL_FILE_APP_ACCOUNT_ID         account id for file-manager agent-backend smoke
  PHPANEL_FILE_APP_PATH               optional smoke file basename
  PHPANEL_FILE_APP_CMD                override file-manager agent-backend smoke
  PHPANEL_WEB_RUNTIME_ACCOUNT_ID      account id for web/PHP runtime HTTP smoke
  PHPANEL_WEB_RUNTIME_URL             base URL for the tenant vhost, e.g. http://127.0.0.1
  PHPANEL_WEB_RUNTIME_HOST_HEADER     optional Host header (default: account main domain)
  PHPANEL_WEB_RUNTIME_INSECURE_TLS    skip HTTPS cert verification (default: false)
  PHPANEL_WEB_RUNTIME_CMD             override web/PHP runtime HTTP smoke
  PHPANEL_RUNTIME_CATALOG_NODE_ID     node id for runtime catalog CRUD/scope push smoke
  PHPANEL_RUNTIME_CATALOG_NAME        optional disposable runtime name, phsmoke-* only
  PHPANEL_RUNTIME_CATALOG_LABEL       optional disposable runtime label, phsmoke-* only
  PHPANEL_RUNTIME_CATALOG_CMD         override runtime catalog CRUD/scope push smoke
  PHPANEL_RUNTIME_SWITCH_ACCOUNT_ID   account id for reversible runtime-switch smoke
  PHPANEL_RUNTIME_SWITCH_NAME         target runtime name for runtime-switch smoke
  PHPANEL_RUNTIME_SWITCH_VERSION      target runtime version for runtime-switch smoke
  PHPANEL_RUNTIME_SWITCH_CMD          override runtime catalog/scope/switch smoke
  PHPANEL_NODE_OPS_ADMIN_TOKEN        owner JWT for built-in node-ops smoke
  PHPANEL_NODE_OPS_ACCOUNT_ID         placed account id for write-gate smoke
  PHPANEL_NODE_OPS_ORPHAN_NODE_ID     node id owning a disposable orphan
  PHPANEL_NODE_OPS_ORPHAN_TENANT_ID   tenant id carried by orphan metadata
  PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE disposable cleanup orphan type
  PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID disposable cleanup orphan resource id
  PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE disposable adoption orphan type
  PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID  disposable adoption orphan resource id
  PHPANEL_NODE_OPS_ADOPT_DOMAIN_TYPE  optional domain adoption type override
  PHPANEL_NODE_OPS_ADOPT_DOCUMENT_ROOT optional domain adoption document root override
  PHPANEL_NODE_OPS_DATABASE_URL     optional panel DB URL override; DATABASE_URL also works
  PHPANEL_NODE_OPS_CMD                override outage write-gate plus orphan smoke
  PHPANEL_RECONCILER_DRIFT_NODE_ID    node expected to emit drift_fixed after induced drift
  PHPANEL_RECONCILER_DRIFT_EVENT_SINCE drift_fixed lookback window (default: 24h)
  PHPANEL_RECONCILER_DRIFT_CMD        override reconciler drift repair evidence command
  PHPANEL_MIGRATION_ACCOUNT_ID       account id for phpanelctl migrate-account
  PHPANEL_MIGRATION_DEST_NODE_ID     destination node id for migration smoke
  PHPANEL_SMOKE_MAIL_HOST            public mail host for external SMTP/IMAP smoke
  PHPANEL_SMOKE_MAILBOX              disposable mailbox, e.g. __smoketest@example.com
  PHPANEL_SMOKE_MAIL_PASSWORD        mailbox password
  PHPANEL_MAIL_DNS_DOMAIN            domain for MX/SPF/DMARC/DKIM DNS smoke
  PHPANEL_MAIL_DNS_SELECTOR          optional DKIM selector (default: phpanel)
  PHPANEL_MAIL_DNS_RESOLVER          optional resolver passed to dig
  PHPANEL_MAILBOX_USAGE_NODE_ID      mail node id expected to emit mailbox_usage
  PHPANEL_MAILBOX_USAGE_EVENT_SINCE  mailbox_usage lookback window (default: 24h)
  PHPANEL_WEBMAIL_URL                webmail app URL for login/folder smoke
  PHPANEL_WEBMAIL_MAILBOX            mailbox used for webmail login smoke
  PHPANEL_WEBMAIL_PASSWORD           mailbox password for webmail login smoke
  PHPANEL_WEBMAIL_IMAP_HOST          optional IMAP host override for webmail login
  PHPANEL_WEBMAIL_SMTP_HOST          optional SMTP host override for webmail login
  PHPANEL_BACKUP_S3_*                S3 restic settings used by TestResticS3E2E
  PHPANEL_BACKUP_DB_E2E_ACCOUNT      unprivileged tenant account for database restore e2e
  PHPANEL_TEST_NGINX                 nginx binary (1.25.1+) for the live serving e2e
  PHPANEL_TEST_POSTGRES_PORT         disposable PostgreSQL port for provisioner e2e
  PHPANEL_TEST_POSTGRES_PASSWORD     postgres superuser password for that server
  PHPANEL_DB_E2E_TENANT_UID          tenant uid for the cPanel dump import e2e
  PHPANEL_DB_E2E_TENANT_GID          tenant gid for the cPanel dump import e2e
  PHPANEL_DB_E2E_DATABASE            MariaDB database the tenant login owns
  PHPANEL_DB_E2E_USERNAME            MariaDB login for that database
  PHPANEL_DB_E2E_PASSWORD            password for that login
  PHPANEL_WAF_URL                    base URL of a tenant vhost with WAF mode on
  PHPANEL_WAF_HOST_HEADER            optional Host header for the WAF smoke
  PHPANEL_WAF_INSECURE_TLS           skip HTTPS cert verification (default: false)
  PHPANEL_QUOTA_ACCOUNT              tenant system user with a plan disk limit under 2 GiB
  PHPANEL_UPDATE_ROLLBACK_TARGET_VERSION package version for built-in agent rollback smoke
  PHPANEL_UPDATE_ROLLBACK_ROLLBACK_VERSION optional restore version (default: installed version)
  PHPANEL_UPDATE_ROLLBACK_CMD         override update pin install plus rollback smoke

Override binaries with PHPANEL_AGENT_BIN and PHPANELCTL_BIN when needed.
Agent Go tests use PHPANEL_GO_BIN (default: go on PATH, else /usr/local/go/bin/go).
USAGE
}

print_env_template() {
  cat <<'ENV_TEMPLATE'
# PH Panel release evidence inputs.
# Fill this per disposable validation host, then run:
#   set -a
#   . ./release-evidence.env
#   set +a
#   scripts/collect-release-evidence.sh --distro "Ubuntu 26.04"
#
# Do not commit a filled copy; it contains tokens and passwords.

# Optional binary/checkout overrides.
export AGENT_REPO=""
export PHPANEL_AGENT_BIN=""
export PHPANELCTL_BIN=""
# Absolute path to go. Default: go on PATH, else /usr/local/go/bin/go.
export PHPANEL_GO_BIN=""

# Bare install smoke. Leave command empty for the default
# systemctl+health-url check.
export PHPANEL_HEALTH_URL="http://127.0.0.1:7980/api/health"
export PHPANEL_BARE_INSTALL_CMD=""

# Bootstrap and mTLS smoke. Use at least two node/token pairs.
export PHPANEL_BOOTSTRAP_NODE_TOKENS=""
export PHPANEL_BOOTSTRAP_MTLS_CMD=""

# Tenant lifecycle smoke.
export PHPANEL_TENANT_NODE_ID=""
export PHPANEL_TENANT_OWNER_ID=""
export PHPANEL_TENANT_PLAN_ID=""
export PHPANEL_TENANT_DOMAIN_SUFFIX=""
export PHPANEL_TENANT_LIFECYCLE_CMD=""

# Control-plane heartbeat, mTLS, persisted cert metadata, and event drain.
export PHPANEL_CONTROL_PLANE_NODE_ID=""
export PHPANEL_CONTROL_PLANE_HEARTBEAT_WINDOW="5m"
export PHPANEL_CONTROL_PLANE_EVENT_TYPE="cert_renewed"
export PHPANEL_CONTROL_PLANE_EVENT_SINCE="24h"
export PHPANEL_CONTROL_PLANE_CMD=""

# Domain, DNS, ACME/custom SSL, and certificate renewal smoke.
export PHPANEL_DOMAIN_DNS_SSL_DOMAIN_ID=""
export PHPANEL_DOMAIN_DNS_SSL_DNS_NODE_ID=""
export PHPANEL_DOMAIN_DNS_SSL_REQUIRE_DNS="true"
export PHPANEL_DOMAIN_DNS_SSL_REQUIRE_SSL="true"
export PHPANEL_DOMAIN_DNS_SSL_SSL_MODE=""
export PHPANEL_DOMAIN_DNS_SSL_REQUIRE_RENEWAL_EVENT="true"
export PHPANEL_DOMAIN_DNS_SSL_RENEWAL_EVENT_SINCE="24h"
export PHPANEL_DOMAIN_DNS_SSL_CMD=""

# Disposable DNS record and zone lifecycle smokes.
export PHPANEL_DNS_RECORD_DOMAIN_ID=""
export PHPANEL_DNS_RECORD_DNS_NODE_ID=""
export PHPANEL_DNS_RECORD_REQUIRE_ZONE_HEALTH="true"
export PHPANEL_DNS_RECORD_NAME=""
export PHPANEL_DNS_RECORD_CMD=""
export PHPANEL_DNS_ZONE_NODE_ID=""
export PHPANEL_DNS_ZONE_NAME=""
export PHPANEL_DNS_ZONE_CMD=""

# Custom SSL smoke.
export PHPANEL_CUSTOM_SSL_DOMAIN_ID=""
export PHPANEL_CUSTOM_SSL_DNS_NODE_ID=""
export PHPANEL_CUSTOM_SSL_REQUIRE_DNS="false"
export PHPANEL_CUSTOM_SSL_CMD=""

# Database, file-manager, and web runtime app smokes.
export PHPANEL_DATABASE_APP_ACCOUNT_ID=""
export PHPANEL_DATABASE_APP_ENGINES="mariadb postgresql"
export PHPANEL_DATABASE_APP_NAME_PREFIX="phsmoke"
export PHPANEL_DATABASE_APP_CMD=""
export PHPANEL_FILE_APP_ACCOUNT_ID=""
export PHPANEL_FILE_APP_PATH=""
export PHPANEL_FILE_APP_CMD=""
export PHPANEL_WEB_RUNTIME_ACCOUNT_ID=""
export PHPANEL_WEB_RUNTIME_URL=""
export PHPANEL_WEB_RUNTIME_HOST_HEADER=""
export PHPANEL_WEB_RUNTIME_INSECURE_TLS="false"
export PHPANEL_WEB_RUNTIME_CMD=""

# Runtime catalog and runtime switch smokes.
export PHPANEL_RUNTIME_CATALOG_NODE_ID=""
export PHPANEL_RUNTIME_CATALOG_NAME=""
export PHPANEL_RUNTIME_CATALOG_LABEL=""
export PHPANEL_RUNTIME_CATALOG_CMD=""
export PHPANEL_RUNTIME_SWITCH_ACCOUNT_ID=""
export PHPANEL_RUNTIME_SWITCH_NAME=""
export PHPANEL_RUNTIME_SWITCH_VERSION=""
export PHPANEL_RUNTIME_SWITCH_CMD=""

# Node outage write-gate and orphan handling smoke.
export PHPANEL_NODE_OPS_ADMIN_TOKEN=""
export PHPANEL_NODE_OPS_ACCOUNT_ID=""
export PHPANEL_NODE_OPS_ORPHAN_NODE_ID=""
export PHPANEL_NODE_OPS_ORPHAN_TENANT_ID=""
export PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE=""
export PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID=""
export PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE=""
export PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID=""
export PHPANEL_NODE_OPS_ADOPT_DOMAIN_TYPE=""
export PHPANEL_NODE_OPS_ADOPT_DOCUMENT_ROOT=""
export PHPANEL_NODE_OPS_DATABASE_URL=""
export PHPANEL_NODE_OPS_PANEL_URL=""
export PHPANEL_NODE_OPS_STALE_INTERVAL=""
export PHPANEL_NODE_OPS_CMD=""

# Reconciler drift repair event smoke.
export PHPANEL_RECONCILER_DRIFT_NODE_ID=""
export PHPANEL_RECONCILER_DRIFT_EVENT_SINCE="24h"
export PHPANEL_RECONCILER_DRIFT_CMD=""

# Multi-node migration smoke.
export PHPANEL_MIGRATION_ACCOUNT_ID=""
export PHPANEL_MIGRATION_DEST_NODE_ID=""

# External mail, mail DNS, mailbox usage, and webmail smokes.
export PHPANEL_SMOKE_MAIL_HOST=""
export PHPANEL_SMOKE_MAILBOX=""
export PHPANEL_SMOKE_MAIL_PASSWORD=""
export PHPANEL_MAIL_DNS_DOMAIN=""
export PHPANEL_MAIL_DNS_SELECTOR="phpanel"
export PHPANEL_MAIL_DNS_RESOLVER=""
export PHPANEL_MAILBOX_USAGE_NODE_ID=""
export PHPANEL_MAILBOX_USAGE_EVENT_SINCE="24h"
export PHPANEL_WEBMAIL_URL=""
export PHPANEL_WEBMAIL_MAILBOX=""
export PHPANEL_WEBMAIL_PASSWORD=""
export PHPANEL_WEBMAIL_IMAP_HOST=""
export PHPANEL_WEBMAIL_IMAP_PORT=""
export PHPANEL_WEBMAIL_SMTP_HOST=""
export PHPANEL_WEBMAIL_SMTP_PORT=""
export PHPANEL_WEBMAIL_CURL_INSECURE="0"

# S3-compatible restic backup smoke.
export PHPANEL_BACKUP_S3_REPO=""
export PHPANEL_BACKUP_S3_RESTIC_PASSWORD=""
export PHPANEL_BACKUP_S3_ACCESS_KEY=""
export PHPANEL_BACKUP_S3_SECRET_KEY=""
export PHPANEL_BACKUP_S3_ENDPOINT=""
export PHPANEL_BACKUP_S3_BUCKET=""
export PHPANEL_BACKUP_S3_REGION=""

# Database restore smoke. Name an unprivileged system account; the dump and
# reload clients run as it.
export PHPANEL_BACKUP_DB_E2E_ACCOUNT=""

# Agent e2e suites that need host setup. The live serving tests need nginx
# 1.25.1 or newer. The PostgreSQL provisioner tests need a disposable server
# on 127.0.0.1 with a postgres password and max_prepared_transactions above 0.
export PHPANEL_TEST_NGINX="/usr/sbin/nginx"
export PHPANEL_TEST_POSTGRES_PORT=""
export PHPANEL_TEST_POSTGRES_PASSWORD=""

# cPanel dump import privilege drop: a MariaDB database and login owned by an
# unprivileged system account, plus that account's numeric uid and gid.
export PHPANEL_DB_E2E_TENANT_UID=""
export PHPANEL_DB_E2E_TENANT_GID=""
export PHPANEL_DB_E2E_DATABASE=""
export PHPANEL_DB_E2E_USERNAME=""
export PHPANEL_DB_E2E_PASSWORD=""

# WAF smoke: a tenant vhost whose domain has WAF mode on and a page at /.
export PHPANEL_WAF_URL=""
export PHPANEL_WAF_HOST_HEADER=""
export PHPANEL_WAF_INSECURE_TLS="false"

# Disk quota smoke: a tenant system user whose plan disk limit is under 2 GiB.
export PHPANEL_QUOTA_ACCOUNT=""

# Update install and rollback smoke.
export PHPANEL_UPDATE_ROLLBACK_TARGET_VERSION=""
export PHPANEL_UPDATE_ROLLBACK_ROLLBACK_VERSION=""
export PHPANEL_UPDATE_ROLLBACK_CMD=""
ENV_TEMPLATE
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --agent-repo)
      AGENT_REPO="$2"
      shift 2
      ;;
    --distro)
      DISTRO_LABEL="$2"
      shift 2
      ;;
    --output)
      OUT_DIR="$2"
      shift 2
      ;;
    --dry-run)
      DRY_RUN=1
      shift
      ;;
    --print-plan)
      PRINT_PLAN=1
      shift
      ;;
    --require-complete-inputs)
      REQUIRE_COMPLETE_INPUTS=1
      shift
      ;;
    --env-template)
      ENV_TEMPLATE=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [[ "$ENV_TEMPLATE" -eq 1 ]]; then
  print_env_template
  exit 0
fi

detect_distro() {
  if [[ -n "$DISTRO_LABEL" ]]; then
    printf "%s" "$DISTRO_LABEL"
    return
  fi
  if [[ -r /etc/os-release ]]; then
    # shellcheck disable=SC1091
    . /etc/os-release
    printf "%s" "${PRETTY_NAME:-${ID:-unknown}-${VERSION_ID:-unknown}}"
    return
  fi
  printf "%s-%s" "$(uname -s)" "$(uname -m)"
}

timestamp() {
  date -u '+%Y-%m-%dT%H:%M:%SZ'
}

quote_cmd() {
  local arg name
  for arg in "$@"; do
    if [[ "$arg" == *=* ]]; then
      name="${arg%%=*}"
      if [[ "$name" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] && [[ "$name" =~ (TOKEN|PASSWORD|SECRET|ACCESS_KEY|PRIVATE_KEY|CREDENTIAL|JWT|DATABASE_URL) ]]; then
        printf "%q " "$name=<redacted>"
        continue
      fi
    fi
    printf "%q " "$arg"
  done
}

missing_env() {
  local missing=()
  local name
  for name in "$@"; do
    if [[ -z "${!name:-}" ]]; then
      missing+=("$name")
    fi
  done
  if [[ "${#missing[@]}" -gt 0 ]]; then
    printf "missing env: %s" "${missing[*]}"
    return 1
  fi
  return 0
}

record_missing_inputs() {
  local check="$1"
  shift
  local reason
  if ! reason="$(missing_env "$@" 2>&1)"; then
    printf "%s: %s\n" "$check" "$reason"
    return 1
  fi
  return 0
}

require_release_inputs() {
  local missing=0

  if [[ ! -x "$GO_BIN" ]]; then
    printf "agent-e2e: go toolchain not found at %s: set PHPANEL_GO_BIN\n" "$GO_BIN"
    missing=1
  fi
  [[ -n "${PHPANEL_BOOTSTRAP_MTLS_CMD:-}" ]] || record_missing_inputs "bootstrap-mtls" PHPANEL_BOOTSTRAP_NODE_TOKENS || missing=1
  [[ -n "${PHPANEL_TENANT_LIFECYCLE_CMD:-}" ]] || record_missing_inputs "tenant-lifecycle" PHPANEL_TENANT_NODE_ID || missing=1
  [[ -n "${PHPANEL_CONTROL_PLANE_CMD:-}" ]] || record_missing_inputs "control-plane-events" PHPANEL_CONTROL_PLANE_NODE_ID || missing=1
  [[ -n "${PHPANEL_DOMAIN_DNS_SSL_CMD:-}" ]] || record_missing_inputs "domain-dns-ssl" PHPANEL_DOMAIN_DNS_SSL_DOMAIN_ID || missing=1
  [[ -n "${PHPANEL_DNS_RECORD_CMD:-}" ]] || record_missing_inputs "dns-record-lifecycle" PHPANEL_DNS_RECORD_DOMAIN_ID || missing=1
  [[ -n "${PHPANEL_DNS_ZONE_CMD:-}" ]] || record_missing_inputs "dns-zone-lifecycle" PHPANEL_DNS_ZONE_NODE_ID || missing=1
  [[ -n "${PHPANEL_CUSTOM_SSL_CMD:-}" ]] || record_missing_inputs "custom-ssl" PHPANEL_CUSTOM_SSL_DOMAIN_ID || missing=1
  [[ -n "${PHPANEL_DATABASE_APP_CMD:-}" ]] || record_missing_inputs "database-app" PHPANEL_DATABASE_APP_ACCOUNT_ID || missing=1
  [[ -n "${PHPANEL_FILE_APP_CMD:-}" ]] || record_missing_inputs "file-app" PHPANEL_FILE_APP_ACCOUNT_ID || missing=1
  [[ -n "${PHPANEL_WEB_RUNTIME_CMD:-}" ]] || record_missing_inputs "web-runtime" PHPANEL_WEB_RUNTIME_ACCOUNT_ID PHPANEL_WEB_RUNTIME_URL || missing=1
  [[ -n "${PHPANEL_RUNTIME_CATALOG_CMD:-}" ]] || record_missing_inputs "runtime-catalog" PHPANEL_RUNTIME_CATALOG_NODE_ID || missing=1
  [[ -n "${PHPANEL_RUNTIME_SWITCH_CMD:-}" ]] || record_missing_inputs "runtime-switch" PHPANEL_RUNTIME_SWITCH_ACCOUNT_ID PHPANEL_RUNTIME_SWITCH_NAME PHPANEL_RUNTIME_SWITCH_VERSION || missing=1
  [[ -n "${PHPANEL_NODE_OPS_CMD:-}" ]] || record_missing_inputs "node-ops" PHPANEL_NODE_OPS_ADMIN_TOKEN PHPANEL_NODE_OPS_ACCOUNT_ID PHPANEL_NODE_OPS_ORPHAN_NODE_ID PHPANEL_NODE_OPS_ORPHAN_TENANT_ID PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID PHPANEL_NODE_OPS_DATABASE_URL || missing=1
  [[ -n "${PHPANEL_RECONCILER_DRIFT_CMD:-}" ]] || record_missing_inputs "reconciler-drift" PHPANEL_RECONCILER_DRIFT_NODE_ID || missing=1
  record_missing_inputs "migration" PHPANEL_MIGRATION_ACCOUNT_ID PHPANEL_MIGRATION_DEST_NODE_ID || missing=1
  record_missing_inputs "mail-external" PHPANEL_SMOKE_MAIL_HOST PHPANEL_SMOKE_MAILBOX PHPANEL_SMOKE_MAIL_PASSWORD || missing=1
  record_missing_inputs "mail-dns" PHPANEL_MAIL_DNS_DOMAIN || missing=1
  record_missing_inputs "mailbox-usage" PHPANEL_MAILBOX_USAGE_NODE_ID || missing=1
  record_missing_inputs "webmail" PHPANEL_WEBMAIL_URL PHPANEL_WEBMAIL_MAILBOX PHPANEL_WEBMAIL_PASSWORD || missing=1
  record_missing_inputs "backup-s3" PHPANEL_BACKUP_S3_REPO PHPANEL_BACKUP_S3_RESTIC_PASSWORD PHPANEL_BACKUP_S3_ACCESS_KEY PHPANEL_BACKUP_S3_SECRET_KEY || missing=1
  record_missing_inputs "backup-db" PHPANEL_BACKUP_DB_E2E_ACCOUNT || missing=1
  record_missing_inputs "nginx-serving" PHPANEL_TEST_NGINX || missing=1
  record_missing_inputs "waf" PHPANEL_WAF_URL || missing=1
  record_missing_inputs "disk-quota" PHPANEL_QUOTA_ACCOUNT || missing=1
  record_missing_inputs "postgres-provisioner" PHPANEL_TEST_POSTGRES_PORT PHPANEL_TEST_POSTGRES_PASSWORD || missing=1
  record_missing_inputs "cpanel-db-import" PHPANEL_DB_E2E_TENANT_UID PHPANEL_DB_E2E_TENANT_GID PHPANEL_DB_E2E_DATABASE PHPANEL_DB_E2E_USERNAME PHPANEL_DB_E2E_PASSWORD || missing=1
  [[ -n "${PHPANEL_UPDATE_ROLLBACK_CMD:-}" ]] || record_missing_inputs "update-rollback" PHPANEL_UPDATE_ROLLBACK_TARGET_VERSION || missing=1

  if [[ "$missing" -ne 0 ]]; then
    return 1
  fi
  printf "release evidence required inputs complete\n"
}

print_plan_step() {
  local name="$1"
  local label="$2"
  local status="$3"
  local detail="$4"
  printf "%-24s %-8s %s" "$name" "$status" "$label"
  if [[ -n "$detail" ]]; then
    printf " (%s)" "$detail"
  fi
  printf "\n"
}

record_summary() {
  local name="$1"
  local label="$2"
  local status="$3"
  local exit_code="$4"
  local log_file="$5"
  local detail="$6"
  printf "%s\t%s\t%s\t%s\t%s\t%s\t%s\n" \
    "$(timestamp)" "$name" "$status" "$exit_code" "$log_file" "$label" "$detail" >>"$SUMMARY"
}

run_step() {
  local name="$1"
  local label="$2"
  local cwd="$3"
  shift 3
  local -a cmd=("$@")
  local log_file="$OUT_DIR/${name}.log"

  if [[ "$PRINT_PLAN" -eq 1 ]]; then
    print_plan_step "$name" "$label" "run" "$(quote_cmd "${cmd[@]}")"
    return 0
  fi

  {
    printf "check: %s\n" "$label"
    printf "name: %s\n" "$name"
    printf "distro: %s\n" "$DISTRO"
    printf "cwd: %s\n" "$cwd"
    printf "started_at: %s\n" "$(timestamp)"
    printf "command: "
    quote_cmd "${cmd[@]}"
    printf "\n\n"
  } >"$log_file"

  if [[ "$DRY_RUN" -eq 1 ]]; then
    printf "dry-run: command not executed\n" >>"$log_file"
    record_summary "$name" "$label" "dry-run" "0" "$log_file" "not executed"
    return 0
  fi

  local code=0 detail
  (cd "$cwd" && "${cmd[@]}") >>"$log_file" 2>&1 || code=$?
  detail="$(awk -F': ' '/^evidence_tests: / { d = "tests " $2 } END { print d }' "$log_file")"
  if [[ "$code" -eq 0 ]]; then
    printf "\nfinished_at: %s\nstatus: pass\n" "$(timestamp)" >>"$log_file"
    record_summary "$name" "$label" "pass" "0" "$log_file" "$detail"
    return 0
  fi
  printf "\nfinished_at: %s\nstatus: fail\nexit_code: %s\n" "$(timestamp)" "$code" >>"$log_file"
  record_summary "$name" "$label" "fail" "$code" "$log_file" "$detail"
  return "$code"
}

# go_test_evidence runs an agent `go test -v` command and fails when any
# selected test or subtest skipped, or when any package selected no tests.
# go test exits 0 for both, and neither is release evidence.
go_test_evidence() {
  local out code=0 pass fail skip empty=0 counts
  out="$(mktemp)" || return 1
  "$@" 2>&1 | tee "$out" || code=$?
  if ! counts="$(awk '
    /^[[:space:]]*--- PASS: / { p++ }
    /^[[:space:]]*--- FAIL: / { f++ }
    /^[[:space:]]*--- SKIP: / { s++ }
    END { print p + 0, f + 0, s + 0 }' "$out")"; then
    rm -f "$out"
    return 1
  fi
  read -r pass fail skip <<<"$counts"
  if grep -Eq '^testing: warning: no tests to run$|\[no test(s to run| files)\]$' "$out"; then
    empty=1
  fi
  rm -f "$out" || return 1
  printf "\nevidence_tests: pass=%d fail=%d skip=%d\n" "$pass" "$fail" "$skip"
  if [[ "$code" -ne 0 ]]; then
    return "$code"
  fi
  if [[ "$skip" -gt 0 ]]; then
    printf "evidence: %d skipped; fix the prerequisite each skip message names\n" "$skip"
    return 1
  fi
  if [[ "$pass" -eq 0 ]]; then
    printf "evidence: no test ran\n"
    return 1
  fi
  if [[ "$empty" -ne 0 ]]; then
    printf "evidence: a selected package ran no tests\n"
    return 1
  fi
}

skip_step() {
  local name="$1"
  local label="$2"
  local reason="$3"
  if [[ "$PRINT_PLAN" -eq 1 ]]; then
    print_plan_step "$name" "$label" "skip" "$reason"
    return
  fi
  local log_file="$OUT_DIR/${name}.log"
  {
    printf "check: %s\n" "$label"
    printf "name: %s\n" "$name"
    printf "distro: %s\n" "$DISTRO"
    printf "started_at: %s\n" "$(timestamp)"
    printf "status: skip\n"
    printf "reason: %s\n" "$reason"
  } >"$log_file"
  record_summary "$name" "$label" "skip" "0" "$log_file" "$reason"
}

run_optional_shell_step() {
  local name="$1"
  local label="$2"
  local env_name="$3"
  local cmd="${!env_name:-}"
  if [[ -n "$cmd" ]]; then
    run_step "$name" "$label" "$ROOT_DIR" bash -c "$cmd"
    return $?
  fi
  skip_step "$name" "$label" "missing env: $env_name"
  return 0
}

run_release_checks() {
  local failures=0
  local reason=""
  local bare_install_cmd="${PHPANEL_BARE_INSTALL_CMD:-}"

  if [[ -n "$bare_install_cmd" ]]; then
    run_step "bare-install" "Bare install service health" "$ROOT_DIR" \
      bash -c "$bare_install_cmd" || failures=$((failures + 1))
  else
    run_step "bare-install" "Bare install service health" "$ROOT_DIR" \
      env "PHPANEL_HEALTH_URL=${PHPANEL_HEALTH_URL:-http://127.0.0.1:7980/api/health}" \
      bash -c 'systemctl is-active phpanel.service && curl -fsS "$PHPANEL_HEALTH_URL"' || failures=$((failures + 1))
  fi

  if [[ -n "${PHPANEL_BOOTSTRAP_MTLS_CMD:-}" ]]; then
    run_step "bootstrap-mtls" "Panel/agent bootstrap and mTLS" "$ROOT_DIR" \
      bash -c "$PHPANEL_BOOTSTRAP_MTLS_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_BOOTSTRAP_NODE_TOKENS 2>&1)"; then
    run_step "bootstrap-mtls" "Panel/agent bootstrap and mTLS" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_BOOTSTRAP_NODE_TOKENS=$PHPANEL_BOOTSTRAP_NODE_TOKENS" \
      scripts/smoke-test-bootstrap-mtls.sh || failures=$((failures + 1))
  else
    skip_step "bootstrap-mtls" "Panel/agent bootstrap and mTLS" "$reason"
  fi

  if [[ -n "${PHPANEL_TENANT_LIFECYCLE_CMD:-}" ]]; then
    run_step "tenant-lifecycle" "Tenant create/update/suspend/activate/delete" "$ROOT_DIR" \
      bash -c "$PHPANEL_TENANT_LIFECYCLE_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_TENANT_NODE_ID 2>&1)"; then
    run_step "tenant-lifecycle" "Tenant create/update/suspend/activate/delete" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_TENANT_NODE_ID=$PHPANEL_TENANT_NODE_ID" \
        "PHPANEL_TENANT_OWNER_ID=${PHPANEL_TENANT_OWNER_ID:-}" \
        "PHPANEL_TENANT_PLAN_ID=${PHPANEL_TENANT_PLAN_ID:-}" \
        "PHPANEL_TENANT_DOMAIN_SUFFIX=${PHPANEL_TENANT_DOMAIN_SUFFIX:-}" \
      bash -c 'set -euo pipefail; args=(tenant-lifecycle-smoke --node-id "$PHPANEL_TENANT_NODE_ID" --yes); if [[ -n "${PHPANEL_TENANT_OWNER_ID:-}" ]]; then args+=(--owner-id "$PHPANEL_TENANT_OWNER_ID"); fi; if [[ -n "${PHPANEL_TENANT_PLAN_ID:-}" ]]; then args+=(--plan-id "$PHPANEL_TENANT_PLAN_ID"); fi; if [[ -n "${PHPANEL_TENANT_DOMAIN_SUFFIX:-}" ]]; then args+=(--domain-suffix "$PHPANEL_TENANT_DOMAIN_SUFFIX"); fi; "$PHPANELCTL_BIN" "${args[@]}"' || failures=$((failures + 1))
  else
    skip_step "tenant-lifecycle" "Tenant create/update/suspend/activate/delete" "$reason"
  fi

  if [[ -n "${PHPANEL_CONTROL_PLANE_CMD:-}" ]]; then
    run_step "control-plane-events" "mTLS heartbeat, event drain, and cert renewal" "$ROOT_DIR" \
      bash -c "$PHPANEL_CONTROL_PLANE_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_CONTROL_PLANE_NODE_ID 2>&1)"; then
    run_step "control-plane-events" "mTLS heartbeat, event drain, and cert renewal" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_CONTROL_PLANE_NODE_ID=$PHPANEL_CONTROL_PLANE_NODE_ID" \
        "PHPANEL_CONTROL_PLANE_HEARTBEAT_WINDOW=${PHPANEL_CONTROL_PLANE_HEARTBEAT_WINDOW:-5m}" \
        "PHPANEL_CONTROL_PLANE_EVENT_TYPE=${PHPANEL_CONTROL_PLANE_EVENT_TYPE:-cert_renewed}" \
        "PHPANEL_CONTROL_PLANE_EVENT_SINCE=${PHPANEL_CONTROL_PLANE_EVENT_SINCE:-24h}" \
      bash -c 'set -euo pipefail; "$PHPANELCTL_BIN" verify-control-plane --node-id "$PHPANEL_CONTROL_PLANE_NODE_ID" --heartbeat-window "$PHPANEL_CONTROL_PLANE_HEARTBEAT_WINDOW" --require-event "$PHPANEL_CONTROL_PLANE_EVENT_TYPE" --event-since "$PHPANEL_CONTROL_PLANE_EVENT_SINCE"' || failures=$((failures + 1))
  else
    skip_step "control-plane-events" "mTLS heartbeat, event drain, and cert renewal" "$reason"
  fi

  if [[ -n "${PHPANEL_DOMAIN_DNS_SSL_CMD:-}" ]]; then
    run_step "domain-dns-ssl" "Domain, DNS, ACME/custom SSL, and renewal" "$ROOT_DIR" \
      bash -c "$PHPANEL_DOMAIN_DNS_SSL_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_DOMAIN_DNS_SSL_DOMAIN_ID 2>&1)"; then
    run_step "domain-dns-ssl" "Domain, DNS, ACME/custom SSL, and renewal" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_DOMAIN_DNS_SSL_DOMAIN_ID=$PHPANEL_DOMAIN_DNS_SSL_DOMAIN_ID" \
        "PHPANEL_DOMAIN_DNS_SSL_DNS_NODE_ID=${PHPANEL_DOMAIN_DNS_SSL_DNS_NODE_ID:-}" \
        "PHPANEL_DOMAIN_DNS_SSL_REQUIRE_DNS=${PHPANEL_DOMAIN_DNS_SSL_REQUIRE_DNS:-true}" \
        "PHPANEL_DOMAIN_DNS_SSL_REQUIRE_SSL=${PHPANEL_DOMAIN_DNS_SSL_REQUIRE_SSL:-true}" \
        "PHPANEL_DOMAIN_DNS_SSL_SSL_MODE=${PHPANEL_DOMAIN_DNS_SSL_SSL_MODE:-}" \
        "PHPANEL_DOMAIN_DNS_SSL_REQUIRE_RENEWAL_EVENT=${PHPANEL_DOMAIN_DNS_SSL_REQUIRE_RENEWAL_EVENT:-true}" \
        "PHPANEL_DOMAIN_DNS_SSL_RENEWAL_EVENT_SINCE=${PHPANEL_DOMAIN_DNS_SSL_RENEWAL_EVENT_SINCE:-24h}" \
      bash -c 'set -euo pipefail; args=(domain-dns-ssl-smoke --domain-id "$PHPANEL_DOMAIN_DNS_SSL_DOMAIN_ID" "--require-dns=$PHPANEL_DOMAIN_DNS_SSL_REQUIRE_DNS" "--require-ssl=$PHPANEL_DOMAIN_DNS_SSL_REQUIRE_SSL" "--require-renewal-event=$PHPANEL_DOMAIN_DNS_SSL_REQUIRE_RENEWAL_EVENT" "--renewal-event-since=$PHPANEL_DOMAIN_DNS_SSL_RENEWAL_EVENT_SINCE"); if [[ -n "${PHPANEL_DOMAIN_DNS_SSL_DNS_NODE_ID:-}" ]]; then args+=(--dns-node-id "$PHPANEL_DOMAIN_DNS_SSL_DNS_NODE_ID"); fi; if [[ -n "${PHPANEL_DOMAIN_DNS_SSL_SSL_MODE:-}" ]]; then args+=(--require-ssl-mode "$PHPANEL_DOMAIN_DNS_SSL_SSL_MODE"); fi; "$PHPANELCTL_BIN" "${args[@]}"' || failures=$((failures + 1))
  else
    skip_step "domain-dns-ssl" "Domain, DNS, ACME/custom SSL, and renewal" "$reason"
  fi

  if [[ -n "${PHPANEL_DNS_RECORD_CMD:-}" ]]; then
    run_step "dns-record-lifecycle" "DNS record create/update/delete propagation" "$ROOT_DIR" \
      bash -c "$PHPANEL_DNS_RECORD_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_DNS_RECORD_DOMAIN_ID 2>&1)"; then
    run_step "dns-record-lifecycle" "DNS record create/update/delete propagation" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_DNS_RECORD_DOMAIN_ID=$PHPANEL_DNS_RECORD_DOMAIN_ID" \
        "PHPANEL_DNS_RECORD_DNS_NODE_ID=${PHPANEL_DNS_RECORD_DNS_NODE_ID:-}" \
        "PHPANEL_DNS_RECORD_REQUIRE_ZONE_HEALTH=${PHPANEL_DNS_RECORD_REQUIRE_ZONE_HEALTH:-true}" \
        "PHPANEL_DNS_RECORD_NAME=${PHPANEL_DNS_RECORD_NAME:-}" \
      bash -c 'set -euo pipefail; args=(dns-record-lifecycle-smoke --domain-id "$PHPANEL_DNS_RECORD_DOMAIN_ID" "--require-zone-health=$PHPANEL_DNS_RECORD_REQUIRE_ZONE_HEALTH"); if [[ -n "${PHPANEL_DNS_RECORD_DNS_NODE_ID:-}" ]]; then args+=(--dns-node-id "$PHPANEL_DNS_RECORD_DNS_NODE_ID"); fi; if [[ -n "${PHPANEL_DNS_RECORD_NAME:-}" ]]; then args+=(--record-name "$PHPANEL_DNS_RECORD_NAME"); fi; "$PHPANELCTL_BIN" "${args[@]}"' || failures=$((failures + 1))
  else
    skip_step "dns-record-lifecycle" "DNS record create/update/delete propagation" "$reason"
  fi

  if [[ -n "${PHPANEL_DNS_ZONE_CMD:-}" ]]; then
    run_step "dns-zone-lifecycle" "DNS zone create/update/delete and health" "$ROOT_DIR" \
      bash -c "$PHPANEL_DNS_ZONE_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_DNS_ZONE_NODE_ID 2>&1)"; then
    run_step "dns-zone-lifecycle" "DNS zone create/update/delete and health" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_DNS_ZONE_NODE_ID=$PHPANEL_DNS_ZONE_NODE_ID" \
        "PHPANEL_DNS_ZONE_NAME=${PHPANEL_DNS_ZONE_NAME:-}" \
      bash -c 'set -euo pipefail; args=(dns-zone-lifecycle-smoke --dns-node-id "$PHPANEL_DNS_ZONE_NODE_ID"); if [[ -n "${PHPANEL_DNS_ZONE_NAME:-}" ]]; then args+=(--zone "$PHPANEL_DNS_ZONE_NAME"); fi; "$PHPANELCTL_BIN" "${args[@]}"' || failures=$((failures + 1))
  else
    skip_step "dns-zone-lifecycle" "DNS zone create/update/delete and health" "$reason"
  fi

  if [[ -n "${PHPANEL_CUSTOM_SSL_CMD:-}" ]]; then
    run_step "custom-ssl" "Custom SSL certificate domain smoke" "$ROOT_DIR" \
      bash -c "$PHPANEL_CUSTOM_SSL_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_CUSTOM_SSL_DOMAIN_ID 2>&1)"; then
    run_step "custom-ssl" "Custom SSL certificate domain smoke" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_CUSTOM_SSL_DOMAIN_ID=$PHPANEL_CUSTOM_SSL_DOMAIN_ID" \
        "PHPANEL_CUSTOM_SSL_DNS_NODE_ID=${PHPANEL_CUSTOM_SSL_DNS_NODE_ID:-}" \
        "PHPANEL_CUSTOM_SSL_REQUIRE_DNS=${PHPANEL_CUSTOM_SSL_REQUIRE_DNS:-false}" \
      bash -c 'set -euo pipefail; args=(domain-dns-ssl-smoke --domain-id "$PHPANEL_CUSTOM_SSL_DOMAIN_ID" "--require-dns=$PHPANEL_CUSTOM_SSL_REQUIRE_DNS" --require-ssl=true --require-ssl-mode custom); if [[ -n "${PHPANEL_CUSTOM_SSL_DNS_NODE_ID:-}" ]]; then args+=(--dns-node-id "$PHPANEL_CUSTOM_SSL_DNS_NODE_ID"); fi; "$PHPANELCTL_BIN" "${args[@]}"' || failures=$((failures + 1))
  else
    skip_step "custom-ssl" "Custom SSL certificate domain smoke" "$reason"
  fi

  if [[ -n "${PHPANEL_DATABASE_APP_CMD:-}" ]]; then
    run_step "database-app" "MariaDB/PostgreSQL plus db-manager access" "$ROOT_DIR" \
      bash -c "$PHPANEL_DATABASE_APP_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_DATABASE_APP_ACCOUNT_ID 2>&1)"; then
    run_step "database-app" "MariaDB/PostgreSQL plus db-manager access" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_DATABASE_APP_ACCOUNT_ID=$PHPANEL_DATABASE_APP_ACCOUNT_ID" \
        "PHPANEL_DATABASE_APP_ENGINES=${PHPANEL_DATABASE_APP_ENGINES:-mariadb postgresql}" \
        "PHPANEL_DATABASE_APP_NAME_PREFIX=${PHPANEL_DATABASE_APP_NAME_PREFIX:-phsmoke}" \
      bash -c 'set -euo pipefail; read -r -a engines <<< "$PHPANEL_DATABASE_APP_ENGINES"; for engine in "${engines[@]}"; do "$PHPANELCTL_BIN" database-app-smoke --account-id "$PHPANEL_DATABASE_APP_ACCOUNT_ID" --engine "$engine" --name-prefix "$PHPANEL_DATABASE_APP_NAME_PREFIX"; done' || failures=$((failures + 1))
  else
    skip_step "database-app" "MariaDB/PostgreSQL plus db-manager access" "$reason"
  fi

  if [[ -n "${PHPANEL_FILE_APP_CMD:-}" ]]; then
    run_step "file-app" "File-manager agent backend access" "$ROOT_DIR" \
      bash -c "$PHPANEL_FILE_APP_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_FILE_APP_ACCOUNT_ID 2>&1)"; then
    run_step "file-app" "File-manager agent backend access" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_FILE_APP_ACCOUNT_ID=$PHPANEL_FILE_APP_ACCOUNT_ID" \
        "PHPANEL_FILE_APP_PATH=${PHPANEL_FILE_APP_PATH:-}" \
      bash -c 'set -euo pipefail; args=(file-app-smoke --account-id "$PHPANEL_FILE_APP_ACCOUNT_ID"); if [[ -n "${PHPANEL_FILE_APP_PATH:-}" ]]; then args+=(--path "$PHPANEL_FILE_APP_PATH"); fi; "$PHPANELCTL_BIN" "${args[@]}"' || failures=$((failures + 1))
  else
    skip_step "file-app" "File-manager agent backend access" "$reason"
  fi

  if [[ -n "${PHPANEL_WEB_RUNTIME_CMD:-}" ]]; then
    run_step "web-runtime" "Web vhost and PHP runtime execution" "$ROOT_DIR" \
      bash -c "$PHPANEL_WEB_RUNTIME_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_WEB_RUNTIME_ACCOUNT_ID PHPANEL_WEB_RUNTIME_URL 2>&1)"; then
    run_step "web-runtime" "Web vhost and PHP runtime execution" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_WEB_RUNTIME_ACCOUNT_ID=$PHPANEL_WEB_RUNTIME_ACCOUNT_ID" \
        "PHPANEL_WEB_RUNTIME_URL=$PHPANEL_WEB_RUNTIME_URL" \
        "PHPANEL_WEB_RUNTIME_HOST_HEADER=${PHPANEL_WEB_RUNTIME_HOST_HEADER:-}" \
        "PHPANEL_WEB_RUNTIME_INSECURE_TLS=${PHPANEL_WEB_RUNTIME_INSECURE_TLS:-false}" \
      bash -c 'set -euo pipefail; args=(web-runtime-smoke --account-id "$PHPANEL_WEB_RUNTIME_ACCOUNT_ID" --url "$PHPANEL_WEB_RUNTIME_URL" "--insecure-skip-verify=$PHPANEL_WEB_RUNTIME_INSECURE_TLS"); if [[ -n "${PHPANEL_WEB_RUNTIME_HOST_HEADER:-}" ]]; then args+=(--host-header "$PHPANEL_WEB_RUNTIME_HOST_HEADER"); fi; "$PHPANELCTL_BIN" "${args[@]}"' || failures=$((failures + 1))
  else
    skip_step "web-runtime" "Web vhost and PHP runtime execution" "$reason"
  fi

  if [[ -n "${PHPANEL_RUNTIME_CATALOG_CMD:-}" ]]; then
    run_step "runtime-catalog" "Runtime catalog CRUD, scope, and push" "$ROOT_DIR" \
      bash -c "$PHPANEL_RUNTIME_CATALOG_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_RUNTIME_CATALOG_NODE_ID 2>&1)"; then
    run_step "runtime-catalog" "Runtime catalog CRUD, scope, and push" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_RUNTIME_CATALOG_NODE_ID=$PHPANEL_RUNTIME_CATALOG_NODE_ID" \
        "PHPANEL_RUNTIME_CATALOG_NAME=${PHPANEL_RUNTIME_CATALOG_NAME:-}" \
        "PHPANEL_RUNTIME_CATALOG_LABEL=${PHPANEL_RUNTIME_CATALOG_LABEL:-}" \
      bash -c 'set -euo pipefail; args=(runtime-catalog-smoke --node-id "$PHPANEL_RUNTIME_CATALOG_NODE_ID"); if [[ -n "${PHPANEL_RUNTIME_CATALOG_NAME:-}" ]]; then args+=(--name "$PHPANEL_RUNTIME_CATALOG_NAME"); fi; if [[ -n "${PHPANEL_RUNTIME_CATALOG_LABEL:-}" ]]; then args+=(--label "$PHPANEL_RUNTIME_CATALOG_LABEL"); fi; "$PHPANELCTL_BIN" "${args[@]}"' || failures=$((failures + 1))
  else
    skip_step "runtime-catalog" "Runtime catalog CRUD, scope, and push" "$reason"
  fi

  if [[ -n "${PHPANEL_RUNTIME_SWITCH_CMD:-}" ]]; then
    run_step "runtime-switch" "Tenant runtime switching" "$ROOT_DIR" \
      bash -c "$PHPANEL_RUNTIME_SWITCH_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_RUNTIME_SWITCH_ACCOUNT_ID PHPANEL_RUNTIME_SWITCH_NAME PHPANEL_RUNTIME_SWITCH_VERSION 2>&1)"; then
    run_step "runtime-switch" "Tenant runtime switching" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_RUNTIME_SWITCH_ACCOUNT_ID=$PHPANEL_RUNTIME_SWITCH_ACCOUNT_ID" \
        "PHPANEL_RUNTIME_SWITCH_NAME=$PHPANEL_RUNTIME_SWITCH_NAME" \
        "PHPANEL_RUNTIME_SWITCH_VERSION=$PHPANEL_RUNTIME_SWITCH_VERSION" \
      bash -c 'set -euo pipefail; "$PHPANELCTL_BIN" runtime-switch-smoke --account-id "$PHPANEL_RUNTIME_SWITCH_ACCOUNT_ID" --runtime "$PHPANEL_RUNTIME_SWITCH_NAME" --version "$PHPANEL_RUNTIME_SWITCH_VERSION"' || failures=$((failures + 1))
  else
    skip_step "runtime-switch" "Tenant runtime switching" "$reason"
  fi

  if [[ -n "${PHPANEL_NODE_OPS_CMD:-}" ]]; then
    run_step "node-ops" "Node outage write-gate and orphan handling" "$ROOT_DIR" \
      bash -c "$PHPANEL_NODE_OPS_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_NODE_OPS_ADMIN_TOKEN PHPANEL_NODE_OPS_ACCOUNT_ID PHPANEL_NODE_OPS_ORPHAN_NODE_ID PHPANEL_NODE_OPS_ORPHAN_TENANT_ID PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID PHPANEL_NODE_OPS_DATABASE_URL 2>&1)"; then
    run_step "node-ops" "Node outage write-gate and orphan handling" "$ROOT_DIR" \
      env "PHPANEL_NODE_OPS_ADMIN_TOKEN=$PHPANEL_NODE_OPS_ADMIN_TOKEN" \
        "PHPANEL_NODE_OPS_ACCOUNT_ID=$PHPANEL_NODE_OPS_ACCOUNT_ID" \
        "PHPANEL_NODE_OPS_ORPHAN_NODE_ID=$PHPANEL_NODE_OPS_ORPHAN_NODE_ID" \
        "PHPANEL_NODE_OPS_ORPHAN_TENANT_ID=$PHPANEL_NODE_OPS_ORPHAN_TENANT_ID" \
        "PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE=$PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE" \
        "PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID=$PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID" \
        "PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE=$PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE" \
        "PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID=$PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID" \
        "PHPANEL_NODE_OPS_ADOPT_DOMAIN_TYPE=${PHPANEL_NODE_OPS_ADOPT_DOMAIN_TYPE:-}" \
        "PHPANEL_NODE_OPS_ADOPT_DOCUMENT_ROOT=${PHPANEL_NODE_OPS_ADOPT_DOCUMENT_ROOT:-}" \
        "PHPANEL_NODE_OPS_PANEL_URL=${PHPANEL_NODE_OPS_PANEL_URL:-}" \
        "PHPANEL_NODE_OPS_STALE_INTERVAL=${PHPANEL_NODE_OPS_STALE_INTERVAL:-}" \
        "PHPANEL_NODE_OPS_DATABASE_URL=$PHPANEL_NODE_OPS_DATABASE_URL" \
        "PHPANEL_NODE_OPS_PSQL=${PHPANEL_NODE_OPS_PSQL:-}" \
        "PHPANEL_NODE_OPS_CURL=${PHPANEL_NODE_OPS_CURL:-}" \
      scripts/smoke-test-node-ops.sh || failures=$((failures + 1))
  else
    skip_step "node-ops" "Node outage write-gate and orphan handling" "$reason"
  fi

  if [[ -n "${PHPANEL_RECONCILER_DRIFT_CMD:-}" ]]; then
    run_step "reconciler-drift" "Reconciler drift repair event" "$ROOT_DIR" \
      bash -c "$PHPANEL_RECONCILER_DRIFT_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_RECONCILER_DRIFT_NODE_ID 2>&1)"; then
    run_step "reconciler-drift" "Reconciler drift repair event" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_RECONCILER_DRIFT_NODE_ID=$PHPANEL_RECONCILER_DRIFT_NODE_ID" \
        "PHPANEL_RECONCILER_DRIFT_EVENT_SINCE=${PHPANEL_RECONCILER_DRIFT_EVENT_SINCE:-24h}" \
      bash -c 'set -euo pipefail; "$PHPANELCTL_BIN" verify-control-plane --node-id "$PHPANEL_RECONCILER_DRIFT_NODE_ID" --heartbeat-window 5m --require-event drift_fixed --event-since "$PHPANEL_RECONCILER_DRIFT_EVENT_SINCE"' || failures=$((failures + 1))
  else
    skip_step "reconciler-drift" "Reconciler drift repair event" "$reason"
  fi

  run_step "bootstrap-validation" "Agent bootstrap validation" "$ROOT_DIR" \
    sudo "$PHPANEL_AGENT_BIN" --validate-bootstrap --config /etc/phpanel/agent.yaml || failures=$((failures + 1))

  if reason="$(missing_env PHPANEL_MIGRATION_ACCOUNT_ID PHPANEL_MIGRATION_DEST_NODE_ID 2>&1)"; then
    run_step "migration" "Multi-node account migration" "$ROOT_DIR" \
      "$PHPANELCTL_BIN" migrate-account --to-node "$PHPANEL_MIGRATION_DEST_NODE_ID" \
      --yes "$PHPANEL_MIGRATION_ACCOUNT_ID" || failures=$((failures + 1))
  else
    skip_step "migration" "Multi-node account migration" "$reason"
  fi

  run_step "mail-local" "Host-local Postfix/Dovecot delivery" "$AGENT_REPO" \
    go_test_evidence sudo env "$GO_PATH_ENV" PHPANEL_MAIL_E2E=1 "$GO_BIN" test -v ./internal/provisioner/mail \
    -run TestMailProvisionerLiveDeliveryE2E -count=1 || failures=$((failures + 1))

  if reason="$(missing_env PHPANEL_SMOKE_MAIL_HOST PHPANEL_SMOKE_MAILBOX PHPANEL_SMOKE_MAIL_PASSWORD 2>&1)"; then
    run_step "mail-external" "External SMTP/IMAP mailbox smoke" "$AGENT_REPO" \
      env "PHPANEL_SMOKE_MAIL_HOST=$PHPANEL_SMOKE_MAIL_HOST" \
        "PHPANEL_SMOKE_MAILBOX=$PHPANEL_SMOKE_MAILBOX" \
        "PHPANEL_SMOKE_MAIL_PASSWORD=$PHPANEL_SMOKE_MAIL_PASSWORD" \
      bash -c 'scripts/smoke-test-mail.sh "$PHPANEL_SMOKE_MAIL_HOST" "$PHPANEL_SMOKE_MAILBOX" "$PHPANEL_SMOKE_MAIL_PASSWORD"' || failures=$((failures + 1))
  else
    skip_step "mail-external" "External SMTP/IMAP mailbox smoke" "$reason"
  fi

  if reason="$(missing_env PHPANEL_MAIL_DNS_DOMAIN 2>&1)"; then
    run_step "mail-dns" "Mail MX/SPF/DMARC/DKIM DNS smoke" "$ROOT_DIR" \
      env "PHPANEL_MAIL_DNS_DOMAIN=$PHPANEL_MAIL_DNS_DOMAIN" \
        "PHPANEL_MAIL_DNS_SELECTOR=${PHPANEL_MAIL_DNS_SELECTOR:-phpanel}" \
        "PHPANEL_MAIL_DNS_RESOLVER=${PHPANEL_MAIL_DNS_RESOLVER:-}" \
      scripts/smoke-test-mail-dns.sh || failures=$((failures + 1))
  else
    skip_step "mail-dns" "Mail MX/SPF/DMARC/DKIM DNS smoke" "$reason"
  fi

  if reason="$(missing_env PHPANEL_MAILBOX_USAGE_NODE_ID 2>&1)"; then
    run_step "mailbox-usage" "Mailbox usage event drain" "$ROOT_DIR" \
      env "PHPANELCTL_BIN=$PHPANELCTL_BIN" \
        "PHPANEL_MAILBOX_USAGE_NODE_ID=$PHPANEL_MAILBOX_USAGE_NODE_ID" \
        "PHPANEL_MAILBOX_USAGE_EVENT_SINCE=${PHPANEL_MAILBOX_USAGE_EVENT_SINCE:-24h}" \
      bash -c 'set -euo pipefail; "$PHPANELCTL_BIN" verify-control-plane --node-id "$PHPANEL_MAILBOX_USAGE_NODE_ID" --heartbeat-window 5m --require-event mailbox_usage --event-since "$PHPANEL_MAILBOX_USAGE_EVENT_SINCE"' || failures=$((failures + 1))
  else
    skip_step "mailbox-usage" "Mailbox usage event drain" "$reason"
  fi

  if reason="$(missing_env PHPANEL_WEBMAIL_URL PHPANEL_WEBMAIL_MAILBOX PHPANEL_WEBMAIL_PASSWORD 2>&1)"; then
    run_step "webmail" "Webmail login and folder smoke" "$ROOT_DIR" \
      env "PHPANEL_WEBMAIL_URL=$PHPANEL_WEBMAIL_URL" \
        "PHPANEL_WEBMAIL_MAILBOX=$PHPANEL_WEBMAIL_MAILBOX" \
        "PHPANEL_WEBMAIL_PASSWORD=$PHPANEL_WEBMAIL_PASSWORD" \
        "PHPANEL_WEBMAIL_IMAP_HOST=${PHPANEL_WEBMAIL_IMAP_HOST:-}" \
        "PHPANEL_WEBMAIL_IMAP_PORT=${PHPANEL_WEBMAIL_IMAP_PORT:-}" \
        "PHPANEL_WEBMAIL_SMTP_HOST=${PHPANEL_WEBMAIL_SMTP_HOST:-}" \
        "PHPANEL_WEBMAIL_SMTP_PORT=${PHPANEL_WEBMAIL_SMTP_PORT:-}" \
        "PHPANEL_WEBMAIL_CURL_INSECURE=${PHPANEL_WEBMAIL_CURL_INSECURE:-0}" \
      scripts/smoke-test-webmail.sh || failures=$((failures + 1))
  else
    skip_step "webmail" "Webmail login and folder smoke" "$reason"
  fi

  run_step "cron" "Cron execution and cleanup" "$AGENT_REPO" \
    go_test_evidence sudo env "$GO_PATH_ENV" PHPANEL_CRON_E2E=1 "$GO_BIN" test -v ./internal/provisioner/cron \
    -run TestCronProvisionerLiveE2E -count=1 || failures=$((failures + 1))

  run_step "nsjail" "Nsjail isolation" "$AGENT_REPO" \
    go_test_evidence sudo env "$GO_PATH_ENV" PHPANEL_NSJAIL_E2E=1 "$GO_BIN" test -v ./internal/provisioner/runtime \
    -run TestNsjailIsolationE2E -count=1 || failures=$((failures + 1))

  if reason="$(missing_env PHPANEL_BACKUP_S3_REPO PHPANEL_BACKUP_S3_RESTIC_PASSWORD PHPANEL_BACKUP_S3_ACCESS_KEY PHPANEL_BACKUP_S3_SECRET_KEY 2>&1)"; then
    run_step "backup-s3" "Restic S3 backup/restore/forget" "$AGENT_REPO" \
      go_test_evidence env "$GO_PATH_ENV" PHPANEL_BACKUP_S3_E2E=1 "$GO_BIN" test -v ./internal/backup \
      -run TestResticS3E2E -count=1 || failures=$((failures + 1))
  else
    skip_step "backup-s3" "Restic S3 backup/restore/forget" "$reason"
  fi

  if reason="$(missing_env PHPANEL_BACKUP_DB_E2E_ACCOUNT 2>&1)"; then
    run_step "backup-db" "Database restore content smoke" "$AGENT_REPO" \
      go_test_evidence sudo env "$GO_PATH_ENV" PHPANEL_BACKUP_DB_E2E=1 "PHPANEL_BACKUP_DB_E2E_ACCOUNT=$PHPANEL_BACKUP_DB_E2E_ACCOUNT" \
      "$GO_BIN" test -v ./internal/backup -run 'TestRestore.*E2E' -count=1 || failures=$((failures + 1))
  else
    skip_step "backup-db" "Database restore content smoke" "$reason"
  fi

  run_step "io-throttle" "eBPF I/O meter and cgroup freezer" "$AGENT_REPO" \
    go_test_evidence sudo env "$GO_PATH_ENV" "$GO_BIN" test -v ./internal/iothrottle \
    -run '^(TestMeter_CountsIO|TestFreezer_RealCgroupFreezesProcess)$' -count=1 || failures=$((failures + 1))

  run_step "cgroup-live" "Tenant cgroup attach and teardown" "$AGENT_REPO" \
    go_test_evidence sudo env "$GO_PATH_ENV" "$GO_BIN" test -v ./cmd/cgexec ./internal/provisioner/system \
    -run '^(TestAttachCgroupLive|TestDeprovisionKillsCgroupProcessesBeforeTeardown)$' -count=1 || failures=$((failures + 1))

  if reason="$(missing_env PHPANEL_TEST_NGINX 2>&1)"; then
    run_step "nginx-serving" "Live nginx symlink guard and HTTPS serving" "$AGENT_REPO" \
      go_test_evidence sudo env "$GO_PATH_ENV" "PHPANEL_TEST_NGINX=$PHPANEL_TEST_NGINX" \
      "$GO_BIN" test -v ./internal/provisioner/web/nginx ./internal/provisioner/ssl \
      -run '^(TestSymlinkGuardWithLiveNginx|TestTLSProtectedDirectoriesWithLiveNginx)$' -count=1 || failures=$((failures + 1))
  else
    skip_step "nginx-serving" "Live nginx symlink guard and HTTPS serving" "$reason"
  fi

  if reason="$(missing_env PHPANEL_WAF_URL 2>&1)"; then
    run_step "waf" "WAF blocks an attack on a live vhost" "$ROOT_DIR" \
      env "PHPANEL_WAF_URL=$PHPANEL_WAF_URL" \
        "PHPANEL_WAF_HOST_HEADER=${PHPANEL_WAF_HOST_HEADER:-}" \
        "PHPANEL_WAF_INSECURE_TLS=${PHPANEL_WAF_INSECURE_TLS:-false}" \
      scripts/smoke-test-waf.sh || failures=$((failures + 1))
  else
    skip_step "waf" "WAF blocks an attack on a live vhost" "$reason"
  fi

  if reason="$(missing_env PHPANEL_QUOTA_ACCOUNT 2>&1)"; then
    run_step "disk-quota" "Tenant disk quota enforcement" "$ROOT_DIR" \
      env "PHPANEL_QUOTA_ACCOUNT=$PHPANEL_QUOTA_ACCOUNT" \
      scripts/smoke-test-disk-quota.sh || failures=$((failures + 1))
  else
    skip_step "disk-quota" "Tenant disk quota enforcement" "$reason"
  fi

  if reason="$(missing_env PHPANEL_TEST_POSTGRES_PORT PHPANEL_TEST_POSTGRES_PASSWORD 2>&1)"; then
    run_step "postgres-provisioner" "PostgreSQL provisioner against a live server" "$AGENT_REPO" \
      go_test_evidence env "$GO_PATH_ENV" "PHPANEL_TEST_POSTGRES_PORT=$PHPANEL_TEST_POSTGRES_PORT" \
        "PHPANEL_TEST_POSTGRES_PASSWORD=$PHPANEL_TEST_POSTGRES_PASSWORD" \
      "$GO_BIN" test -v ./internal/provisioner/db \
      -run '^TestPostgres.*WithLive(Server|Catalog)$' -count=1 || failures=$((failures + 1))
  else
    skip_step "postgres-provisioner" "PostgreSQL provisioner against a live server" "$reason"
  fi

  run_step "cpanel-docroot" "cPanel document root extracts tenant-owned" "$AGENT_REPO" \
    go_test_evidence sudo env "$GO_PATH_ENV" PHPANEL_MIGRATION_E2E=1 "$GO_BIN" test -v ./internal/files \
    -run '^TestExtractCpanelDocrootLandsTenantOwnedE2E$' -count=1 || failures=$((failures + 1))

  if reason="$(missing_env PHPANEL_DB_E2E_TENANT_UID PHPANEL_DB_E2E_TENANT_GID PHPANEL_DB_E2E_DATABASE PHPANEL_DB_E2E_USERNAME PHPANEL_DB_E2E_PASSWORD 2>&1)"; then
    run_step "cpanel-db-import" "cPanel dump import runs no command as root" "$AGENT_REPO" \
      go_test_evidence sudo env "$GO_PATH_ENV" PHPANEL_DB_E2E=1 \
        "PHPANEL_DB_E2E_TENANT_UID=$PHPANEL_DB_E2E_TENANT_UID" \
        "PHPANEL_DB_E2E_TENANT_GID=$PHPANEL_DB_E2E_TENANT_GID" \
        "PHPANEL_DB_E2E_DATABASE=$PHPANEL_DB_E2E_DATABASE" \
        "PHPANEL_DB_E2E_USERNAME=$PHPANEL_DB_E2E_USERNAME" \
        "PHPANEL_DB_E2E_PASSWORD=$PHPANEL_DB_E2E_PASSWORD" \
      "$GO_BIN" test -v ./internal/databases \
      -run '^TestImportCpanelDumpCannotRunCommandsAsRootE2E$' -count=1 || failures=$((failures + 1))
  else
    skip_step "cpanel-db-import" "cPanel dump import runs no command as root" "$reason"
  fi

  # The account row runs first: the import below drops to that account.
  run_step "cluster-import-account" "Cluster import account creation" "$AGENT_REPO" \
    go_test_evidence sudo env "$GO_PATH_ENV" PHPANEL_CLUSTER_IMPORT_E2E=1 "$GO_BIN" test -v ./internal/host \
    -run '^TestEnsureClusterImportAccountE2E$' -count=1 || failures=$((failures + 1))

  run_step "cluster-import" "Cluster dump import runs no command as root" "$AGENT_REPO" \
    go_test_evidence sudo env "$GO_PATH_ENV" PHPANEL_CLUSTER_IMPORT_E2E=1 "$GO_BIN" test -v ./internal/databases \
    -run '^TestClusterImportCannotRunCommandsAsRootE2E$' -count=1 || failures=$((failures + 1))

  run_step "runtime-update-readiness" "Runtime/update package readiness" "$AGENT_REPO" \
    bash -c 'if command -v apt-cache >/dev/null 2>&1; then apt-cache policy phpanel-agent; elif command -v dnf >/dev/null 2>&1; then dnf repoquery phpanel-agent; else echo "no supported package manager"; exit 1; fi; systemctl is-enabled phpanel-agent-rollback.service' || failures=$((failures + 1))

  if [[ -n "${PHPANEL_UPDATE_ROLLBACK_CMD:-}" ]]; then
    run_step "update-rollback" "Update pin install and rollback behavior" "$ROOT_DIR" \
      bash -c "$PHPANEL_UPDATE_ROLLBACK_CMD" || failures=$((failures + 1))
  elif reason="$(missing_env PHPANEL_UPDATE_ROLLBACK_TARGET_VERSION 2>&1)"; then
    run_step "update-rollback" "Update pin install and rollback behavior" "$AGENT_REPO" \
      sudo env "PHPANEL_UPDATE_ROLLBACK_TARGET_VERSION=$PHPANEL_UPDATE_ROLLBACK_TARGET_VERSION" \
        "PHPANEL_UPDATE_ROLLBACK_ROLLBACK_VERSION=${PHPANEL_UPDATE_ROLLBACK_ROLLBACK_VERSION:-}" \
      bash -c 'set -euo pipefail; args=(--target-version "$PHPANEL_UPDATE_ROLLBACK_TARGET_VERSION"); if [[ -n "${PHPANEL_UPDATE_ROLLBACK_ROLLBACK_VERSION:-}" ]]; then args+=(--rollback-version "$PHPANEL_UPDATE_ROLLBACK_ROLLBACK_VERSION"); fi; scripts/smoke-test-update-rollback.sh "${args[@]}"' || failures=$((failures + 1))
  else
    skip_step "update-rollback" "Update pin install and rollback behavior" "$reason"
  fi

  return "$failures"
}

DISTRO="$(detect_distro)"
if [[ "$REQUIRE_COMPLETE_INPUTS" -eq 1 ]]; then
  require_release_inputs
  exit $?
fi

if [[ -z "$OUT_DIR" ]]; then
  safe_distro="$(printf "%s" "$DISTRO" | tr ' /' '__' | tr -cd '[:alnum:]_.-')"
  OUT_DIR="$ROOT_DIR/dist/release-evidence/$(date -u '+%Y%m%dT%H%M%SZ')-$safe_distro"
fi
SUMMARY="$OUT_DIR/summary.tsv"

if [[ "$PRINT_PLAN" -eq 1 ]]; then
  printf "Release evidence plan for %s\n" "$DISTRO"
  printf "Panel repo: %s\n" "$ROOT_DIR"
  printf "Agent repo: %s\n\n" "$AGENT_REPO"
  run_release_checks
  exit 0
fi

mkdir -p "$OUT_DIR"
printf "timestamp\tname\tstatus\texit_code\tlog_file\tlabel\tdetail\n" >"$SUMMARY"
{
  printf "distro=%s\n" "$DISTRO"
  printf "panel_repo=%s\n" "$ROOT_DIR"
  printf "agent_repo=%s\n" "$AGENT_REPO"
  printf "started_at=%s\n" "$(timestamp)"
} >"$OUT_DIR/metadata.env"

code=0
if run_release_checks; then
  printf "release evidence complete: %s\n" "$OUT_DIR"
  exit 0
else
  code=$?
fi
printf "release evidence completed with %s failing checks: %s\n" "$code" "$OUT_DIR" >&2
exit 1
