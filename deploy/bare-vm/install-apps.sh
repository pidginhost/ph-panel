#!/usr/bin/env bash
# Stages the four per-tenant phpanel apps (file/db/dns/webmail) on
# the same host the panel runs on. Run AFTER deploy/bare-vm/install.sh
# completes — the panel must be up because:
#
#   1. /etc/phpanel/env holds the JWT_SECRET the apps validate
#      bootstrap tokens against (copied to /etc/phpanel/apps.env) and
#      the CORE_SERVICE_TOKEN webmail uses for internal filter RPCs
#      (both must match the panel),
#   2. CORE_API_URL points at the panel's account API on
#      127.0.0.1:7979,
#   3. APP_URLS in the panel env is rewritten to the public hostnames
#      this script exposes — the panel's /api/account/apps/.../session
#      hands those URLs back to the SPA on app launch.
#
# Required bundle layout (sibling to this script):
#
#   ./apps/file-manager/file-manager  + ./apps/file-manager/dist/
#   ./apps/db-manager/db-manager      + ./apps/db-manager/dist/
#   ./apps/dns-manager/dns-manager    + ./apps/dns-manager/dist/
#   ./apps/webmail/webmail            + ./apps/webmail/dist/
#
# Usage:
#   sudo ./install-apps.sh <public-host> [<mail-agent-host>]
# Example:
#   sudo ./install-apps.sh panel.example.com
#   sudo ./install-apps.sh 203.0.113.42

# Both installers ship together. Keep their environment reader here so
# install.sh can also embed it in the installed CLI wrapper. Unlike shell
# sourcing, EnvironmentFile treats expansion and command syntax as data.
read_panel_env() {
    for env_file in "$@"; do
        [ -e "$env_file" ] || continue
        awk '
            function invalid() {
                printf "%s:%d: expected a single-line environment assignment\n", FILENAME, FNR > "/dev/stderr"
                exit 1
            }
            {
                line = $0
                sub(/^[ \t\r]+/, "", line)
                if (line == "" || line ~ /^[#;]/) next
                if (line !~ /^[A-Za-z_][A-Za-z0-9_]*[ \t]*=/) invalid()
                key = line
                sub(/[ \t]*=.*/, "", key)
                sub(/^[^=]*=[ \t\r]*/, "", line)
                value = ""
                quote = substr(line, 1, 1)
                quoted = (quote == "\"" || quote == sprintf("%c", 39))
                pending = ""
                closed = !quoted
                for (i = quoted ? 2 : 1; i <= length(line); i++) {
                    c = substr(line, i, 1)
                    if (quoted && c == quote) {
                        if (substr(line, i + 1) !~ /^[ \t\r]*$/) invalid()
                        closed = 1
                        break
                    }
                    if (c == "\\" && (!quoted || quote == "\"")) {
                        if (++i > length(line)) invalid()
                        c = substr(line, i, 1)
                        if (quoted && c !~ /^[\\"$`]$/) c = "\\" c
                    } else if (!quoted && c ~ /^[ \t\r]$/) {
                        pending = pending c
                        continue
                    }
                    value = value pending c
                    pending = ""
                }
                if (!closed) invalid()
                print key "=" value
            }
        ' "$env_file" || return 1
    done
}

read_panel_value() {
    local key="$1" entries
    shift
    entries="$(read_panel_env "$@")" || return 1
    printf '%s\n' "$entries" | awk -v key="$key" '
        index($0, key "=") == 1 { value = substr($0, length(key) + 2) }
        END { printf "%s", value }
    '
}

# Preserve literal values when copying shared settings into systemd env
# files. Most generated values need no quoting, unlike backslashes or a
# value whose first character would start systemd quoting.
encode_panel_value() {
    local value="$1"
    case "$value" in
        \'*|\"*|*\\*|[[:space:]]*|*[[:space:]])
            value="${value//\\/\\\\}"
            value="${value//\"/\\\"}"
            printf '"%s"' "$value"
            ;;
        *) printf '%s' "$value" ;;
    esac
}

# Verbose status expands application profiles to their actual ports. Only
# the inbound destination matters, not numbers in profile or interface names.
ufw_has_rule() {
    awk -v port="$1" '
        match($0, /[ \t]+(ALLOW|DENY|REJECT|LIMIT)([ \t]|$)/) {
            if (substr($0, RSTART + RLENGTH) ~ /^[ \t]*(OUT|FWD)([ \t]|$)/) next
            dest = substr($0, 1, RSTART - 1)
            sub(/[ \t]+(\(|on[ \t]).*/, "", dest)
            n = split(dest, words, /[ \t]+/)
            for (i = 1; i <= n; i++) {
                if (words[i] == "OpenSSH" && port == 22) found = 1
                if (words[i] ~ /\/udp$/) continue
                sub(/\/tcp$/, "", words[i])
                m = split(words[i], ports, ",")
                for (j = 1; j <= m; j++) {
                    if (ports[j] == port) found = 1
                    if (ports[j] ~ /^[0-9]+:[0-9]+$/) {
                        split(ports[j], range, ":")
                        if (range[1] + 0 <= port + 0 && port + 0 <= range[2] + 0) found = 1
                    }
                }
            }
        }
        END { exit !found }
    '
}

# open_ufw_ports opens each TCP port that has no rule yet. Installers run again
# on every upgrade, and a port the operator scoped or closed must stay that way.
open_ufw_ports() {
    local ufw="$1" status port
    shift
    if ! status="$(LC_ALL=C "$ufw" status verbose)" || ! grep -qx 'Status: active' <<<"$status"; then
        echo "cannot verify active ufw rules; refusing to open ports" >&2
        return 1
    fi
    for port in "$@"; do
        if ufw_has_rule "$port" <<<"$status"; then
            continue
        fi
        "$ufw" allow "${port}/tcp" >/dev/null
    done
}

if [[ "${BASH_SOURCE[0]}" != "$0" ]]; then
    return 0
fi

set -euo pipefail

ROOT_PREFIX="${PHPANEL_INSTALL_ROOT:-}"
ROOT_PREFIX="${ROOT_PREFIX%/}"
if [[ -z "$ROOT_PREFIX" && $EUID -ne 0 ]]; then echo "must run as root" >&2; exit 1; fi

prefix_path() {
    printf '%s%s' "$ROOT_PREFIX" "$1"
}

read_env_value() {
    local file="$1"
    local key="$2"
    local line=""
    if [[ -f "$file" ]]; then
        line="$(grep -m1 "^${key}=" "$file" || true)"
    fi
    printf '%s' "${line#*=}"
}

set_env_value() (
    local file="$1"
    local key="$2"
    local value="$3"
    local tmp
    tmp="$(mktemp)"
    trap 'rm -f "$tmp"' EXIT
    PHPANEL_ENV_VALUE="$value" awk -v key="$key" '
        BEGIN { updated = 0; value = ENVIRON["PHPANEL_ENV_VALUE"] }
        $0 ~ "^" key "=" {
            if (!updated) {
                print key "=" value
                updated = 1
            }
            next
        }
        { print }
        END {
            if (!updated) {
                print key "=" value
            }
        }
    ' "$file" > "$tmp"
    cat "$tmp" > "$file"
)

chown_path() {
    if [[ -n "$ROOT_PREFIX" && $EUID -ne 0 ]]; then
        return 0
    fi
    chown "$@"
}
HOST="${1:-}"
if [[ -z "$HOST" ]]; then
    echo "usage: $0 <public-host> [<mail-agent-host>]" >&2
    echo "       <public-host>  panel host or IP (no scheme/port) — used for PANEL_URL" >&2
    echo "       <mail-agent-host>" >&2
    echo "                      agent host or IP that runs dovecot/postfix and DAV; defaults to <public-host>" >&2
    echo "                      Override this when the panel and mail stack live on different VMs," >&2
    echo "                      otherwise webmail's IMAP/SMTP and DAV dials hit the panel and fail." >&2
    exit 2
fi
MAIL_HOST="${2:-$HOST}"
if [[ "$MAIL_HOST" == \[*\] ]]; then
    MAIL_HOST="${MAIL_HOST#\[}"
    MAIL_HOST="${MAIL_HOST%\]}"
fi

# TLS verification for webmail's outbound IMAP/SMTP and agent DAV dials.
# Fail-closed by default: a production install verifies server certificates so
# mailbox credentials never travel over an unverified connection. Two escape
# hatches, in order of preference:
#   PHPANEL_MAIL_CA_FILE=/path/ca.pem  trust an internal CA (verification stays
#                                      on). Requires the mail/agent cert to carry
#                                      the host FQDN (and IP, if dialed by IP) as
#                                      a SAN.
#   PHPANEL_DEV_INSECURE_TLS=true      skip verification entirely. Dev/bootstrap
#                                      ONLY; never for production.
#   PHPANEL_MAIL_FQDN=host.example.com
#                                      the FQDN the mail/agent host cert carries
#                                      as a DNS SAN. Set this when
#                                      <mail-agent-host> is an IP: webmail then
#                                      dials the IP but verifies the cert against
#                                      the FQDN SAN, so verification stays on
#                                      with the stock managed cert — no CA file,
#                                      no insecure flag. That cert currently
#                                      carries DNS SANs, not an IP SAN.
PHPANEL_DEV_INSECURE_TLS="${PHPANEL_DEV_INSECURE_TLS:-false}"
PHPANEL_MAIL_CA_FILE="${PHPANEL_MAIL_CA_FILE:-}"
PHPANEL_MAIL_FQDN="${PHPANEL_MAIL_FQDN:-}"

if [[ -n "$PHPANEL_MAIL_FQDN" ]]; then
    if [[ ${#PHPANEL_MAIL_FQDN} -gt 254 || ! "$PHPANEL_MAIL_FQDN" =~ ^([[:alnum:]]([[:alnum:]-]{0,61}[[:alnum:]])?\.)+[[:alnum:]]([[:alnum:]-]{0,61}[[:alnum:]])?\.?$ ]]; then
        echo "PHPANEL_MAIL_FQDN must be a DNS hostname" >&2
        exit 2
    fi
    PHPANEL_MAIL_FQDN="${PHPANEL_MAIL_FQDN%.}"
fi

# is_ip_literal returns 0 when its argument is an IPv4/IPv6 literal (as
# opposed to a hostname). Used to decide whether the TLS ServerName
# override is needed: a hostname dial already verifies against the cert
# SAN, an IP dial does not.
is_ip_literal() {
    case "$1" in
        *[!0-9.]*)
            # Contains a non-IPv4 char; treat bracketed/colon forms as IPv6.
            case "$1" in *:*) return 0 ;; *) return 1 ;; esac
            ;;
        *.*) return 0 ;;
        *) return 1 ;;
    esac
}

url_host() {
    if [[ "$1" == *:* ]]; then
        printf '[%s]' "$1"
        return
    fi
    printf '%s' "$1"
}

# Resolve the mail/DAV TLS ServerName override. Only meaningful when the
# host is dialed by IP and the operator supplied the cert FQDN; a
# hostname dial leaves it empty (verification already matches the SAN).
MAIL_TLS_SERVER_NAME=""
if [[ -n "$PHPANEL_MAIL_FQDN" ]] && is_ip_literal "$MAIL_HOST"; then
    MAIL_TLS_SERVER_NAME="$PHPANEL_MAIL_FQDN"
fi
MAIL_URL_HOST="$(url_host "$MAIL_HOST")"

# Same path semantics as install.sh: SRC = bundle root, where
# apps/ lives as a sibling of deploy/.
SRC="${PHPANEL_BUNDLE_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}"
APPS_SRC="$SRC/apps"
INSTALL_BASE="$(prefix_path /opt/phpanel/apps)"
PHPANEL_ENV="$(prefix_path /etc/phpanel/env)"
OPERATOR_ENV="$(prefix_path /etc/phpanel/operator.env)"
SYSTEMD_DIR="$(prefix_path /etc/systemd/system)"
WM_ENV="$(prefix_path /etc/phpanel/webmail.env)"
WM_ENV_TMP=""
APPS_ENV="$(prefix_path /etc/phpanel/apps.env)"
APPS_ENV_TMP=""
cleanup_env_tmp() {
    if [[ -n "$WM_ENV_TMP" ]]; then
        rm -f "$WM_ENV_TMP"
    fi
    if [[ -n "$APPS_ENV_TMP" ]]; then
        rm -f "$APPS_ENV_TMP"
    fi
}
trap cleanup_env_tmp EXIT
WM_DATA_DEFAULT="$(prefix_path /var/lib/phpanel/webmail-data)"
SERVICE_USER="${PHPANEL_SERVICE_USER:-phpanel}"
SERVICE_GROUP="${PHPANEL_SERVICE_GROUP:-$SERVICE_USER}"
SYSTEMCTL_BIN="${PHPANEL_SYSTEMCTL_BIN:-systemctl}"
UFW_BIN="${PHPANEL_UFW_BIN:-ufw}"
# Enabled by deploy/panel-https/install.sh. While it exists the overlay
# owns the app ports (closed) and APP_URLS (its https subdomains).
OVERLAY_VHOST="$(prefix_path /etc/nginx/sites-enabled/phpanel)"

if [[ ! -d "$APPS_SRC" ]]; then
    echo "$APPS_SRC missing — re-extract the deploy bundle" >&2
    exit 3
fi
if [[ ! -f "$PHPANEL_ENV" ]]; then
    echo "$PHPANEL_ENV missing — install panel first (deploy/bare-vm/install.sh)" >&2
    exit 4
fi

# A skipped installed app would keep its old key, possibly in a public
# unit. Check before publishing the shared key or changing any service.
for app in file-manager db-manager dns-manager webmail; do
    if [[ -f "$SYSTEMD_DIR/phpanel-${app}.service" &&
          ( ! -x "$APPS_SRC/$app/$app" || ! -d "$APPS_SRC/$app/dist" ) ]]; then
        echo "$app missing binary or dist/ in $APPS_SRC/$app; restore the bundle before upgrading installed apps" >&2
        exit 3
    fi
done

JWT_SECRET="$(read_panel_value JWT_SECRET "$PHPANEL_ENV" "$OPERATOR_ENV")"
if [[ -z "$JWT_SECRET" ]]; then
    echo "JWT_SECRET missing in $PHPANEL_ENV" >&2
    exit 5
fi

CORE_SERVICE_TOKEN="$(read_panel_value CORE_SERVICE_TOKEN "$PHPANEL_ENV" "$OPERATOR_ENV")"
if [[ -z "$CORE_SERVICE_TOKEN" ]]; then
    operator_entries="$(read_panel_env "$OPERATOR_ENV")"
    if grep -q '^CORE_SERVICE_TOKEN=' <<<"$operator_entries"; then
        echo "CORE_SERVICE_TOKEN must not be empty in $OPERATOR_ENV" >&2
        exit 5
    fi
    CORE_SERVICE_TOKEN="$(openssl rand -hex 32)"
    set_env_value "$PHPANEL_ENV" CORE_SERVICE_TOKEN "$CORE_SERVICE_TOKEN"
fi

PANEL_DB_URL="$(read_panel_value DATABASE_URL "$PHPANEL_ENV" "$OPERATOR_ENV")"
if [[ -z "$PANEL_DB_URL" ]]; then
    echo "DATABASE_URL missing in $PHPANEL_ENV" >&2
    exit 6
fi

PANEL_ENCRYPTION_KEY="$(read_panel_value ENCRYPTION_KEY "$PHPANEL_ENV" "$OPERATOR_ENV")"
if [[ -z "$PANEL_ENCRYPTION_KEY" ]]; then
    echo "ENCRYPTION_KEY missing in $PHPANEL_ENV" >&2
    exit 7
fi
if ! [[ "$PANEL_ENCRYPTION_KEY" =~ ^[[:xdigit:]]{64}$ ]]; then
    echo "ENCRYPTION_KEY in $PHPANEL_ENV must be 64 hex characters" >&2
    exit 8
fi
PANEL_ENCRYPTION_KEY_PREVIOUS="$(read_panel_value ENCRYPTION_KEY_PREVIOUS "$PHPANEL_ENV" "$OPERATOR_ENV")"
if [[ -n "$PANEL_ENCRYPTION_KEY_PREVIOUS" && ! "$PANEL_ENCRYPTION_KEY_PREVIOUS" =~ ^[[:xdigit:]]{64}$ ]]; then
    echo "ENCRYPTION_KEY_PREVIOUS must be empty or 64 hex characters" >&2
    exit 8
fi

# Apps share one Go server pattern (appsdk.NewRouter). Webmail also
# accepts IMAP/SMTP and agent-DAV env knobs because its launch path
# skips the JWT-bootstrap dance and authenticates straight against
# the mail stack (the SPA renders a login screen when no token
# arrives).
declare -A PORT=(
    [file-manager]=8081
    [db-manager]=8082
    [dns-manager]=8083
    [webmail]=5177
)

# The full-proxy apps verify panel launch tokens with the panel's
# JWT_SECRET. It goes in a 0640 env file, never in the unit files: those
# are world-readable and `systemctl show` prints inline Environment=
# values. Rewritten on every run so it tracks the panel's key. mktemp
# creates the file 0600 and printf is a builtin, so the key is never
# world-readable or in a process argv.
APPS_ENV_TMP="$(mktemp "${APPS_ENV}.XXXXXX")"
printf 'JWT_SECRET=%s\n' "$(encode_panel_value "$JWT_SECRET")" >"$APPS_ENV_TMP"
chown_path root:"$SERVICE_GROUP" "$APPS_ENV_TMP"
chmod 0640 "$APPS_ENV_TMP"
mv "$APPS_ENV_TMP" "$APPS_ENV"
APPS_ENV_TMP=""

# The parent was service-owned on older installations. A standalone app
# upgrade must also protect the directory entry for apps itself.
mkdir -p "$INSTALL_BASE"
chown_path "root:$SERVICE_GROUP" "${INSTALL_BASE%/*}" "$INSTALL_BASE"
chmod 0755 "${INSTALL_BASE%/*}" "$INSTALL_BASE"

for app in file-manager db-manager dns-manager webmail; do
    if [[ ! -x "$APPS_SRC/$app/$app" || ! -d "$APPS_SRC/$app/dist" ]]; then
        echo "$app missing binary or dist/ in $APPS_SRC/$app — skip" >&2
        continue
    fi
    echo "==> stage $app"
    install -d -m 0755 "$INSTALL_BASE/$app"
    # Stop the app before overwriting its binary. On a re-run the target
    # is the running service's text, so `install` over it fails with
    # "Text file busy" (ETXTBSY). The unit is (re)started later below.
    # `|| true` covers the first install where the unit does not exist.
    "$SYSTEMCTL_BIN" stop "phpanel-${app}.service" 2>/dev/null || true
    install -m 0755 "$APPS_SRC/$app/$app" "$INSTALL_BASE/$app/$app"
    rm -rf "$INSTALL_BASE/$app/dist"
    cp -r "$APPS_SRC/$app/dist" "$INSTALL_BASE/$app/dist"
    # The service user runs the app but must not be able to replace it.
    chown_path -R "root:$SERVICE_GROUP" "$INSTALL_BASE/$app"
    chmod -R u+rwX,go+rX,go-w "$INSTALL_BASE/$app"

    # Webmail Phase 1 reads SPA assets from $WEBMAIL_DATA_DIR/spa via
    # spaFallback. Keep dist/ as the canonical install location and
    # symlink it under the data dir so the server finds the bundle
    # without a second copy.
    if [[ "$app" == "webmail" ]]; then
        # Publish all settings together: an interrupted key generation
        # must not strand a partial pair that a rerun refuses to replace.
        WM_ENV_DEST="$WM_ENV"
        WM_ENV_TMP="$(mktemp "${WM_ENV}.XXXXXX")"
        if [[ -f "$WM_ENV" ]]; then
            cat "$WM_ENV" >"$WM_ENV_TMP"
        fi
        WM_ENV="$WM_ENV_TMP"
        WM_DATA="$(read_env_value "$WM_ENV" WEBMAIL_DATA_DIR)"
        WM_DATA="${WM_DATA:-$WM_DATA_DEFAULT}"
        if [[ -z "$WM_DATA" || "$WM_DATA" == "/" ]]; then
            echo "WEBMAIL_DATA_DIR in $WM_ENV must not be empty or /" >&2
            exit 9
        fi
        WM_PANEL_ORIGIN="$(read_env_value "$WM_ENV" PANEL_ORIGIN)"
        WM_PANEL_ORIGIN="${WM_PANEL_ORIGIN:-http://${HOST}:7980}"
        WM_AGENT_DAV_URL="$(read_env_value "$WM_ENV" WEBMAIL_AGENT_DAV_URL)"
        WM_AGENT_DAV_TLS_SERVER_NAME="$(read_env_value "$WM_ENV" WEBMAIL_AGENT_DAV_TLS_SERVER_NAME)"
        WM_AGENT_DAV_DEFAULT_URL="https://${MAIL_URL_HOST}:8843"
        WM_AGENT_DAV_LEGACY_URL="https://${MAIL_HOST}:8843"
        if [[ -z "$WM_AGENT_DAV_URL" || "$WM_AGENT_DAV_URL" == "$WM_AGENT_DAV_DEFAULT_URL" || "$WM_AGENT_DAV_URL" == "$WM_AGENT_DAV_LEGACY_URL" ]]; then
            WM_AGENT_DAV_URL="$WM_AGENT_DAV_DEFAULT_URL"
            WM_AGENT_DAV_TLS_SERVER_NAME="$MAIL_TLS_SERVER_NAME"
        fi
        # This is installer-managed so rerunning a secure-by-default release
        # converges hosts that still carry the old insecure bootstrap default.
        WM_AGENT_DAV_INSECURE_TLS="$PHPANEL_DEV_INSECURE_TLS"

        install -d -m 0750 "$WM_DATA"
        chown_path "$SERVICE_USER:$SERVICE_GROUP" "$WM_DATA"
        rm -rf "$WM_DATA/spa"
        ln -s "$INSTALL_BASE/$app/dist" "$WM_DATA/spa"

        set_env_value "$WM_ENV" DATABASE_URL "$(encode_panel_value "$PANEL_DB_URL")"
        set_env_value "$WM_ENV" ENCRYPTION_KEY "$(encode_panel_value "$PANEL_ENCRYPTION_KEY")"
        set_env_value "$WM_ENV" ENCRYPTION_KEY_PREVIOUS "$PANEL_ENCRYPTION_KEY_PREVIOUS"
        set_env_value "$WM_ENV" CORE_SERVICE_TOKEN "$(encode_panel_value "$CORE_SERVICE_TOKEN")"
        set_env_value "$WM_ENV" WEBMAIL_DATA_DIR "$WM_DATA"
        set_env_value "$WM_ENV" PANEL_ORIGIN "$WM_PANEL_ORIGIN"
        if ! grep -qE '^[[:space:]]*TRUSTED_PROXY_CIDRS[[:space:]]*=' "$WM_ENV"; then
            set_env_value "$WM_ENV" TRUSTED_PROXY_CIDRS "127.0.0.1/32"
        fi
        set_env_value "$WM_ENV" WEBMAIL_AGENT_DAV_URL "$WM_AGENT_DAV_URL"
        set_env_value "$WM_ENV" WEBMAIL_AGENT_DAV_INSECURE_TLS "$WM_AGENT_DAV_INSECURE_TLS"
        set_env_value "$WM_ENV" WEBMAIL_AGENT_DAV_ROOT_CA_FILE "$PHPANEL_MAIL_CA_FILE"
        set_env_value "$WM_ENV" WEBMAIL_AGENT_DAV_TLS_SERVER_NAME "$WM_AGENT_DAV_TLS_SERVER_NAME"

        # Web Push needs a VAPID key pair. Generate one only when neither
        # half is set: browsers subscribe to the public key, so a new pair
        # breaks every existing subscription, and a half-set pair is the
        # operator's to finish. The subject is the contact push services
        # use for abuse reports; set VAPID_SUBJECT to a monitored address.
        if [[ -z "$(read_env_value "$WM_ENV" VAPID_PRIVATE_KEY)" && -z "$(read_env_value "$WM_ENV" VAPID_PUBLIC_KEY)" ]]; then
            echo "==> generate webmail VAPID keys"
            vapid_env="$("$APPS_SRC/$app/$app" gen-vapid-keys)"
            for key in VAPID_PRIVATE_KEY VAPID_PUBLIC_KEY VAPID_KEY_ID; do
                line="$(grep -m1 "^${key}=" <<<"$vapid_env" || true)"
                if [[ -z "${line#*=}" ]]; then
                    echo "webmail gen-vapid-keys printed no $key" >&2
                    exit 10
                fi
                set_env_value "$WM_ENV" "$key" "${line#*=}"
            done
        fi
        if [[ -z "$(read_env_value "$WM_ENV" VAPID_SUBJECT)" ]]; then
            set_env_value "$WM_ENV" VAPID_SUBJECT "mailto:${PHPANEL_ADMIN_EMAIL:-postmaster@${HOST}}"
        fi

        chown_path root:"$SERVICE_GROUP" "$WM_ENV"
        chmod 0640 "$WM_ENV"
        mv "$WM_ENV" "$WM_ENV_DEST"
        WM_ENV_TMP=""
        WM_ENV="$WM_ENV_DEST"
    fi

    extra=""
    if [[ "$app" == "webmail" ]]; then
        # Webmail talks IMAP/SMTP and agent DAV at the same host by
        # default; in a split deployment the operator overrides these via
        # /etc/systemd/system/phpanel-webmail.service.d/override.conf
        # rather than re-running this script.
        #
        # TLS verification for the IMAP/SMTP dials is fail-closed:
        # INSECURE_TLS defaults false so a production dial verifies the
        # certificate carrying the mailbox password. dovecot/postfix on a
        # fresh phpanel-agent host present a self-signed snakeoil cert; a
        # strict-verify dial to such a host fails until either
        # PHPANEL_MAIL_CA_FILE points at the internal CA that signed a cert
        # bearing the host FQDN (and IP, if dialed by IP) as a SAN, or the
        # operator explicitly sets PHPANEL_DEV_INSECURE_TLS=true for a
        # dev/bootstrap host. MAIL_ROOT_CA_FILE below carries the CA path.
        # Each Environment= line must be a real newline. Bash's
        # $'...' ANSI-C quoting only applies to the literal segments
        # it wraps; concatenating with regular single-quoted strings
        # (which keep `\n` literal) bricks systemd parsing — the
        # whole tail ends up as one IMAP_HOST value, and the
        # webmail TCP dial then resolves "192.0.2.10\nEnv...:993".
        # Build via printf so every separator is a real LF.
        extra=$(printf '\nEnvironment="IMAP_HOST=%s"\nEnvironment="IMAP_PORT=993"\nEnvironment="SMTP_HOST=%s"\nEnvironment="SMTP_PORT=587"\nEnvironment="INSECURE_TLS=%s"\nEnvironment="MAIL_ROOT_CA_FILE=%s"\nEnvironment="MAIL_TLS_SERVER_NAME=%s"' "$MAIL_HOST" "$MAIL_HOST" "$PHPANEL_DEV_INSECURE_TLS" "$PHPANEL_MAIL_CA_FILE" "$MAIL_TLS_SERVER_NAME")
    fi

    # Webmail authenticates against the mail stack, not with panel
    # launch tokens, so it gets no JWT_SECRET.
    env_file_line="EnvironmentFile=$APPS_ENV"
    if [[ "$app" == "webmail" ]]; then
        env_file_line="EnvironmentFile=$WM_ENV"
    fi

    install -d -m 0755 "$SYSTEMD_DIR"
    cat >"$SYSTEMD_DIR/phpanel-${app}.service" <<EOF
[Unit]
Description=PHPanel app: ${app}
After=network-online.target phpanel.service
Wants=network-online.target

[Service]
Type=simple
User=$SERVICE_USER
Group=$SERVICE_GROUP
WorkingDirectory=$INSTALL_BASE/${app}
${env_file_line}
Environment="PORT=${PORT[$app]}"
Environment="STATIC_DIR=$INSTALL_BASE/${app}/dist"
Environment="CORE_API_URL=http://127.0.0.1:7979"
Environment="PANEL_URL=http://${HOST}:7979"${extra}
ExecStart=$INSTALL_BASE/${app}/${app}
Restart=on-failure
RestartSec=5s

NoNewPrivileges=yes
ProtectSystem=full
ProtectHome=yes
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
EOF
    chmod 0644 "$SYSTEMD_DIR/phpanel-${app}.service"
done

"$SYSTEMCTL_BIN" daemon-reload
for app in file-manager db-manager dns-manager webmail; do
    if [[ -f "$SYSTEMD_DIR/phpanel-${app}.service" ]]; then
        "$SYSTEMCTL_BIN" enable --now "phpanel-${app}.service"
    fi
done

# Rewrite APP_URLS in the panel env so /api/account/apps/.../session
# returns the public URLs, then bounce phpanel.service so it picks
# up the change. Idempotent: re-running with the same HOST is a
# no-op except for the restart. Behind the TLS overlay both the ports
# and APP_URLS stay as the overlay left them: plain-HTTP app URLs would
# point the https SPAs at ports it closed.
if [[ ! -e "$OVERLAY_VHOST" ]]; then
    # CSM hosts either lack ufw or leave it inactive. Its saved rules
    # belong to the operator even while another firewall is active.
    if [[ -x "$(prefix_path /opt/csm/csm)" ]]; then
        :
    elif ! command -v "$UFW_BIN" >/dev/null; then
        echo "ufw is not installed; open tcp 8081 8082 8083 5177 in your firewall if it closes them"
    elif ! ufw_status="$(LC_ALL=C "$UFW_BIN" status)"; then
        echo "cannot read ufw status; refusing to open ports" >&2
        exit 1
    elif [[ "$ufw_status" == 'Status: inactive' ]]; then
        echo "ufw is not active; open tcp 8081 8082 8083 5177 in your firewall if it closes them"
    elif grep -qx 'Status: active' <<<"$ufw_status"; then
        open_ufw_ports "$UFW_BIN" 8081 8082 8083 5177
    else
        echo "cannot determine ufw status; refusing to open ports" >&2
        exit 1
    fi
    URLS="file-manager=http://${HOST}:8081,db-manager=http://${HOST}:8082,dns-manager=http://${HOST}:8083,webmail=http://${HOST}:5177"
    set_env_value "$PHPANEL_ENV" APP_URLS "$URLS"
fi
"$SYSTEMCTL_BIN" restart phpanel.service

echo
echo "apps up:"
for app in file-manager db-manager dns-manager webmail; do
    p="${PORT[$app]}"
    state="$("$SYSTEMCTL_BIN" is-active phpanel-${app}.service 2>&1 || true)"
    printf "  %-13s :%s  %s\n" "$app" "$p" "$state"
done
