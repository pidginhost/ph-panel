#!/usr/bin/env bash
# Provisions a bare Debian-family host (Ubuntu 26.04, Ubuntu 24.04,
# Debian 13) as a phpanel control plane in one shot. Stages the panel binary, account + admin SPA bundles,
# the four per-tenant apps (file/db/dns/webmail), and the agent
# binaries the panel serves to fresh nodes via /api/install/agent.sh.
#
# Layout produced by the bundle this script ships in:
#
#   ./bin/phpanel              # panel core binary
#   ./bin/phpanelctl           # ops CLI (optional but recommended)
#   ./admin/dist/              # admin SPA static assets
#   ./account/dist/            # account SPA static assets
#   ./agent/phpanel-agent      # agent binary served to new nodes
#   ./agent/phpanel-agent-tool # operator tool served beside it
#   ./agent/phpanel-cgexec     # tenant cron helper served beside it
#   (each may carry a -linux-amd64 suffix, as the bundle names them)
#   ./apps/<app>/<app>         # 4 per-tenant app servers
#   ./apps/<app>/dist/         # 4 per-tenant app SPAs
#
# Usage:
#   sudo ./install.sh <public-url>
# Example:
#   sudo ./install.sh http://203.0.113.42:7980
#
# `public-url` is the externally-reachable admin endpoint. The same
# host is reused for account + per-tenant apps; HTTPS/TLS termination
# is layered on top via deploy/panel-https/install.sh after this
# completes.

set -euo pipefail

# Same knobs install-apps.sh and panel-https/install.sh use: stage every
# host path below a prefix so scripts-test can run the installer without a
# real /etc. Empty in production, which leaves the paths as they were.
ROOT_PREFIX="${PHPANEL_INSTALL_ROOT:-}"
ROOT_PREFIX="${ROOT_PREFIX%/}"

prefix_path() {
    printf '%s%s' "$ROOT_PREFIX" "$1"
}

if [[ -z "$ROOT_PREFIX" && $EUID -ne 0 ]]; then echo "must run as root" >&2; exit 1; fi
# Every package step below is apt. Refuse other distros before touching
# the host instead of failing halfway with a partial install.
if ! command -v apt-get >/dev/null 2>&1; then
    echo "this installer supports Debian-family hosts only (Ubuntu 26.04, Ubuntu 24.04, Debian 13): apt-get not found" >&2
    exit 1
fi
# shellcheck source=deploy/bare-vm/install-apps.sh
. "$(dirname "${BASH_SOURCE[0]}")/install-apps.sh"

PUBLIC_URL="${1:-}"
if [[ -z "$PUBLIC_URL" ]]; then
    echo "usage: $0 <public-url> [<acme-email>]" >&2
    echo "       <public-url>   externally-reachable admin URL (http://host:7980)" >&2
    echo "       <acme-email>   optional Let's Encrypt registration email." >&2
    echo "                      Without this the agent boots with ACME disabled and" >&2
    echo "                      every domain SSL toggle stays in 'cert provisioning'" >&2
    echo "                      forever. Pass an address here OR set ssl.acme.email" >&2
    echo "                      in the admin SPA before enrolling nodes (nodes enrolled" >&2
    echo "                      earlier need an agent restart)." >&2
    exit 2
fi
ACME_EMAIL="${2:-${PHPANEL_ACME_EMAIL:-}}"

# SRC must point at the bundle root where bin/, admin/, account/,
# agent/, apps/ live as siblings of deploy/, not at the install
# script directory itself. Climbing two levels up resolves correctly
# whether the operator runs the script via its in-bundle path
# (`deploy/bare-vm/install.sh`) or its absolute path after extract.
SRC="${PHPANEL_BUNDLE_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}"
INSTALL_DIR="$(prefix_path /opt/phpanel)"
ETC_DIR="$(prefix_path /etc/phpanel)"
PANEL_ENV="$ETC_DIR/env"
OPERATOR_ENV="$ETC_DIR/operator.env"
SYSTEMD_DIR="$(prefix_path /etc/systemd/system)"
# Enabled by deploy/panel-https/install.sh. While it exists the overlay
# owns the public origins and has closed the plain-HTTP panel ports.
OVERLAY_VHOST="$(prefix_path /etc/nginx/sites-enabled/phpanel)"
SERVICE_USER="phpanel"
DB_USER="phpanel"
DB_NAME="phpanel"

# Refuse unsupported env syntax before changing secrets or stopping the
# service. Both systemd and the CLI must see the same literal values.
read_panel_env "$PANEL_ENV" "$OPERATOR_ENV" >/dev/null
operator_database_url="$(read_panel_value DATABASE_URL "$OPERATOR_ENV")"

# Strip scheme + port from PUBLIC_URL to derive a bare host. The
# control-plane gRPC SAN is the host alone (no port); the agent
# installer template uses host:port. Both come from this single
# input so the operator only types one URL.
PUBLIC_HOST="$(echo "$PUBLIC_URL" | sed -E 's,^https?://,,; s,/.*,,; s,:.*,,')"
if [[ -z "$PUBLIC_HOST" ]]; then
    echo "could not parse host from PUBLIC_URL=$PUBLIC_URL" >&2
    exit 2
fi

url_with_port() {
    local url="$1"
    local port="$2"
    local rewritten
    rewritten="$(printf '%s' "$url" | sed -E "s#^(https?://[^/:]+)(:[0-9]+)?(/.*)?\$#\1:${port}#")"
    if [[ "$rewritten" == "$url" && ! "$url" =~ :[0-9]+/?$ ]]; then
        echo "could not derive port ${port} URL from PUBLIC_URL=$url" >&2
        exit 2
    fi
    printf '%s' "$rewritten"
}

ACCOUNT_PUBLIC_URL="$(url_with_port "$PUBLIC_URL" 7979)"

# The binary alone does not prove CSM enabled or applied its firewall.
# Check before publishing services, and never disable another firewall
# automatically: its rules may be the host's only effective protection.
CSM_BIN="$(prefix_path /opt/csm/csm)"
CSM_FIREWALL=0
if [[ -x "$CSM_BIN" ]]; then
    if command -v ufw >/dev/null 2>&1; then
        if ! ufw_status="$(LC_ALL=C ufw status)"; then
            echo "cannot determine ufw status; resolve it before installing with CSM" >&2
            exit 1
        fi
        if ! grep -qx 'Status: inactive' <<<"$ufw_status"; then
            echo "CSM requires ufw to be inactive; verify CSM protection and disable ufw before rerunning" >&2
            exit 1
        fi
    fi
    if ! command -v jq >/dev/null 2>&1; then
        apt-get update -qq
        DEBIAN_FRONTEND=noninteractive apt-get install -y -qq jq
    fi
    if ! csm_status="$("$CSM_BIN" status --json)"; then
        echo "cannot read CSM firewall status; restore CSM before rerunning" >&2
        exit 1
    fi
    if ! jq -e '.status == "running" and .automation.firewall_enabled == true and .automation.firewall_managed == true' \
        <<<"$csm_status" >/dev/null; then
        echo "CSM is not managing its firewall; enable firewall.enabled and resolve CSM startup errors before rerunning" >&2
        exit 1
    fi
    CSM_FIREWALL=1
fi

# Generate fresh secrets on first install, persist them in a root-
# owned file so re-runs reuse them. Without this, a re-run rolls a
# new DB_PASS while the postgres role keeps the original (CREATE
# ROLE skipped because the role already exists), and the panel
# rejects every connection with "password authentication failed".
# Operators rotate later via phpanelctl rotate-encryption-key +
# a manual edit of this file.
SECRETS_FILE="$ETC_DIR/secrets.env"
stored_owner_password=""
if [[ -f "$SECRETS_FILE" ]]; then
    # shellcheck disable=SC1090
    . "$SECRETS_FILE"
    stored_owner_password="${ADMIN_PASSWORD:-}"
    echo "==> reusing persisted secrets from $SECRETS_FILE"
fi
# The panel env still holds the live values when the secrets file lacks
# one (it never carried CORE_SERVICE_TOKEN before) or was lost, and
# webmail and the postgres role hold copies of them. Reuse those before
# generating: a new token makes webmail's filter calls fail with 401, and
# a new ENCRYPTION_KEY strands every encrypted row.
panel_env_value() {
    local line
    line="$(grep -m1 "^$1=" "$PANEL_ENV" 2>/dev/null)" || return 0
    printf '%s' "${line#*=}"
}
# Agents dial the panel's gRPC control port, 9090 by default. Agents serve
# their own gRPC on 9090 too, so a host that also runs a node moves the
# panel's port with PHPANEL_GRPC_PORT. A rerun keeps the port the panel
# env already has: enrolled agents dial it.
normalize_grpc_port() {
    local port="$1"
    if [[ "$port" =~ ^[0-9]{1,5}$ ]]; then
        port=$((10#$port))
        if (( port >= 1 && port <= 65535 && port != 7979 && port != 7980 )); then
            printf '%s' "$port"
            return 0
        fi
    fi
    echo "PHPANEL_GRPC_PORT must be a TCP port other than 7979 and 7980, got: $1" >&2
    return 2
}
stored_grpc_listen="$(panel_env_value PHPANEL_GRPC_LISTEN)"
if [[ -n "$stored_grpc_listen" ]]; then
    GRPC_PORT="$(normalize_grpc_port "${stored_grpc_listen##*:}")"
    if [[ -n "${PHPANEL_GRPC_PORT:-}" ]]; then
        requested_grpc_port="$(normalize_grpc_port "$PHPANEL_GRPC_PORT")"
        if [[ "$requested_grpc_port" != "$GRPC_PORT" ]]; then
            echo "PHPANEL_GRPC_PORT conflicts with the saved port $GRPC_PORT; enrolled agents still dial it" >&2
            exit 2
        fi
    fi
else
    GRPC_PORT="$(normalize_grpc_port "${PHPANEL_GRPC_PORT:-9090}")"
fi
GRPC_LISTEN="0.0.0.0:${GRPC_PORT}"
GRPC_SERVER_ADDR="${PUBLIC_HOST}:${GRPC_PORT}"
decode_url_password() {
    local encoded="$1" decoded="" char hex
    while [[ -n "$encoded" ]]; do
        char="${encoded:0:1}"
        encoded="${encoded:1}"
        if [[ "$char" == '%' ]]; then
            hex="${encoded:0:2}"
            if [[ ! "$hex" =~ ^[[:xdigit:]]{2}$ || "$hex" == 00 ]]; then
                echo "invalid URL-encoded database password" >&2
                return 1
            fi
            printf -v char '%b' "\\x$hex"
            encoded="${encoded:2}"
        fi
        decoded+="$char"
    done
    # A line-oriented env file and psql input cannot preserve these.
    if [[ "$decoded" == *$'\n'* || "$decoded" == *$'\r'* ]]; then
        echo "database password must be a single line" >&2
        return 1
    fi
    printf '%s' "$decoded"
}

encode_url_password() {
    local LC_ALL=C password="$1" encoded="" char hex i
    for ((i = 0; i < ${#password}; i++)); do
        char="${password:i:1}"
        case "$char" in
            [a-zA-Z0-9.~_-]) encoded+="$char" ;;
            *) printf -v hex '%%%02X' "'$char"; encoded+="$hex" ;;
        esac
    done
    printf '%s' "$encoded"
}

: "${JWT_SECRET:=$(panel_env_value JWT_SECRET)}"
: "${ENCRYPTION_KEY:=$(panel_env_value ENCRYPTION_KEY)}"
: "${CORE_SERVICE_TOKEN:=$(panel_env_value CORE_SERVICE_TOKEN)}"
db_url_re='^postgres(ql)?://[^:/@]+:([^@]+)@'
if [[ -z "${DB_PASS:-}" && "$(panel_env_value DATABASE_URL)" =~ $db_url_re ]]; then
    DB_PASS="$(decode_url_password "${BASH_REMATCH[2]}")"
fi
if [[ -f "$PANEL_ENV" ]]; then
    for key in DB_PASS JWT_SECRET ENCRYPTION_KEY; do
        if [[ -z "${!key:-}" ]]; then
            echo "$key is missing from the existing installation; restore it before rerunning" >&2
            exit 1
        fi
    done
fi
: "${DB_PASS:=$(openssl rand -hex 16)}"
: "${JWT_SECRET:=$(openssl rand -hex 32)}"
: "${ENCRYPTION_KEY:=$(openssl rand -hex 32)}"
: "${CORE_SERVICE_TOKEN:=$(openssl rand -hex 32)}"
if [[ "$DB_PASS" == *$'\n'* || "$DB_PASS" == *$'\r'* ]]; then
    echo "database password must be a single line" >&2
    exit 2
fi
DATABASE_URL="postgres://$DB_USER:$(encode_url_password "$DB_PASS")@127.0.0.1:5432/$DB_NAME?sslmode=disable"
# Initial admin owner. Override any of the three by exporting
# PHPANEL_ADMIN_* before running this script. The password is generated
# only when the owner is created (see "create owner" below): an existing
# owner keeps its own, so a new one would be stored and printed for
# nothing.
: "${ADMIN_USERNAME:=${PHPANEL_ADMIN_USERNAME:-admin}}"
: "${ADMIN_EMAIL:=${PHPANEL_ADMIN_EMAIL:-${ACME_EMAIL:-admin@${PUBLIC_HOST}}}}"
: "${ADMIN_PASSWORD:=${PHPANEL_ADMIN_PASSWORD:-}}"
if [[ "$ADMIN_PASSWORD" == *$'\n'* || "$ADMIN_PASSWORD" == *$'\r'* ]]; then
    echo "owner password must be a single line" >&2
    exit 2
fi
write_secrets() {
    local owner_password="$1"
    mkdir -p "$ETC_DIR"
    chmod 0750 "$ETC_DIR"
    (
        umask 077
        # This file is sourced by bash on reruns. Passwords are data,
        # including spaces, quotes and command-substitution characters.
        printf '%s=%q\n' \
            DB_PASS "$DB_PASS" \
            JWT_SECRET "$JWT_SECRET" \
            ENCRYPTION_KEY "$ENCRYPTION_KEY" \
            CORE_SERVICE_TOKEN "$CORE_SERVICE_TOKEN" \
            ADMIN_USERNAME "$ADMIN_USERNAME" >"$SECRETS_FILE"
        if [[ -n "$owner_password" ]]; then
            printf 'ADMIN_PASSWORD=%q\n' "$owner_password" >>"$SECRETS_FILE"
        fi
    )
    chmod 0600 "$SECRETS_FILE"
}
write_secrets "$stored_owner_password"

echo "==> apt update + base packages"
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
base_packages=(postgresql redis-server openssl curl ca-certificates restic)
if [[ "$CSM_FIREWALL" -eq 0 ]]; then
    base_packages+=(ufw)
fi
apt-get install -y -qq "${base_packages[@]}"

echo "==> service user"
if ! id -u "$SERVICE_USER" >/dev/null 2>&1; then
    useradd --system --home-dir "$INSTALL_DIR" --shell /usr/sbin/nologin "$SERVICE_USER"
fi

echo "==> stage $INSTALL_DIR"
mkdir -p "$INSTALL_DIR"
# Stop the panel before restaging. On a re-run (upgrade) the bin/phpanel
# binary is the running service's text, so `cp` over it fails with
# "Text file busy" (ETXTBSY) and aborts under `set -e`. Stopping first
# releases the inode; the unit is (re)started at the end of this script.
# `|| true` covers the first install where the unit does not exist yet.
systemctl stop phpanel.service 2>/dev/null || true
for dir in bin admin account agent; do
    if [[ -d "$SRC/$dir" ]]; then
        cp -r "$SRC/$dir" "$INSTALL_DIR/"
    fi
done
if [[ -d "$INSTALL_DIR/bin" ]]; then
    chmod +x "$INSTALL_DIR/bin/"* 2>/dev/null || true
fi
if [[ -d "$INSTALL_DIR/agent" ]]; then
    chmod +x "$INSTALL_DIR/agent/"* 2>/dev/null || true
fi
# Root runs phpanelctl from here and nodes run the agent binaries as root, so
# the service user may read and run these files but not replace them.
chown -R "root:$SERVICE_USER" "$INSTALL_DIR"
chmod -R u+rwX,go+rX,go-w "$INSTALL_DIR"
# phpanelctl reads DATABASE_URL and the keys from its environment. The
# wrapper on root's PATH loads the panel env first, so operators run
# `sudo phpanelctl <command>`.
CTL_WRAPPER="$(prefix_path /usr/local/sbin)/phpanelctl"
if [[ -x "$INSTALL_DIR/bin/phpanelctl" ]]; then
    mkdir -p "$(dirname "$CTL_WRAPPER")"
    cat >"$CTL_WRAPPER" <<WRAPPER
#!/bin/sh
# Written by phpanel deploy/bare-vm/install.sh.
$(declare -f read_panel_env)
[ -f "$PANEL_ENV" ] || { echo "panel environment is missing" >&2; exit 1; }
entries=\$(read_panel_env "$PANEL_ENV" "$OPERATOR_ENV") || exit 1
while IFS= read -r entry; do
    [ -z "\$entry" ] || export "\$entry" || exit 1
done <<ENV_ENTRIES
\$entries
ENV_ENTRIES
exec $INSTALL_DIR/bin/phpanelctl "\$@"
WRAPPER
    chmod 0755 "$CTL_WRAPPER"
fi

echo "==> postgres role + db"
# CREATE on first run, ALTER on re-runs — keeps the role's password
# in lockstep with /etc/phpanel/secrets.env even when the operator
# rotates the secret out-of-band. The password goes in on stdin as a
# psql variable, never in argv, where any local user could read it
# through ps or /proc.
set_role_password() {
    local escaped="${DB_PASS//\\/\\\\}"
    escaped="${escaped//\'/\\\'}"
    sudo -u postgres psql -X -v ON_ERROR_STOP=1 -q >/dev/null <<SQL
\set db_pass '$escaped'
$1 ROLE $DB_USER WITH LOGIN PASSWORD :'db_pass';
SQL
}
if [[ -n "$operator_database_url" ]]; then
    # The operator owns this connection, including a manually rotated
    # local role. Do not reset its password to the generated default.
    echo "==> using operator-managed panel database"
else
    if sudo -u postgres psql -tAc "SELECT 1 FROM pg_roles WHERE rolname='$DB_USER'" | grep -q 1; then
        set_role_password ALTER
    else
        set_role_password CREATE
    fi
    sudo -u postgres psql -tAc "SELECT 1 FROM pg_database WHERE datname='$DB_NAME'" | grep -q 1 || \
        sudo -u postgres createdb -O "$DB_USER" "$DB_NAME"
fi

echo "==> services enabled"
systemctl enable --now redis-server postgresql

echo "==> $PANEL_ENV"
mkdir -p "$ETC_DIR"
chmod 0750 "$ETC_DIR"
chown root:"$SERVICE_USER" "$ETC_DIR"

# The AGENT_*_BINARY_PATH lines are set conditionally so the panel only
# advertises /api/downloads/{agent,agent-tool,cgexec}/linux-amd64 for a
# binary that is actually staged. Fresh-node bootstrap fails fast with a
# clear 503 naming the binary when the operator forgot to bundle one.
AGENT_BIN_LINE=""
for spec in AGENT_BINARY_PATH=phpanel-agent \
            AGENT_TOOL_BINARY_PATH=phpanel-agent-tool \
            AGENT_CGEXEC_BINARY_PATH=phpanel-cgexec; do
    var="${spec%%=*}"
    name="${spec#*=}"
    for candidate in "$INSTALL_DIR/agent/$name-linux-amd64" "$INSTALL_DIR/agent/$name"; do
        if [[ -f "$candidate" ]]; then
            AGENT_BIN_LINE+="$var=$candidate"$'\n'
            break
        fi
    done
done

# APP_URLS points at the four per-tenant apps installed by
# install-apps.sh in the same step. Even when install-apps.sh is
# deferred the panel remains functional — clicking an app just shows
# "service unreachable" instead of bouncing to localhost.
APP_URLS="file-manager=$(url_with_port "$PUBLIC_URL" 8081),db-manager=$(url_with_port "$PUBLIC_URL" 8082),dns-manager=$(url_with_port "$PUBLIC_URL" 8083),webmail=$(url_with_port "$PUBLIC_URL" 5177)"
ADMIN_PUBLIC_URL="$PUBLIC_URL"

# Behind the TLS overlay keep the https origins and app URLs it wrote:
# the plain-HTTP ones would hand browsers, app launches and new nodes
# ports the overlay closed.
if [[ -e "$OVERLAY_VHOST" ]]; then
    for pair in PUBLIC_URL=PHPANEL_PUBLIC_URL ADMIN_PUBLIC_URL=PHPANEL_ADMIN_PUBLIC_URL \
            ACCOUNT_PUBLIC_URL=PHPANEL_ACCOUNT_PUBLIC_URL APP_URLS=APP_URLS; do
        value="$(panel_env_value "${pair#*=}")"
        if [[ -n "$value" ]]; then
            printf -v "${pair%%=*}" '%s' "$value"
        fi
    done
fi

# The overlay sets the proxies the panel takes client addresses from. Keep
# the line as it is, an empty value too. Installers before this one dropped
# it, so behind the overlay a missing line comes back with its default.
TRUSTED_PROXIES_LINE=""
if [[ -f "$PANEL_ENV" ]] && grep -qE '^[[:space:]]*PHPANEL_TRUSTED_PROXIES[[:space:]]*=' "$PANEL_ENV"; then
    trusted_proxies="$(read_panel_value PHPANEL_TRUSTED_PROXIES "$PANEL_ENV")"
    TRUSTED_PROXIES_LINE="PHPANEL_TRUSTED_PROXIES=$(encode_panel_value "$trusted_proxies")"
elif [[ -e "$OVERLAY_VHOST" ]]; then
    TRUSTED_PROXIES_LINE="PHPANEL_TRUSTED_PROXIES=127.0.0.1/32"
fi

cat >"$PANEL_ENV" <<EOF
PHPANEL_HOST=0.0.0.0
PHPANEL_PORT=7979
PHPANEL_ADMIN_PORT=7980
PHPANEL_PUBLIC_URL=$PUBLIC_URL
# Cross-origin impersonation handoff: the admin SPA (this PUBLIC_URL,
# :7980) redirects to the account SPA (:7979) to assume a tenant, and
# back again to stop. Same host/scheme, account port 7979. Mirrors the
# APP_URLS port-swap.
PHPANEL_ADMIN_PUBLIC_URL=$ADMIN_PUBLIC_URL
PHPANEL_ACCOUNT_PUBLIC_URL=$ACCOUNT_PUBLIC_URL
PHPANEL_GRPC_LISTEN=$GRPC_LISTEN
PHPANEL_GRPC_SERVER_ADDRS=$GRPC_SERVER_ADDR
ADMIN_STATIC_DIR=$INSTALL_DIR/admin/dist
ACCOUNT_STATIC_DIR=$INSTALL_DIR/account/dist
DATABASE_URL=$DATABASE_URL
REDIS_URL=redis://127.0.0.1:6379/0
JWT_SECRET=$JWT_SECRET
ENCRYPTION_KEY=$ENCRYPTION_KEY
CORE_SERVICE_TOKEN=$CORE_SERVICE_TOKEN
APP_URLS=$APP_URLS
${TRUSTED_PROXIES_LINE}
${AGENT_BIN_LINE}
EOF
chmod 0640 "$PANEL_ENV"
chown root:"$SERVICE_USER" "$PANEL_ENV"

# Every run rewrites the panel env above, so operator settings such as
# PHPANEL_CSM_INFRA_IPS live in operator.env: written once, never replaced,
# loaded after the panel env so its values win.
if [[ ! -f "$OPERATOR_ENV" ]]; then
    umask 077
    cat >"$OPERATOR_ENV" <<EOF
# Operator settings for the panel. deploy/bare-vm/install.sh writes this
# file once and never replaces it. Values here override /etc/phpanel/env,
# which every installer run rewrites.
EOF
    umask 022
fi
chmod 0600 "$OPERATOR_ENV"
chown root:root "$OPERATOR_ENV"

panel_database_url="$(read_panel_value DATABASE_URL "$PANEL_ENV" "$OPERATOR_ENV")"

# psql does not expand a URI in PGDATABASE. Start on the local maintenance
# database, then reconnect using an env value so credentials never enter
# argv. PostgreSQL is installed and running above even for a remote panel.
panel_psql() {
    PHPANEL_DATABASE_URL="$panel_database_url" \
        sudo --preserve-env=PHPANEL_DATABASE_URL -u postgres \
        psql -X -qAt -v ON_ERROR_STOP=1 postgres <<SQL
\\getenv panel_database_url PHPANEL_DATABASE_URL
\\connect :panel_database_url
$1
SQL
}

echo "==> systemd unit"
mkdir -p "$SYSTEMD_DIR"
cat >"$SYSTEMD_DIR/phpanel.service" <<EOF
[Unit]
Description=PHPanel core (account + admin API)
Wants=postgresql.service redis-server.service
After=postgresql.service redis-server.service network-online.target

[Service]
Type=simple
User=$SERVICE_USER
Group=$SERVICE_USER
WorkingDirectory=$INSTALL_DIR
EnvironmentFile=$PANEL_ENV
EnvironmentFile=-$OPERATOR_ENV
ExecStart=$INSTALL_DIR/bin/phpanel
Restart=on-failure
RestartSec=5s
LimitNOFILE=65535

NoNewPrivileges=yes
ProtectSystem=full
ProtectHome=yes
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
EOF

echo "==> panel database backup timer"
# Daily phpanelctl backup-panel-db into a restic repository. The env file
# is written once and then belongs to the operator: a rerun never replaces
# the passphrase older snapshots need, or a repository moved off-host.
PANEL_BACKUP_ENV="$ETC_DIR/panel-backup.env"
if [[ ! -f "$PANEL_BACKUP_ENV" ]]; then
    restic_password="$(openssl rand -hex 32)"
    umask 077
    cat >"$PANEL_BACKUP_ENV" <<EOF
# Read by phpanel-panel-db-backup.service; see the Panel Database Backup
# page of the operator book. The default repository lives on this host and
# does not survive its loss: point RESTIC_REPOSITORY at off-host storage
# (s3:, sftp:, rest:) and keep RESTIC_PASSWORD out of band.
RESTIC_REPOSITORY=/var/lib/phpanel/panel-db-backups
RESTIC_PASSWORD=$restic_password
PANEL_BACKUP_KEEP_DAILY=14
EOF
    umask 022
fi
chmod 0600 "$PANEL_BACKUP_ENV"

# systemd reads the env files as root before dropping to the service
# user, and StateDirectory= creates the default repository and the dump
# stage dir owned by that user.
cat >"$SYSTEMD_DIR/phpanel-panel-db-backup.service" <<EOF
[Unit]
Description=PHPanel panel database backup
Wants=postgresql.service
After=postgresql.service network-online.target

[Service]
Type=oneshot
User=$SERVICE_USER
Group=$SERVICE_USER
EnvironmentFile=$PANEL_ENV
EnvironmentFile=-$OPERATOR_ENV
EnvironmentFile=$PANEL_BACKUP_ENV
StateDirectory=phpanel/panel-db-backups phpanel/panel-backup-stage
StateDirectoryMode=0700
ExecStart=$INSTALL_DIR/bin/phpanelctl backup-panel-db

NoNewPrivileges=yes
ProtectSystem=full
ProtectHome=yes
PrivateTmp=yes
EOF

cat >"$SYSTEMD_DIR/phpanel-panel-db-backup.timer" <<EOF
[Unit]
Description=Daily PHPanel panel database backup

[Timer]
OnCalendar=daily
RandomizedDelaySec=1h
Persistent=true

[Install]
WantedBy=timers.target
EOF

systemctl daemon-reload
systemctl enable --now phpanel.service
systemctl enable --now phpanel-panel-db-backup.timer

echo "==> firewall"
# Agents dial the gRPC control port, so it is always open. The
# plain-HTTP panel ports are only for direct access before the TLS
# overlay: deploy/panel-https/install.sh closes them once its nginx vhost
# fronts the panel, and a rerun must not reopen them.
ufw_ports=(22 "$GRPC_PORT")
if [[ ! -e "$OVERLAY_VHOST" ]]; then
    ufw_ports+=(7979 7980)
fi
# CSM owns its rules; only the operator changes its port policy.
if [[ "$CSM_FIREWALL" -eq 1 ]]; then
    if [[ -e "$OVERLAY_VHOST" ]]; then
        ufw_ports+=(80 443)
    fi
    echo "CSM owns the firewall; allow tcp ${ufw_ports[*]} in CSM"
    # CSM also filters outbound TCP: without this a remote node never
    # bootstraps, because the panel cannot reach its agent. 9090 is the
    # agent port node installs default to (defaultAgentGRPCPort).
    echo "CSM must also allow outbound tcp 9090 (firewall.tcp_out): the panel dials each node agent there, or at the port in its agent URL"
    if [[ -e "$OVERLAY_VHOST" ]]; then
        echo "TLS backends must stay private; close tcp 7979 7980 5177 8081 8082 8083 in CSM"
    fi
else
    ufw --force enable >/dev/null
    open_ufw_ports ufw "${ufw_ports[@]}"
fi

echo
echo "==> waiting for service"
ready=0
for _ in $(seq 1 30); do
    sleep 2
    if curl -fsS "http://127.0.0.1:7980/api/health" >/dev/null 2>&1; then
        ready=1
        break
    fi
done

echo
if [[ $ready -eq 1 ]]; then
    echo "phpanel up:"
    echo "  account: $PUBLIC_URL  (port 7979)"
    echo "  admin:   $PUBLIC_URL  (port 7980)"
    echo "  grpc:    $GRPC_SERVER_ADDR"

    # Seed ssl.acme.email if the operator supplied one. The node
    # install script writes it into each new agent.yaml, so ACME
    # issues certs from the agent's first boot. Without a seed the
    # first SSL toggle silently sits in "cert provisioning" until the
    # operator sets the email in the admin SPA AND restarts every
    # agent enrolled before that.
    if [[ -n "$ACME_EMAIL" ]]; then
        panel_psql \
            "INSERT INTO system_settings (key, value) VALUES ('ssl.acme.email', '$ACME_EMAIL') ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;" >/dev/null
        echo "  acme:    ssl.acme.email seeded ($ACME_EMAIL); nodes enrolled from now on start with it"
    fi

    # Create the initial owner so the admin SPA has a login. An existing
    # owner is left alone, so a rerun never resets a password the
    # operator rotated in the panel, and no password is generated or
    # printed for it. The password reaches create-owner on stdin.
    echo "==> create owner"
    if ! owner_exists="$(panel_psql "SELECT 1 FROM users WHERE role = 'owner' LIMIT 1;")"; then
        echo "could not determine whether an owner exists; no owner credentials changed" >&2
        exit 1
    fi
    if [[ "$owner_exists" == "1" ]]; then
        OWNER_STATE=existing
    elif [[ -z "$owner_exists" ]]; then
        : "${ADMIN_PASSWORD:=$(openssl rand -base64 18 | tr -dc 'A-Za-z0-9' | cut -c1-20)}"
        if ! owner_result="$(printf '%s\n' "$ADMIN_PASSWORD" | DATABASE_URL="$panel_database_url" "$INSTALL_DIR/bin/phpanelctl" create-owner \
                --username "$ADMIN_USERNAME" --email "$ADMIN_EMAIL" --password-stdin)"; then
            echo "create-owner failed; no new owner credentials saved" >&2
            exit 1
        fi
        printf '%s\n' "$owner_result"
        case "$owner_result" in
            'owner already exists; leaving it unchanged') OWNER_STATE=existing ;;
            "owner \"$ADMIN_USERNAME\" created ($ADMIN_EMAIL)")
                OWNER_STATE=created
                write_secrets "$ADMIN_PASSWORD"
                ;;
            *) echo "unrecognized create-owner result; no new owner credentials saved" >&2; exit 1 ;;
        esac
    else
        echo "unexpected owner lookup result; no owner credentials changed" >&2
        exit 1
    fi
else
    echo "phpanel did not pass /api/health within 60s — check journalctl -u phpanel"
fi

echo
echo "next:"
echo "  1) sudo $SRC/deploy/bare-vm/install-apps.sh $PUBLIC_HOST [<agent-host>]   # stage per-tenant apps"
echo "     pass the agent host as the second arg if mail (dovecot/postfix) lives on a separate VM,"
echo "     otherwise webmail's IMAP/SMTP dials hit this host and fail."
echo "  2) sudo deploy/panel-https/install.sh <base-domain> <admin-email>  # TLS overlay"
# The wrapper loads the panel env; phpanelctl then reads the password
# typed on stdin.
ctl_hint="sudo phpanelctl create-owner --username admin --email you@example.com --password-stdin"
case "${OWNER_STATE:-}" in
    created)
        echo "  3) Log in at $PUBLIC_URL"
        echo "        admin login: $ADMIN_USERNAME / $ADMIN_PASSWORD"
        echo "        (also saved to $SECRETS_FILE — change it in the panel: Settings → Profile)"
        ;;
    existing)
        echo "  3) The owner account already exists; log in at $PUBLIC_URL with it."
        echo "     This run did not change its password. To reset it, run this and type the new one:"
        echo "        $ctl_hint --force"
        ;;
    *)
        echo "  3) Create an owner (run this and type its password), then log in:"
        echo "        $ctl_hint"
        ;;
esac
backup_repo="$(grep -m1 '^RESTIC_REPOSITORY=' "$PANEL_BACKUP_ENV" || true)"
backup_repo="${backup_repo#*=}"
if [[ -z "$backup_repo" ]]; then
    echo "  4) Panel database backups fail until RESTIC_REPOSITORY is set in $PANEL_BACKUP_ENV"
elif [[ "$backup_repo" == /* || "$backup_repo" == local:* ]]; then
    echo "  4) Panel database backups run daily into $backup_repo on this host."
    echo "     Point RESTIC_REPOSITORY in $PANEL_BACKUP_ENV at off-host storage and keep"
    echo "     RESTIC_PASSWORD out of band, or losing this host loses its backups too."
fi
