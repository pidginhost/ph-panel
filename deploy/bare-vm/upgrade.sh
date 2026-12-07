#!/usr/bin/env bash
# Moves this host to a newer CI-built PH Panel bundle from the GitLab package
# registry, keeps a backup, and rolls back when the new build fails its
# health gate.
#
# Usage:
#   upgrade.sh check   [--ref main|vX.Y.Z]   exit 0 same build, 10 different build
#   upgrade.sh upgrade [--ref main|vX.Y.Z]
#   upgrade.sh rollback                        restore the newest backup
#
# /etc/phpanel/upgrade.conf (KEY=VALUE, never sourced):
#   ROLE=panel|node
#   REGISTRY_URL=https://<gitlab>/api/v4/projects/<id>/packages/generic/phpanel
#   TOKEN_FILE=/etc/phpanel/deploy-token     project deploy token, read_package_registry
#   INSTALL_PUBLIC_URL, APPS_HOST, MAIL_HOST  panel role: install.sh and
#                                             install-apps.sh arguments
#
# panel: stop the units, dump the database, snapshot /opt/phpanel and
#   /etc/phpanel, rerun the bundle's installers (core starts first and
#   migrates), then gate on /api/health, every unit and the schema version.
#   A failure restores the dump and both snapshots: an older core will not
#   start on a schema it does not know, so binaries alone are not a rollback.
# node: self-test the new agent, swap the agent binaries, restart, then gate
#   on the unit, its restart count and the metrics endpoint. Restarting the
#   agent can also reconcile its managed services and packages; those
#   changes are outside this binary rollback.
#
# Exit codes: 0 done or up to date, 10 different build available (check),
# 1 error before any change, 2 upgrade failed and the previous build was
# restored, 3 restore failed (operator needed), 75 another run holds the lock.
set -euo pipefail
umask 077

ROOT_PREFIX="${PHPANEL_INSTALL_ROOT:-}"
ROOT_PREFIX="${ROOT_PREFIX%/}"
prefix_path() {
    printf '%s%s' "$ROOT_PREFIX" "$1"
}
if [[ -z "$ROOT_PREFIX" && $EUID -ne 0 ]]; then echo "must run as root" >&2; exit 1; fi

CONF="$(prefix_path /etc/phpanel/upgrade.conf)"
STATE="$(prefix_path /var/lib/phpanel-upgrade)"
PANEL_ENV="$(prefix_path /etc/phpanel/env)"
AGENT_BIN_DIR="$(prefix_path /var/lib/phpanel/bin)"
APP_UNITS=(phpanel-webmail phpanel-file-manager phpanel-db-manager phpanel-dns-manager)
AGENT_BINS=(phpanel-agent phpanel-agent-tool phpanel-cgexec)
# These are the host files outside /opt/phpanel and /etc/phpanel that the
# bundled installers replace. Drop-ins remain operator-owned.
HOST_FILES=(usr/local/sbin/phpanelctl etc/systemd/system/phpanel.service
    etc/systemd/system/phpanel-panel-db-backup.service
    etc/systemd/system/phpanel-panel-db-backup.timer)
for unit in "${APP_UNITS[@]}"; do HOST_FILES+=("etc/systemd/system/$unit.service"); done
KEEP=3

die() {
    echo "upgrade: $1" >&2
    exit "${2:-1}"
}

# read_kv FILE KEY prints KEY's value. Files are parsed, never sourced.
read_kv() {
    awk -v k="$2" 'index($0, k "=") == 1 { print substr($0, length(k) + 2); exit }' "$1"
}

load_config() {
    [[ -f "$CONF" ]] || die "missing $CONF"
    ROLE="$(read_kv "$CONF" ROLE)"
    REGISTRY_URL="$(read_kv "$CONF" REGISTRY_URL)"
    TOKEN_FILE="$(read_kv "$CONF" TOKEN_FILE)"
    [[ "$ROLE" == panel || "$ROLE" == node ]] || die "ROLE must be panel or node"
    [[ "$REGISTRY_URL" =~ ^https://[^[:space:]]+$ ]] || die "REGISTRY_URL must be an https URL"
    [[ -n "$TOKEN_FILE" ]] || die "TOKEN_FILE is required"
    if [[ "$ROLE" == panel ]]; then
        INSTALL_PUBLIC_URL="$(read_kv "$CONF" INSTALL_PUBLIC_URL)"
        APPS_HOST="$(read_kv "$CONF" APPS_HOST)"
        MAIL_HOST="$(read_kv "$CONF" MAIL_HOST)"
        [[ -n "$INSTALL_PUBLIC_URL" && -n "$APPS_HOST" && -n "$MAIL_HOST" ]] || \
            die "panel role needs INSTALL_PUBLIC_URL, APPS_HOST and MAIL_HOST"
    fi
}

valid_build_id() {
    [[ "$1" =~ ^[0-9a-f]{12}-([0-9a-f]{12}|none)$ ]]
}

# The token reaches curl in a 0600 header file, never on a command line.
write_headers() {
    local token
    token="$(cat "$(prefix_path "$TOKEN_FILE")")" || die "cannot read the deploy token"
    [[ -n "$token" && "$token" != *$'\r'* && "$token" != *$'\n'* ]] || die "the deploy token must be one nonempty line"
    (umask 077 && printf 'Deploy-Token: %s\n' "$token" >"$WORK/headers")
}

fetch() {
    local status location
    status="$(curl -fsS --connect-timeout 10 --max-time 600 --proto '=https' \
        -H "@$WORK/headers" -D "$WORK/response-headers" --write-out '%{http_code}' \
        -o "$3" "$REGISTRY_URL/$1/$2")" || return 1
    case "$status" in
        200) return 0 ;;
        301|302|303|307|308)
            location="$(awk 'tolower($1) == "location:" {sub(/\r$/, ""); print substr($0, index($0, ":") + 2)}' "$WORK/response-headers")"
            [[ "$location" =~ ^https://[^[:space:]\"\\]+$ ]] || return 1
            # GitLab can redirect downloads to signed object-storage URLs.
            # Never forward the deploy token to that origin or expose the
            # signed URL in argv. The work directory and config are private.
            printf 'url = "%s"\n' "$location" >"$WORK/object.conf" || return 1
            curl -fsS --location --connect-timeout 10 --max-time 600 \
                --proto '=https' --proto-redir '=https' --config "$WORK/object.conf" -o "$3"
            ;;
        *) return 1 ;;
    esac
}

acquire_lock() {
    mkdir -p "$STATE"
    chmod 0700 "$STATE"
    # Keep the inode: unlinking a lock lets another caller lock a different
    # file while this process still owns the old one.
    exec 9>"$STATE/lock"
    flock -n 9 || die "another upgrade is running" 75
}

cleanup() {
    local status=$?
    # The restore must finish even when the ssh session that started the run
    # is gone: ignore further signals and do not stop on a failed write.
    trap - EXIT
    trap '' HUP INT TERM PIPE
    set +e
    if [[ "$PHASE" == stopped ]]; then
        if start_panel; then
            echo "upgrade: build $(current_build) restarted unchanged" >&2
            status=1
        else
            echo "upgrade: cannot restart the previous panel" >&2
            status=3
        fi
    elif [[ "$PHASE" == changed ]]; then
        echo "==> restoring the previous $ROLE from $BACKUP" >&2
        # A signal may arrive after upgrade removed the marker but before
        # it cleared PHASE. Record recovery again before changing the host.
        if { [[ -f "$STATE/inflight" ]] || mark_inflight; } &&
            restore_backup "$BACKUP" && finish_restore; then
            echo "upgrade: failed; previous build restored (backup: $BACKUP)" >&2
            status=2
        else
            echo "upgrade: RESTORE FAILED; the backup is in $BACKUP" >&2
            status=3
        fi
    elif [[ "$PHASE" == restoring ]]; then
        echo "upgrade: RESTORE FAILED; the backup is in $BACKUP" >&2
        status=3
    fi
    rm -rf "$WORK"
    if [[ -n "$PENDING" ]]; then rm -rf "$PENDING"; fi
    exit "$status"
}

# An interrupted upgrade or failed restore leaves this recovery target.
mark_inflight() {
    printf '%s\n' "$BACKUP" >"$STATE/inflight.tmp" || return 1
    mv "$STATE/inflight.tmp" "$STATE/inflight"
}

finish_restore() {
    # Keep the recovery target until the backup is consumed. A retry must
    # still use it if the process stops between these two removals.
    rm -f "$BACKUP/eligible" || return 1
    rm -f "$STATE/inflight"
}

set_current() {
    printf '%s\n' "$1" >"$STATE/current.tmp" || return 1
    mv "$STATE/current.tmp" "$STATE/current"
}

current_build() {
    cat "$STATE/current" 2>/dev/null || echo none
}

# Downloads and verifies the bundle for $REF into $STATE/releases/<id>.
download_release() {
    fetch "$REF" BUILD-INFO "$WORK/BUILD-INFO" || die "cannot read BUILD-INFO for $REF"
    NEW_ID="$(read_kv "$WORK/BUILD-INFO" BUILD_ID)"
    NEW_SCHEMA="$(read_kv "$WORK/BUILD-INFO" SCHEMA_VERSION)"
    valid_build_id "$NEW_ID" || die "registry BUILD-INFO has an invalid BUILD_ID"
    [[ "$NEW_SCHEMA" =~ ^[0-9]+$ ]] || die "registry BUILD-INFO has an invalid SCHEMA_VERSION"
    # main/BUILD-INFO points at an immutable per-build package version
    # (scripts/publish-deploy-bundle.sh), so the tarball cannot change
    # between this read and the download below.
    local version
    version="$(read_kv "$WORK/BUILD-INFO" PACKAGE_VERSION)"
    [[ "$version" =~ ^[A-Za-z0-9][A-Za-z0-9.+_-]*$ ]] || die "registry BUILD-INFO has no valid PACKAGE_VERSION"
    fetch "$version" phpanel-deploy.tar.gz "$WORK/phpanel-deploy.tar.gz" || die "cannot download the bundle"
    fetch "$version" phpanel-deploy.tar.gz.sha256 "$WORK/phpanel-deploy.tar.gz.sha256" || \
        die "cannot download the bundle checksum"
    local digest filename extra
    read -r digest filename extra <"$WORK/phpanel-deploy.tar.gz.sha256" || die "invalid bundle checksum"
    [[ "$digest" =~ ^[0-9a-f]{64}$ && "$filename" == phpanel-deploy.tar.gz && -z "$extra" ]] ||
        die "invalid bundle checksum"
    (cd "$WORK" && printf '%s  phpanel-deploy.tar.gz\n' "$digest" | sha256sum -c - >/dev/null 2>&1) ||
        die "bundle checksum mismatch"
    mkdir "$WORK/x"
    tar -xzf "$WORK/phpanel-deploy.tar.gz" -C "$WORK/x" || die "cannot extract the bundle"
    [[ -f "$WORK/x/phpanel-deploy/BUILD-INFO" ]] || die "the bundle has no BUILD-INFO"
    cmp -s "$WORK/BUILD-INFO" "$WORK/x/phpanel-deploy/BUILD-INFO" ||
        die "the bundle metadata differs from the registry pointer; retry"
    REL="$STATE/releases/$NEW_ID"
    mkdir -p "$STATE/releases"
    rm -rf "$REL"
    mv "$WORK/x/phpanel-deploy" "$REL"
    touch "$REL"
    echo "==> downloaded build $NEW_ID (schema $NEW_SCHEMA)"
}

new_backup() {
    mkdir -p "$STATE/backups"
    PENDING="$(mktemp -d "$STATE/backups/.pending.XXXXXX")"
    BACKUP="$PENDING"
    current_build >"$BACKUP/build-id"
}

complete_backup() {
    local sequence=0
    if [[ -f "$STATE/backup-sequence" ]]; then sequence="$(cat "$STATE/backup-sequence")"; fi
    [[ "$sequence" =~ ^[0-9]+$ ]] || die "invalid backup sequence"
    sequence=$((sequence + 1))
    echo "$sequence" >"$STATE/backup-sequence"
    BACKUP="$STATE/backups/$(printf '%020d' "$sequence")"
    mv "$PENDING" "$BACKUP"
    PENDING=""
    # A complete snapshot must remain selectable after a killed process or
    # a failed automatic restore, as well as after a successful upgrade.
    touch "$BACKUP/eligible"
}

# Backup names record creation order, even for several runs in one second.
prune() {
    local d
    find "$STATE/backups" -mindepth 1 -maxdepth 1 -type d ! -name '.*' | sort -r |
        tail -n +$((KEEP + 1)) | while IFS= read -r d; do rm -rf "$d"; done
    find "$STATE/releases" -mindepth 1 -maxdepth 1 -type d | while IFS= read -r d; do
        if [[ "$d" == "$REL" ]]; then printf '1 '; else printf '0 '; fi
        printf '%s %s\n' "$(date -r "$d" +%s 2>/dev/null || stat -c %Y "$d")" "$d"
    done | sort -rn | awk -v keep="$KEEP" 'NR > keep { sub(/^[01] [0-9]+ /, ""); print }' |
        while IFS= read -r d; do rm -rf "$d"; done
}

# --- panel ---------------------------------------------------------------

load_db() {
    local url operator
    operator="$(prefix_path /etc/phpanel/operator.env)"
    if [[ -f "$operator" ]] && grep -qE '^[[:space:]]*DATABASE_URL[[:space:]]*=' "$operator"; then
        die "operator.env overrides DATABASE_URL; upgrade only dumps and restores the installer's local database"
    fi
    url="$(read_kv "$PANEL_ENV" DATABASE_URL)"
    # The bundled installer provisions this local database. Refuse a custom
    # target rather than backing up a different database through peer auth.
    [[ "$url" =~ ^postgres(ql)?://phpanel:[^@]+@127\.0\.0\.1:5432/phpanel(\?sslmode=disable)?$ ]] ||
        die "upgrade requires the installer's local phpanel database"
    DB_OWNER=phpanel
    DB_NAME=phpanel
}

load_mail_settings() {
    local file pair key
    file="$(prefix_path /etc/phpanel/webmail.env)"
    [[ -f "$file" ]] || return 0
    # Reuse the installer's existing options: rerunning it with empty options
    # would remove the saved trust root and TLS name from a working mail setup.
    for pair in PHPANEL_MAIL_CA_FILE=WEBMAIL_AGENT_DAV_ROOT_CA_FILE \
        PHPANEL_MAIL_FQDN=WEBMAIL_AGENT_DAV_TLS_SERVER_NAME \
        PHPANEL_DEV_INSECURE_TLS=WEBMAIL_AGENT_DAV_INSECURE_TLS; do
        key="${pair%%=*}"
        if [[ ! -v "$key" ]]; then printf -v "$key" '%s' "$(read_kv "$file" "${pair#*=}")"; fi
        export "${key?}"
    done
}

start_panel() {
    systemctl reset-failed phpanel "${APP_UNITS[@]}" || return 1
    systemctl start phpanel || return 1
    systemctl start "${APP_UNITS[@]}"
}

gate_panel() {
    local expected="$1" row unit
    for _ in $(seq 1 45); do
        curl -fsS --connect-timeout 5 --max-time 10 -o /dev/null http://127.0.0.1:7980/api/health && break
        sleep 2
    done
    curl -fsS --connect-timeout 5 --max-time 10 -o /dev/null http://127.0.0.1:7980/api/health ||
        { echo "gate: /api/health is not answering"; return 1; }
    sleep 20
    for unit in phpanel "${APP_UNITS[@]}"; do
        systemctl is-active --quiet "$unit" || { echo "gate: $unit is not active"; return 1; }
    done
    row="$(sudo -u postgres psql -X -tAc 'SELECT version, dirty FROM schema_migrations' "$DB_NAME")" ||
        { echo "gate: cannot read schema_migrations"; return 1; }
    [[ "$row" == "$expected|f" ]] || { echo "gate: schema does not match $expected"; return 1; }
}

snapshot_panel() {
    local path row
    # Root opens the backup; postgres only writes the stream.
    # shellcheck disable=SC2024
    sudo -u postgres pg_dump -Fc "$DB_NAME" >"$BACKUP/panel.dump" || return 1
    row="$(sudo -u postgres psql -X -tAc 'SELECT version, dirty FROM schema_migrations' "$DB_NAME")" || return 1
    [[ "$row" =~ ^[0-9]+\|f$ ]] || return 1
    echo "${row%|f}" >"$BACKUP/schema" || return 1
    tar -czf "$BACKUP/opt.tar.gz" -C "$(prefix_path /opt)" phpanel || return 1
    tar -czf "$BACKUP/etc.tar.gz" -C "$(prefix_path /etc)" phpanel || return 1
    : >"$BACKUP/host-files" || return 1
    for path in "${HOST_FILES[@]}"; do
        if [[ -e "$(prefix_path "/$path")" || -L "$(prefix_path "/$path")" ]]; then
            echo "$path" >>"$BACKUP/host-files" || return 1
        fi
    done
    tar -czf "$BACKUP/host.tar.gz" -C "${ROOT_PREFIX:-/}" -T "$BACKUP/host-files"
}

restore_panel() {
    local b="$1" opt etc path schema failed
    opt="$(prefix_path /opt)"
    etc="$(prefix_path /etc)"
    # Validate all snapshots before moving any live files out of the way.
    for path in opt etc host; do tar -tzf "$b/$path.tar.gz" >/dev/null || return 1; done
    [[ -s "$b/panel.dump" && -s "$b/build-id" ]] || return 1
    schema="$(cat "$b/schema")" || return 1
    [[ "$schema" =~ ^[0-9]+$ ]] || return 1
    systemctl stop "${APP_UNITS[@]}" phpanel || return 1
    failed="$(mktemp -d "$b/failed.XXXXXX")" || return 1
    [[ ! -e "$opt/phpanel" ]] || mv "$opt/phpanel" "$failed/opt-phpanel" || return 1
    [[ ! -e "$etc/phpanel" ]] || mv "$etc/phpanel" "$failed/etc-phpanel" || return 1
    tar -xzpf "$b/opt.tar.gz" -C "$opt" || return 1
    tar -xzpf "$b/etc.tar.gz" -C "$etc" || return 1
    for path in "${HOST_FILES[@]}"; do rm -f "$(prefix_path "/$path")" || return 1; done
    tar -xzpf "$b/host.tar.gz" -C "${ROOT_PREFIX:-/}" || return 1
    sudo -u postgres dropdb --if-exists --force "$DB_NAME" || return 1
    sudo -u postgres createdb -O "$DB_OWNER" "$DB_NAME" || return 1
    # Root opens the protected dump for postgres.
    # shellcheck disable=SC2024
    sudo -u postgres pg_restore --exit-on-error -d "$DB_NAME" <"$b/panel.dump" || return 1
    systemctl daemon-reload || return 1
    start_panel || return 1
    gate_panel "$schema" || return 1
    set_current "$(cat "$b/build-id")"
}

upgrade_panel() {
    load_db
    load_mail_settings
    new_backup
    PHASE=stopped
    echo "==> stopping the panel"
    systemctl stop "${APP_UNITS[@]}" phpanel
    echo "==> snapshotting the panel"
    snapshot_panel || die "panel snapshot failed"
    complete_backup
    mark_inflight
    PHASE=changed
    echo "==> installing build $NEW_ID (log: $BACKUP/install.log)"
    (umask 022; export PHPANEL_BUNDLE_ROOT="$REL"; cd "$REL" && ./deploy/bare-vm/install.sh "$INSTALL_PUBLIC_URL" &&
        ./deploy/bare-vm/install-apps.sh "$APPS_HOST" "$MAIL_HOST") >"$BACKUP/install.log" 2>&1
    gate_panel "$NEW_SCHEMA"
    set_current "$NEW_ID"
    rm -f "$STATE/inflight"
    PHASE=""
    prune
    echo "==> panel upgraded to $NEW_ID"
}

# --- node ----------------------------------------------------------------

gate_node() {
    local expected="$1" base now name certs host
    base="$(systemctl show -p NRestarts --value phpanel-agent)" || return 1
    [[ "$base" =~ ^[0-9]+$ ]] || return 1
    sleep 30
    systemctl is-active --quiet phpanel-agent || { echo "gate: phpanel-agent is not active"; return 1; }
    now="$(systemctl show -p NRestarts --value phpanel-agent)" || return 1
    [[ "$now" == "$base" ]] || { echo "gate: phpanel-agent restarted by itself"; return 1; }
    # OnFailure can put back the old agent and reset NRestarts. A healthy
    # fallback must not be recorded as a successful upgrade of all binaries.
    for name in "${AGENT_BINS[@]}"; do
        cmp -s "$expected/$name" "$AGENT_BIN_DIR/$name" || { echo "gate: $name changed"; return 1; }
    done
    certs="$(prefix_path /etc/phpanel/certs)"
    host="$(openssl x509 -in "$certs/agent-cert.pem" -noout -ext subjectAltName |
        sed -n 's/.*DNS:\([^, ]*\).*/\1/p' | head -n 1)" || return 1
    [[ "$host" =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || return 1
    # Use the node's enrolled identity for this local mTLS probe. Resolving
    # the certificate's name to loopback preserves hostname verification.
    curl -fsS --connect-timeout 5 --max-time 10 --noproxy '*' --resolve "$host:9100:127.0.0.1" \
        --cacert "$certs/ca-cert.pem" --cert "$certs/agent-cert.pem" --key "$certs/agent-key.pem" \
        -o /dev/null "https://$host:9100/metrics" || { echo "gate: metrics endpoint is not answering"; return 1; }
}

replace_node() {
    local source="$1" name stage
    # A running executable can still be held by an in-flight cron helper.
    # Rename complete files on the same filesystem instead of truncating them.
    for name in "${AGENT_BINS[@]}"; do
        stage="$(mktemp "$AGENT_BIN_DIR/.$name.XXXXXX")" || return 1
        if ! install -m 0755 "$source/$name" "$stage" || ! mv -f "$stage" "$AGENT_BIN_DIR/$name"; then
            rm -f "$stage"
            return 1
        fi
    done
}

restore_node() {
    local b="$1" name
    for name in "${AGENT_BINS[@]}"; do [[ -f "$b/$name" ]] || return 1; done
    systemctl stop phpanel-agent || return 1
    systemctl stop phpanel-agent-rollback || return 1
    replace_node "$b" || return 1
    cp -p "$b/phpanel-agent" "$AGENT_BIN_DIR/phpanel-agent.prev" || return 1
    systemctl reset-failed phpanel-agent || return 1
    systemctl start phpanel-agent || return 1
    gate_node "$b" || return 1
    set_current "$(cat "$b/build-id")"
}

upgrade_node() {
    local name
    mkdir "$WORK/node"
    for name in "${AGENT_BINS[@]}"; do
        [[ -x "$REL/agent/$name-linux-amd64" ]] || die "the bundle has no $name"
        [[ -f "$AGENT_BIN_DIR/$name" ]] || die "$AGENT_BIN_DIR/$name is missing; install the node first"
        cp -p "$REL/agent/$name-linux-amd64" "$WORK/node/$name"
    done
    "$WORK/node/phpanel-agent" --self-test || die "the new agent failed its self-test"
    new_backup
    for name in "${AGENT_BINS[@]}"; do cp -p "$AGENT_BIN_DIR/$name" "$BACKUP/$name"; done
    complete_backup
    mark_inflight
    PHASE=changed
    systemctl stop phpanel-agent
    systemctl stop phpanel-agent-rollback
    cp -p "$BACKUP/phpanel-agent" "$AGENT_BIN_DIR/phpanel-agent.prev"
    replace_node "$WORK/node"
    echo "==> restarting phpanel-agent on build $NEW_ID"
    systemctl reset-failed phpanel-agent
    systemctl restart phpanel-agent
    gate_node "$WORK/node"
    set_current "$NEW_ID"
    rm -f "$STATE/inflight"
    PHASE=""
    prune
    echo "==> node upgraded to $NEW_ID"
}

restore_backup() {
    if [[ "$ROLE" == panel ]]; then restore_panel "$1"; else restore_node "$1"; fi
}

# --- main ----------------------------------------------------------------

CMD="${1:-}"
[[ $# -gt 0 ]] && shift
REF=main
while [[ $# -gt 0 ]]; do
    case "$1" in
        --ref) REF="${2:-}"; shift 2 || shift ;;
        *) die "unknown argument: $1" ;;
    esac
done
[[ "$REF" =~ ^(main|v[0-9][0-9A-Za-z.+~-]*)$ ]] || die "--ref must be main or a vX.Y.Z tag"

load_config
WORK="$(mktemp -d)"
PHASE=""
PENDING=""
trap cleanup EXIT
trap 'exit 1' HUP INT TERM PIPE

case "$CMD" in
    check)
        write_headers
        fetch "$REF" BUILD-INFO "$WORK/BUILD-INFO" || die "cannot read BUILD-INFO for $REF"
        available="$(read_kv "$WORK/BUILD-INFO" BUILD_ID)"
        valid_build_id "$available" || die "registry BUILD-INFO has an invalid BUILD_ID"
        installed="$(current_build)"
        echo "installed=$installed available=$available"
        [[ "$available" == "$installed" ]] || exit 10
        ;;
    upgrade)
        acquire_lock
        if [[ -f "$STATE/inflight" ]]; then
            die "a previous upgrade did not finish (backup: $(cat "$STATE/inflight")); run rollback first"
        fi
        write_headers
        download_release
        if [[ "$NEW_ID" == "$(current_build)" ]]; then
            echo "==> already on $NEW_ID"
            exit 0
        fi
        if [[ "$ROLE" == panel ]]; then upgrade_panel; else upgrade_node; fi
        ;;
    rollback)
        acquire_lock
        if [[ -f "$STATE/inflight" ]]; then
            BACKUP="$(cat "$STATE/inflight")"
            [[ -d "$BACKUP" ]] || die "the unfinished restore's backup is missing; repair recovery state before retrying" 3
        else
            latest=""
            if [[ -d "$STATE/backups" ]]; then
                latest="$(find "$STATE/backups" -mindepth 2 -maxdepth 2 -name eligible -type f | sort | tail -n 1)"
            fi
            [[ -n "$latest" ]] || die "no backup to roll back to"
            BACKUP="${latest%/eligible}"
        fi
        echo "==> restoring $(cat "$BACKUP/build-id") from $BACKUP"
        if [[ "$ROLE" == panel ]]; then load_db; fi
        mark_inflight
        PHASE=restoring
        restore_backup "$BACKUP" || die "RESTORE FAILED; the backup is in $BACKUP" 3
        finish_restore || die "cannot finish the restore; the backup is in $BACKUP" 3
        PHASE=""
        echo "==> rolled back to $(current_build)"
        ;;
    *)
        die "usage: upgrade.sh check|upgrade|rollback [--ref main|vX.Y.Z]"
        ;;
esac
