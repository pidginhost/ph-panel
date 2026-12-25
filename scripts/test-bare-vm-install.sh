#!/usr/bin/env bash
# Runs deploy/bare-vm/install.sh under a staged root with every host
# command stubbed, then pins what an install and a rerun must produce.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

bundle="$tmp/bundle"
root="$tmp/root"
bin="$tmp/bin"
log="$tmp/commands.log"
mkdir -p "$bundle/bin" "$root" "$bin"
: >"$log"

printf '#!/usr/bin/env bash\nexit 0\n' >"$bundle/bin/phpanel"
# argv lines are logged as "<cmd> <args>" and stdin lines as "stdin: ...",
# so a secret on the command line (readable by any local user through ps
# or /proc) is told apart from one passed on stdin.
cat >"$bundle/bin/phpanelctl" <<'SH'
#!/usr/bin/env bash
printf 'phpanelctl %s\n' "$*" >>"$PHPANEL_TEST_INSTALL_LOG"
if [ -n "${PHPANEL_TEST_EXPECT_DATABASE_URL:-}" ]; then
  [ "${DATABASE_URL:-}" = "$PHPANEL_TEST_EXPECT_DATABASE_URL" ] || exit 41
fi
if [ "${1:-}" = check-environment ]; then
  [ "$#" = 2 ] && [ "$2" = 'two words' ] || exit 42
  if [ -n "${PHPANEL_TEST_EXPECT_INFRA_IPS:-}" ]; then
    [ "${PHPANEL_CSM_INFRA_IPS:-}" = "$PHPANEL_TEST_EXPECT_INFRA_IPS" ] || exit 43
  fi
  exit 0
fi
sed 's/^/stdin: /' >>"$PHPANEL_TEST_INSTALL_LOG"
printf '%s\n' "${PHPANEL_TEST_OWNER_RESULT:-owner \"admin\" created (admin@192.0.2.10)}"
exit "${PHPANEL_TEST_OWNER_EXIT:-0}"
SH
chmod +x "$bundle/bin/phpanel" "$bundle/bin/phpanelctl"

# Host commands become logging no-ops. `curl` succeeding marks the panel
# healthy on the first poll.
for cmd in apt-get useradd systemctl chown curl sleep; do
  cat >"$bin/$cmd" <<SH
#!/usr/bin/env bash
printf '%s %s\n' "$cmd" "\$*" >>"\$PHPANEL_TEST_INSTALL_LOG"
exit 0
SH
  chmod +x "$bin/$cmd"
done

cat >"$bin/ufw" <<'SH'
#!/usr/bin/env bash
printf 'ufw %s\n' "$*" >>"$PHPANEL_TEST_INSTALL_LOG"
if [ "$*" = status ] || [ "$*" = 'status verbose' ]; then
  [ "${LC_ALL:-}" = C ] || exit 2
  printf 'Status: %s\n\n%s\n' "$PHPANEL_TEST_UFW_STATUS" "${PHPANEL_TEST_UFW_RULES:-}"
  if [ "${PHPANEL_TEST_UFW_PROFILE:-}" = 1 ]; then
    if [ "$*" = 'status verbose' ]; then
      echo '9090/tcp (Panel Control)   ALLOW IN    192.0.2.20'
    else
      echo 'Panel Control              ALLOW       192.0.2.20'
    fi
  fi
  exit "$PHPANEL_TEST_UFW_STATUS_EXIT"
fi
SH
chmod +x "$bin/ufw"

# `sudo -u postgres psql` answers every "SELECT 1" probe (role, database,
# owner) with 1 once PHPANEL_TEST_EXISTING_DB=1, as on a host the
# installer already set up, and with nothing on a fresh host.
cat >"$bin/sudo" <<'SH'
#!/usr/bin/env bash
printf 'sudo %s\n' "$*" >>"$PHPANEL_TEST_INSTALL_LOG"
sql="$(cat)"
printf '%s\n' "$sql" | sed 's/^/stdin: /' >>"$PHPANEL_TEST_INSTALL_LOG"
if [[ "$sql" == *'\connect :panel_database_url'* ]]; then
  [[ "$*" == *'--preserve-env=PHPANEL_DATABASE_URL'* ]] || exit 41
  [[ "$sql" == *'\getenv panel_database_url PHPANEL_DATABASE_URL'* ]] || exit 42
  if [[ -n "${PHPANEL_TEST_EXPECT_DATABASE_URL:-}" ]]; then
    [[ "$PHPANEL_DATABASE_URL" == "$PHPANEL_TEST_EXPECT_DATABASE_URL" ]] || exit 43
  fi
fi
case "$* $sql" in
  *"FROM users"*)
    [ "${PHPANEL_TEST_OWNER_QUERY_FAIL:-0}" = "0" ] || exit 1
    ;;
esac
case "$* $sql" in
  *"SELECT 1"*) [ "${PHPANEL_TEST_EXISTING_DB:-0}" = "1" ] && echo 1 ;;
esac
exit 0
SH
chmod +x "$bin/sudo"

# Every `openssl rand` call returns a distinct value, so a secret that is
# regenerated instead of reused shows up as a changed value.
cat >"$bin/openssl" <<'SH'
#!/usr/bin/env bash
n=$(( $(cat "$PHPANEL_TEST_OPENSSL_COUNT" 2>/dev/null || echo 0) + 1 ))
printf '%s\n' "$n" >"$PHPANEL_TEST_OPENSSL_COUNT"
printf 'generated%04d\n' "$n"
SH
chmod +x "$bin/openssl"

fail() {
  echo "bare-vm install: $*" >&2
  echo "--- installer output ---" >&2
  cat "$tmp/out" >&2 2>/dev/null || true
  exit 1
}

existing_db=0
owner_query_fail=0
owner_result='owner "admin" created (admin@192.0.2.10)'
owner_exit=0
ufw_status=active
ufw_status_exit=0
csm_status='{"status":"running","automation":{"firewall_enabled":true,"firewall_managed":true}}'
csm_status_exit=0
run_install() {
  : >"$log"
  if ! PHPANEL_INSTALL_ROOT="$root" \
    PHPANEL_BUNDLE_ROOT="$bundle" \
    PHPANEL_TEST_INSTALL_LOG="$log" \
    PHPANEL_TEST_OPENSSL_COUNT="$tmp/openssl.count" \
    PHPANEL_TEST_EXISTING_DB="$existing_db" \
    PHPANEL_TEST_OWNER_QUERY_FAIL="$owner_query_fail" \
    PHPANEL_TEST_OWNER_RESULT="$owner_result" \
    PHPANEL_TEST_OWNER_EXIT="$owner_exit" \
    PHPANEL_TEST_UFW_STATUS="$ufw_status" \
    PHPANEL_TEST_UFW_STATUS_EXIT="$ufw_status_exit" \
    PHPANEL_TEST_CSM_STATUS="$csm_status" \
    PHPANEL_TEST_CSM_STATUS_EXIT="$csm_status_exit" \
    PATH="$bin:$PATH" \
    bash "$ROOT_DIR/deploy/bare-vm/install.sh" "$@" >"$tmp/out" 2>&1 </dev/null; then
    return 1
  fi
}

# No secret may appear on any logged command line.
assert_not_in_argv() {
  if grep -v '^stdin: ' "$log" | grep -qF "$1"; then
    fail "$2 appears on a command line"
  fi
}

value_of() {
  local line
  line="$(grep -m1 "^$2=" "$1" || true)"
  printf '%s' "${line#*=}"
}

file_mode() {
  stat -c '%a' "$1" 2>/dev/null || stat -f '%Lp' "$1"
}

panel_env="$root/etc/phpanel/env"
secrets="$root/etc/phpanel/secrets.env"

# A host without apt-get (AlmaLinux and other non-Debian distros) must be
# refused before the installer writes anything, not halfway through.
mkdir -p "$tmp/empty-path"
if PHPANEL_INSTALL_ROOT="$root" PATH="$tmp/empty-path" \
  "$BASH" "$ROOT_DIR/deploy/bare-vm/install.sh" http://192.0.2.10:7980 >"$tmp/out" 2>&1; then
  fail "installer ran on a host without apt-get"
fi
grep -q 'Debian-family hosts only' "$tmp/out" || fail "non-apt refusal does not name the supported distros"
if [ -n "$(ls -A "$root")" ]; then
  fail "installer wrote to the host before refusing a non-apt distro"
fi

# A strict umask on the operator's shell and loose modes in the bundle must
# not decide who can read or replace the installed binaries.
mkdir -p "$bundle/agent"
printf 'agent\n' >"$bundle/agent/phpanel-agent"
chmod 0777 "$bundle/bin" "$bundle/bin/phpanelctl"
chmod 0664 "$bundle/agent/phpanel-agent"
(umask 077; run_install http://192.0.2.10:7980)

# Root runs phpanelctl from here, and nodes run the agent binaries as root,
# so the service user may read this tree but never change it.
grep -qxF "chown -R root:phpanel $root/opt/phpanel" "$log" || fail "the install tree does not belong to root"
if grep '^chown .*phpanel:phpanel' "$log" | grep -qF "$root/opt/phpanel"; then
  fail "the service user owns the installed binaries"
fi
[ -z "$(find "$root/opt/phpanel" ! -type l -perm /022)" ] || fail "group or others can write to the install tree"
[ -z "$(find "$root/opt/phpanel" ! -perm -044)" ] || fail "the service user cannot read the install tree"
[ -z "$(find "$root/opt/phpanel" -type d ! -perm -011)" ] || fail "the service user cannot enter the install tree"
[ "$(file_mode "$root/opt/phpanel/bin/phpanel")" = "755" ] || fail "the panel binary is not executable for the service user"

[ -f "$panel_env" ] || fail "panel env was not written under the install root"
[ -f "$root/etc/systemd/system/phpanel.service" ] || fail "panel unit was not written under the install root"
[ "$(file_mode "$secrets")" = "600" ] || fail "secrets file is not mode 0600"

token="$(value_of "$panel_env" CORE_SERVICE_TOKEN)"
[ -n "$token" ] || fail "panel env has no CORE_SERVICE_TOKEN"

# Passwords reach psql and phpanelctl on stdin, never in argv.
db_pass="$(value_of "$secrets" DB_PASS)"
admin_password="$(value_of "$secrets" ADMIN_PASSWORD)"
[ -n "$db_pass" ] || fail "secrets file has no DB_PASS"
[ -n "$admin_password" ] || fail "fresh install stored no owner password"
assert_not_in_argv "$db_pass" "DB_PASS"
assert_not_in_argv "$admin_password" "the owner password"
grep -qxF "stdin: \\set db_pass '$db_pass'" "$log" || fail "role password is not passed to psql on stdin"
grep -qxF "stdin: CREATE ROLE phpanel WITH LOGIN PASSWORD :'db_pass';" "$log" || \
  fail "fresh install does not create the postgres role from the stdin password"
grep -qx "phpanelctl create-owner --username admin --email admin@192.0.2.10 --password-stdin" "$log" || \
  fail "create-owner does not read the owner password from stdin"
grep -qxF "stdin: $admin_password" "$log" || fail "create-owner was not handed the stored owner password"
grep -qF "admin login: admin / $admin_password" "$tmp/out" || fail "fresh install does not print the new owner login"
existing_db=1
[ "$(value_of "$secrets" CORE_SERVICE_TOKEN)" = "$token" ] || \
  fail "CORE_SERVICE_TOKEN is not persisted in the secrets file"

# The panel database gets a daily restic backup out of the box, into a
# local repository with a retention policy, through phpanelctl's own
# backup-panel-db command and its restic environment.
backup_env="$root/etc/phpanel/panel-backup.env"
backup_unit="$root/etc/systemd/system/phpanel-panel-db-backup.service"
backup_timer="$root/etc/systemd/system/phpanel-panel-db-backup.timer"
grep -q '^apt-get install .* restic' "$log" || fail "installer does not install restic"
[ -f "$backup_unit" ] || fail "panel db backup unit was not written"
[ -f "$backup_timer" ] || fail "panel db backup timer was not written"
grep -qx "ExecStart=$root/opt/phpanel/bin/phpanelctl backup-panel-db" "$backup_unit" || \
  fail "backup unit does not run phpanelctl backup-panel-db"
grep -qx "EnvironmentFile=$panel_env" "$backup_unit" || fail "backup unit does not read DATABASE_URL from the panel env"
grep -qx "EnvironmentFile=$backup_env" "$backup_unit" || fail "backup unit does not read the restic env"
grep -qx 'User=phpanel' "$backup_unit" || fail "backup unit does not drop to the service user"
grep -q '^StateDirectory=.*phpanel/panel-db-backups' "$backup_unit" || fail "backup unit does not own the local repository"
grep -q '^StateDirectory=.*phpanel/panel-backup-stage' "$backup_unit" || fail "backup unit does not own the dump stage dir"
grep -qx 'OnCalendar=daily' "$backup_timer" || fail "backup timer is not daily"
grep -qx 'Persistent=true' "$backup_timer" || fail "backup timer skips runs missed while the host was down"
grep -qx 'systemctl enable --now phpanel-panel-db-backup.timer' "$log" || fail "backup timer is not enabled"
[ "$(file_mode "$backup_env")" = "600" ] || fail "restic env is not mode 0600"
[ "$(value_of "$backup_env" RESTIC_REPOSITORY)" = "/var/lib/phpanel/panel-db-backups" ] || \
  fail "restic env does not default to the local repository"
restic_password="$(value_of "$backup_env" RESTIC_PASSWORD)"
[ -n "$restic_password" ] || fail "restic env has no repository passphrase"
[ "$(value_of "$backup_env" PANEL_BACKUP_KEEP_DAILY)" = "14" ] || fail "restic env sets no retention"
grep -q "off-host" "$tmp/out" || fail "installer does not tell the operator the default repository is on this host"

# Nothing fronts the panel yet, so no proxy may name the client address.
if grep -q '^PHPANEL_TRUSTED_PROXIES=' "$panel_env"; then
  fail "fresh install trusts a proxy that does not exist"
fi

# Before the TLS overlay the panel ports are reachable directly. Agents
# dial the gRPC control port, which stays open in every case.
for port in 22 7979 7980 9090; do
  grep -qx "ufw allow $port/tcp" "$log" || fail "fresh install does not open port $port"
done
grep -Eq '^apt-get install .* ufw( |$)' "$log" || fail "install without CSM does not install ufw"
grep -qx 'ufw --force enable' "$log" || fail "install without CSM does not enable ufw"

# Once deploy/panel-https/install.sh fronts the panel it closes 7979/7980
# and moves the origins to its https subdomains; an upgrade rerun must
# neither reopen the ports nor put the plain-HTTP origins back.
mkdir -p "$root/etc/nginx/sites-enabled"
: >"$root/etc/nginx/sites-enabled/phpanel"
https_urls="PHPANEL_PUBLIC_URL=https://admin.example.com
PHPANEL_ADMIN_PUBLIC_URL=https://admin.example.com
PHPANEL_ACCOUNT_PUBLIC_URL=https://panel.example.com
APP_URLS=file-manager=https://files.example.com,db-manager=https://db.example.com,dns-manager=https://dns.example.com,webmail=https://webmail.example.com"
grep -vE '^(PHPANEL_PUBLIC_URL|PHPANEL_ADMIN_PUBLIC_URL|PHPANEL_ACCOUNT_PUBLIC_URL|APP_URLS)=' "$panel_env" >"$tmp/env.overlay"
printf '%s\n' "$https_urls" >>"$tmp/env.overlay"
cat "$tmp/env.overlay" >"$panel_env"
run_install http://192.0.2.10:7980
while IFS= read -r line; do
  grep -qxF "$line" "$panel_env" || fail "rerun behind the TLS overlay replaced ${line%%=*}"
done <<<"$https_urls"
for port in 22 9090; do
  grep -qx "ufw allow $port/tcp" "$log" || fail "rerun behind the TLS overlay does not keep port $port open"
done
for port in 7979 7980; do
  if grep -q "^ufw allow $port/tcp" "$log"; then
    fail "rerun behind the TLS overlay reopened plain-HTTP port $port"
  fi
done
# nginx fronts the panel, so without this line every visitor shares one
# login failure counter and one request limit. A panel that lost the line
# gets it back; a value that is there, even an empty one, stays.
[ "$(grep '^PHPANEL_TRUSTED_PROXIES=' "$panel_env")" = "PHPANEL_TRUSTED_PROXIES=127.0.0.1/32" ] || \
  fail "rerun behind the TLS overlay leaves the panel without its trusted proxy"
for own in 192.0.2.0/24,127.0.0.1/32 ""; do
  sed -i.bak "s|^PHPANEL_TRUSTED_PROXIES=.*|PHPANEL_TRUSTED_PROXIES=$own|" "$panel_env"
  run_install http://192.0.2.10:7980
  [ "$(grep '^PHPANEL_TRUSTED_PROXIES=' "$panel_env")" = "PHPANEL_TRUSTED_PROXIES=$own" ] || \
    fail "rerun behind the TLS overlay replaced the trusted proxies '$own'"
done
# EnvironmentFile accepts whitespace and the last assignment wins.
printf '%s\n' 'PHPANEL_TRUSTED_PROXIES=192.0.2.0/24' '  PHPANEL_TRUSTED_PROXIES = "198.51.100.0/24"' >>"$panel_env"
run_install http://192.0.2.10:7980
grep -qxF 'PHPANEL_TRUSTED_PROXIES=198.51.100.0/24' "$panel_env" || fail "effective trusted proxy changed on upgrade"
rm -f "$root/etc/nginx/sites-enabled/phpanel"

# The owner exists now: a rerun leaves it alone and prints no password,
# since create-owner would not apply one.
if grep -q '^phpanelctl create-owner' "$log"; then
  fail "rerun called create-owner although an owner exists"
fi
if grep -q 'admin login:' "$tmp/out"; then
  fail "rerun printed a login password for an owner it did not change"
fi
grep -q 'owner account already exists' "$tmp/out" || fail "rerun does not say the existing owner was left alone"
[ "$(value_of "$secrets" ADMIN_PASSWORD)" = "$admin_password" ] || \
  fail "rerun dropped the owner password the first install stored"
grep -qxF "stdin: ALTER ROLE phpanel WITH LOGIN PASSWORD :'db_pass';" "$log" || \
  fail "rerun does not resync the postgres role from the stdin password"
assert_not_in_argv "$db_pass" "DB_PASS"
assert_not_in_argv "$admin_password" "the owner password"

snapshot_env() {
  for key in JWT_SECRET ENCRYPTION_KEY CORE_SERVICE_TOKEN DATABASE_URL; do
    printf '%s=%s\n' "$key" "$(value_of "$panel_env" "$key")"
  done
}
before="$(snapshot_env)"

# A rerun (upgrade) must keep every secret webmail and the database
# already hold a copy of.
run_install http://192.0.2.10:7980
[ "$(snapshot_env)" = "$before" ] || fail "rerun rotated a panel secret:
before:
$before
after:
$(snapshot_env)"
# Without the overlay the origins come from the URL the installer is given.
grep -qx 'PHPANEL_PUBLIC_URL=http://192.0.2.10:7980' "$panel_env" || \
  fail "rerun without the TLS overlay kept stale origins instead of the given URL"

# The restic env belongs to the operator after the first install: a rerun
# must keep the passphrase (old snapshots need it) and an off-host target.
[ "$(value_of "$backup_env" RESTIC_PASSWORD)" = "$restic_password" ] || \
  fail "rerun replaced the restic passphrase"
grep -v '^RESTIC_REPOSITORY=' "$backup_env" >"$tmp/backup.env"
printf 'RESTIC_REPOSITORY=s3:https://s3.example.com/panel-db\n' >>"$tmp/backup.env"
cat "$tmp/backup.env" >"$backup_env"
run_install http://192.0.2.10:7980
[ "$(value_of "$backup_env" RESTIC_REPOSITORY)" = "s3:https://s3.example.com/panel-db" ] || \
  fail "rerun replaced the operator's restic repository"
if grep -q "off-host" "$tmp/out"; then
  fail "installer warns about a same-host repository that is already off-host"
fi
grep -v '^RESTIC_REPOSITORY=' "$backup_env" >"$tmp/backup.env"
cat "$tmp/backup.env" >"$backup_env"
run_install http://192.0.2.10:7980
grep -q "RESTIC_REPOSITORY is set" "$tmp/out" || \
  fail "installer does not say backups fail while RESTIC_REPOSITORY is unset"

# A host installed before CORE_SERVICE_TOKEN was persisted carries it only
# in the panel env, which is where webmail's copy came from.
grep -v '^CORE_SERVICE_TOKEN=' "$secrets" >"$tmp/secrets.legacy"
cat "$tmp/secrets.legacy" >"$secrets"
grep -v '^CORE_SERVICE_TOKEN=' "$panel_env" >"$tmp/env.legacy"
printf 'CORE_SERVICE_TOKEN=legacy-core-token\n' >>"$tmp/env.legacy"
cat "$tmp/env.legacy" >"$panel_env"
run_install http://192.0.2.10:7980
[ "$(value_of "$panel_env" CORE_SERVICE_TOKEN)" = "legacy-core-token" ] || \
  fail "rerun replaced the token webmail holds with a new one"
[ "$(value_of "$secrets" CORE_SERVICE_TOKEN)" = "legacy-core-token" ] || \
  fail "rerun did not persist the reused token"

# A lost secrets file must not rotate the live values either; a new
# ENCRYPTION_KEY would strand every encrypted row.
before="$(snapshot_env)"
rm -f "$secrets"
run_install http://192.0.2.10:7980
[ "$(snapshot_env)" = "$before" ] || fail "rerun without a secrets file rotated a panel secret:
before:
$before
after:
$(snapshot_env)"
# The existing owner keeps its password, so a newly generated one would do
# nothing: none is stored or printed.
if grep -q '^ADMIN_PASSWORD=' "$secrets"; then
  fail "rerun without a secrets file stored an owner password that was never applied"
fi
if grep -q 'admin login:' "$tmp/out"; then
  fail "rerun without a secrets file printed an owner password that was never applied"
fi
grep -q 'owner account already exists' "$tmp/out" || fail "rerun does not say the existing owner was left alone"

# A failed owner lookup is unknown, not proof that no owner exists.
owner_query_fail=1
if run_install http://192.0.2.10:7980; then
  fail "installer accepted a failed owner lookup"
fi
if grep -q '^phpanelctl create-owner' "$log" || grep -q '^ADMIN_PASSWORD=' "$secrets"; then
  fail "failed owner lookup generated or applied a password"
fi
owner_query_fail=0

# Another caller can create the owner between the probe and create-owner.
existing_db=0
owner_result='owner already exists; leaving it unchanged'
PHPANEL_ADMIN_PASSWORD='unused-password' run_install http://192.0.2.10:7980
if grep -q 'admin login:' "$tmp/out" || grep -q '^ADMIN_PASSWORD=' "$secrets"; then
  fail "no-op create-owner stored or advertised an unused password"
fi

owner_exit=1
if PHPANEL_ADMIN_PASSWORD='unused-password' run_install http://192.0.2.10:7980; then
  fail "installer accepted a failed create-owner command"
fi
if grep -q 'admin login:' "$tmp/out" || grep -q '^ADMIN_PASSWORD=' "$secrets"; then
  fail "failed create-owner stored or advertised an unused password"
fi
owner_exit=0

# The password is shell data in secrets.env and one line on stdin.
owner_result='owner "admin" created (admin@192.0.2.10)'
special_password='space quote '\'' dollar $HOME backtick `false` slash \\'
PHPANEL_ADMIN_PASSWORD="$special_password" run_install http://192.0.2.10:7980
[ "$(. "$secrets"; printf '%s' "$ADMIN_PASSWORD")" = "$special_password" ] || \
  fail "persisted owner password does not round-trip as shell data"
existing_db=1
run_install http://192.0.2.10:7980

# stdin cannot represent a multiline owner password without truncation.
grep -v '^ADMIN_PASSWORD=' "$secrets" >"$tmp/secrets-no-password"
cat "$tmp/secrets-no-password" >"$secrets"
if PHPANEL_ADMIN_PASSWORD=$'first\nsecond' run_install http://192.0.2.10:7980; then
  fail "installer accepted a multiline owner password"
fi
cmp -s "$secrets" "$tmp/secrets-no-password" || fail "invalid password changed persisted secrets"

# URL-escaped database passwords must be decoded for SQL and re-encoded
# for DATABASE_URL. Both quotes and backslashes are data in psql input.
special_db_password="quote'back\\percent%at@"
encoded_db_password='quote%27back%5Cpercent%25at%40'
grep -v '^DATABASE_URL=' "$panel_env" >"$tmp/env-password"
printf 'DATABASE_URL=postgres://phpanel:%s@127.0.0.1:5432/phpanel?sslmode=disable\n' "$encoded_db_password" >>"$tmp/env-password"
cat "$tmp/env-password" >"$panel_env"
rm "$secrets"
run_install http://192.0.2.10:7980
[ "$(. "$secrets"; printf '%s' "$DB_PASS")" = "$special_db_password" ] || fail "fallback did not decode the database password"
grep -qxF "stdin: \\set db_pass 'quote\\'back\\\\percent%at@'" "$log" || fail "SQL password quoting changed its value"
[ "$(value_of "$panel_env" DATABASE_URL)" = "postgres://phpanel:$encoded_db_password@127.0.0.1:5432/phpanel?sslmode=disable" ] || \
  fail "DATABASE_URL did not encode the database password"
assert_not_in_argv "$special_db_password" "DB_PASS"
run_install http://192.0.2.10:7980

# Operators run phpanelctl through a root wrapper that loads the panel
# env, so the printed owner command needs no env plumbing.
wrapper="$root/usr/local/sbin/phpanelctl"
[ -x "$wrapper" ] || fail "installer did not put a phpanelctl wrapper on root's PATH"
grep -qxF "exec $root/opt/phpanel/bin/phpanelctl \"\$@\"" "$wrapper" || fail "phpanelctl wrapper does not run the staged binary"
: >"$tmp/wrapper.log"
(
  unset DATABASE_URL
  PHPANEL_TEST_INSTALL_LOG="$tmp/wrapper.log" \
    PHPANEL_TEST_EXPECT_DATABASE_URL="$(value_of "$panel_env" DATABASE_URL)" \
    sh "$wrapper" check-environment 'two words' </dev/null >/dev/null
) || fail "phpanelctl wrapper did not export the panel env or preserve arguments"

# /etc/phpanel/env is rewritten by every run, so operator settings live in
# operator.env: written once, never replaced, loaded after env so it wins.
operator_env="$root/etc/phpanel/operator.env"
[ -f "$operator_env" ] || fail "installer did not create operator.env"
[ "$(file_mode "$operator_env")" = "600" ] || fail "operator.env is not mode 600"
printf 'PHPANEL_CSM_AUTO_RESPONSE=true\nDATABASE_URL=postgres://operator-override\n' >>"$operator_env"
cp "$operator_env" "$tmp/operator-before"
run_install http://192.0.2.10:7980
cmp -s "$operator_env" "$tmp/operator-before" || fail "rerun changed operator.env"
[ "$(file_mode "$operator_env")" = "600" ] || fail "rerun changed operator.env mode"
grep -qxF "chown root:root $operator_env" "$log" || fail "operator.env ownership was not secured"
panel_unit="$root/etc/systemd/system/phpanel.service"
env_line="$(grep -nxF "EnvironmentFile=$panel_env" "$panel_unit" | cut -d: -f1)"
operator_line="$(grep -nxF "EnvironmentFile=-$operator_env" "$panel_unit" | cut -d: -f1)"
[ -n "$env_line" ] && [ -n "$operator_line" ] && [ "$operator_line" -gt "$env_line" ] || \
  fail "panel unit does not load operator.env after the panel env"
(
  unset DATABASE_URL
  PHPANEL_TEST_INSTALL_LOG="$tmp/wrapper.log" \
    PHPANEL_TEST_EXPECT_DATABASE_URL="postgres://operator-override" \
    sh "$wrapper" check-environment 'two words' </dev/null >/dev/null
) || fail "phpanelctl wrapper does not let operator.env override the panel env"

# Backups must target the same database as the running panel, with
# backup-specific settings retaining their final precedence.
env_line="$(grep -nxF "EnvironmentFile=$panel_env" "$backup_unit" | cut -d: -f1)"
operator_line="$(grep -nxF "EnvironmentFile=-$operator_env" "$backup_unit" | cut -d: -f1 || true)"
backup_line="$(grep -nxF "EnvironmentFile=$backup_env" "$backup_unit" | cut -d: -f1)"
[ -n "$operator_line" ] && [ "$operator_line" -gt "$env_line" ] && [ "$backup_line" -gt "$operator_line" ] || \
  fail "scheduled backups ignore the panel's operator overrides"

# EnvironmentFile values are data, not shell programs. Whitespace,
# query parameters and expansion characters must reach the CLI literally.
literal_db='postgres://db.example.test/panel?sslmode=require&connect_timeout=5'
literal_ips='192.0.2.1, 192.0.2.2'
printf "DATABASE_URL=%s\nPHPANEL_CSM_INFRA_IPS=%s\nIGNORED=\$(touch %s)\n" \
  "$literal_db" "$literal_ips" "$tmp/evaluated" >"$operator_env"
(
  unset DATABASE_URL
  PHPANEL_TEST_INSTALL_LOG="$tmp/wrapper.log" \
    PHPANEL_TEST_EXPECT_DATABASE_URL="$literal_db" \
    PHPANEL_TEST_EXPECT_INFRA_IPS="$literal_ips" \
    sh "$wrapper" check-environment 'two words' </dev/null >/dev/null
) || fail "phpanelctl wrapper changed literal environment values"
[ ! -e "$tmp/evaluated" ] || fail "phpanelctl wrapper executed operator settings"
existing_db=0
PHPANEL_ADMIN_EMAIL=admin@192.0.2.10 PHPANEL_TEST_EXPECT_DATABASE_URL="$literal_db" \
  run_install http://192.0.2.10:7980 ops@example.com
existing_db=1
grep -q '^stdin: SELECT .*FROM users' "$log" || fail "owner lookup ignored the effective database"
grep -q '^stdin: INSERT INTO system_settings' "$log" || fail "ACME setup ignored the effective database"
grep -q '^phpanelctl create-owner' "$log" || fail "owner creation ignored the effective database"
assert_not_in_argv "$literal_db" "the operator database connection"
if grep -q '^stdin: .* ROLE ' "$log"; then
  fail "database override changed the local database role password"
fi

# Invalid assignments must stop both entry points before any action, and
# diagnostics must not expose values that could contain credentials.
printf 'INVALID="unterminated-sensitive-value\n' >"$operator_env"
cp "$panel_env" "$tmp/env-before-invalid-operator"
if run_install http://192.0.2.10:7980; then
  fail "installer accepted an invalid operator environment"
fi
cmp -s "$panel_env" "$tmp/env-before-invalid-operator" || fail "invalid operator environment changed panel config"
[ ! -s "$log" ] || fail "invalid operator environment caused host changes"
if grep -q 'unterminated-sensitive-value' "$tmp/out"; then
  fail "invalid environment diagnostic exposed its value"
fi
: >"$tmp/wrapper.log"
if PHPANEL_TEST_INSTALL_LOG="$tmp/wrapper.log" sh "$wrapper" check-environment 'two words' >"$tmp/wrapper-out" 2>&1; then
  fail "wrapper accepted an invalid operator environment"
fi
[ ! -s "$tmp/wrapper.log" ] || fail "wrapper ran a command with invalid settings"
grep -v '^DATABASE_URL=' "$tmp/operator-before" >"$operator_env"

mv "$panel_env" "$tmp/env-before-missing"
if PHPANEL_TEST_INSTALL_LOG="$tmp/wrapper.log" sh "$wrapper" check-environment 'two words' >"$tmp/wrapper-out" 2>&1; then
  fail "wrapper ran without its required panel environment"
fi
mv "$tmp/env-before-missing" "$panel_env"
[ ! -s "$tmp/wrapper.log" ] || fail "wrapper ran a command without the panel environment"

# Reject unusable ports before creating an install. Zero padding must not
# bypass the panel HTTP port exclusions.
saved_root="$root"
for bad in 0 65536 7979 7980 07979 07980 90a; do
  root="$tmp/grpc-invalid-$bad"
  mkdir -p "$root"
  if PHPANEL_GRPC_PORT="$bad" run_install http://192.0.2.10:7980; then
    fail "installer accepted gRPC port $bad"
  fi
  [ ! -e "$root/etc/phpanel/env" ] || fail "rejected gRPC port $bad wrote the panel env"
done

# Choose a co-located node's panel port on the first install. Canonical
# decimal output is required by the agent installer address validation.
root="$tmp/grpc-root"
mkdir -p "$root"
grpc_env="$root/etc/phpanel/env"
PHPANEL_GRPC_PORT=09091 run_install http://192.0.2.10:7980
[ "$(value_of "$grpc_env" PHPANEL_GRPC_LISTEN)" = "0.0.0.0:9091" ] || fail "PHPANEL_GRPC_PORT did not set a canonical listener"
[ "$(value_of "$grpc_env" PHPANEL_GRPC_SERVER_ADDRS)" = "192.0.2.10:9091" ] || fail "PHPANEL_GRPC_PORT did not set a canonical agents' dial address"
grep -qx "ufw allow 9091/tcp" "$log" || fail "ufw does not open the selected gRPC port"
if grep -qx "ufw allow 9090/tcp" "$log"; then
  fail "ufw still opens 9090 with another gRPC port selected"
fi
run_install http://192.0.2.10:7980
[ "$(value_of "$grpc_env" PHPANEL_GRPC_LISTEN)" = "0.0.0.0:9091" ] || fail "a rerun moved the gRPC port back"
PHPANEL_GRPC_PORT=9091 run_install http://192.0.2.10:7980
for override in 9090 9092 0 65536 7980 07980 90a; do
  cp "$grpc_env" "$tmp/env-before-port"
  cp "$root/etc/phpanel/secrets.env" "$tmp/secrets-before-port"
  if PHPANEL_GRPC_PORT="$override" run_install http://192.0.2.10:7980; then
    fail "rerun accepted conflicting or invalid gRPC port $override"
  fi
  cmp -s "$grpc_env" "$tmp/env-before-port" || fail "rejected gRPC override $override changed the panel env"
  cmp -s "$root/etc/phpanel/secrets.env" "$tmp/secrets-before-port" || fail "rejected gRPC override $override changed secrets"
done
root="$saved_root"
run_install http://192.0.2.10:7980

# Any rule the operator has for a port is their decision: a rerun must not
# open that port to everyone again. A port without a rule is still opened.
PHPANEL_TEST_UFW_PROFILE=1 run_install http://192.0.2.10:7980
if grep -qx 'ufw allow 9090/tcp' "$log"; then
  fail "rerun reopened the port scoped by a ufw application profile"
fi
for rules in \
  '9090/tcp                   ALLOW       192.0.2.20' \
  '9090                       DENY        Anywhere' \
  '192.0.2.10 9090/tcp        ALLOW       192.0.2.20' \
  '80,9090/tcp                ALLOW IN    192.0.2.20                 # node a' \
  '9000:9100/tcp (v6)         LIMIT       2001:db8::/32'; do
  PHPANEL_TEST_UFW_RULES="To                         Action      From
--                         ------      ----
OpenSSH                    LIMIT       198.51.100.0/24
$rules" run_install http://192.0.2.10:7980
  for port in 22 9090; do
    if grep -qx "ufw allow $port/tcp" "$log"; then
      fail "rerun reopened port $port although ufw has: $rules"
    fi
  done
  grep -qx 'ufw allow 7979/tcp' "$log" || fail "a rule for another port keeps 7979 closed"
done
for rules in \
  '9090/udp                   ALLOW       Anywhere' \
  '9090/tcp                   ALLOW OUT   Anywhere' \
  '9090/tcp                   ALLOW FWD   Anywhere' \
  '9000/tcp (Service 9090 Demo) ALLOW IN  Anywhere' \
  '19090/tcp                  ALLOW       Anywhere' \
  'Anywhere                   DENY        192.0.2.90 9090' \
  '8000/tcp                   ALLOW       Anywhere                   # 9090 ALLOW x'; do
  PHPANEL_TEST_UFW_RULES="$rules" run_install http://192.0.2.10:7980
  grep -qx 'ufw allow 9090/tcp' "$log" || fail "9090 stays closed although no rule covers it: $rules"
done

# A failed or unrecognized probe must not look like an empty ruleset.
for probe in failure unknown inactive; do
  ufw_status="$probe"
  ufw_status_exit=0
  if [[ "$probe" == failure ]]; then
    ufw_status=active
    ufw_status_exit=1
  fi
  if run_install http://192.0.2.10:7980; then
    fail "installer accepted ufw probe $probe"
  fi
  if grep -q '^ufw allow ' "$log"; then
    fail "installer changed rules with ufw probe $probe"
  fi
done
ufw_status=inactive
ufw_status_exit=0

# CSM must be managing its firewall before the installer can leave ufw
# inactive. No package step may install or upgrade the competing manager.
saved_root="$root"
root="$tmp/csm-root"
mkdir -p "$root/opt/csm"
cat >"$root/opt/csm/csm" <<'SH'
#!/usr/bin/env bash
printf 'csm %s\n' "$*" >>"$PHPANEL_TEST_INSTALL_LOG"
[ "$*" = 'status --json' ] || exit 2
printf '%s\n' "$PHPANEL_TEST_CSM_STATUS"
exit "$PHPANEL_TEST_CSM_STATUS_EXIT"
SH
chmod +x "$root/opt/csm/csm"
run_install http://192.0.2.10:7980 || fail "install with CSM present failed"
if grep '^ufw ' "$log" | grep -qv '^ufw status$'; then
  fail "installer mutated ufw although CSM owns the firewall"
fi
if grep -Eq '^apt-get install .* ufw( |$)' "$log"; then
  fail "installer installed or upgraded ufw although CSM owns the firewall"
fi
grep -qxE 'CSM owns the firewall; allow tcp 22 9090 7979 7980 in CSM' "$tmp/out" || \
  fail "installer does not name the ports CSM must allow"
grep -qx 'CSM must also allow outbound tcp 9090 (firewall.tcp_out): the panel dials each node agent there, or at the port in its agent URL' "$tmp/out" || \
  fail "installer does not name the outbound agent port CSM must allow"
grep -qx 'csm status --json' "$log" || fail "installer did not verify CSM firewall ownership"
grep -qx 'ufw status' "$log" || fail "installer did not check for a competing ufw firewall"

# An already enabled ufw, failed probe, or unknown status must stop a
# rerun before it changes secrets, installs packages, or restarts services.
cp "$root/etc/phpanel/secrets.env" "$tmp/csm-secrets-before"
for state in active unknown failed; do
  ufw_status="$state"
  ufw_status_exit=0
  if [ "$state" = failed ]; then
    ufw_status=inactive
    ufw_status_exit=1
  fi
  if run_install http://192.0.2.10:7980; then
    fail "installer accepted CSM with ufw state $state"
  fi
  grep -q 'ufw' "$tmp/out" || fail "ufw conflict has no diagnostic"
  if grep -Eq '^(apt-get|systemctl|openssl) ' "$log"; then
    fail "ufw conflict was detected after host changes"
  fi
  cmp -s "$root/etc/phpanel/secrets.env" "$tmp/csm-secrets-before" || fail "ufw conflict changed secrets"
done
ufw_status=inactive
ufw_status_exit=0

# Installation alone proves nothing: observe-only, failed startup, and
# offline daemons must not leave a new panel without a managed firewall.
good_csm_status="$csm_status"
for state in disabled unmanaged offline missing malformed failed; do
  root="$tmp/csm-$state"
  mkdir -p "$root/opt/csm"
  cp "$tmp/csm-root/opt/csm/csm" "$root/opt/csm/csm"
  case "$state" in
    disabled) csm_status='{"status":"running","automation":{"firewall_enabled":false,"firewall_managed":false}}' ;;
    unmanaged) csm_status='{"status":"running","automation":{"firewall_enabled":true,"firewall_managed":false}}' ;;
    offline) csm_status='{"status":"stopped","automation":{"firewall_enabled":true,"firewall_managed":true}}' ;;
    missing) csm_status='{}' ;;
    malformed) csm_status='not json' ;;
    failed) csm_status="$good_csm_status"; csm_status_exit=1 ;;
  esac
  if run_install http://192.0.2.10:7980; then
    fail "installer accepted CSM state $state"
  fi
  grep -q 'CSM' "$tmp/out" || fail "CSM failure has no diagnostic"
  [ ! -e "$root/etc/phpanel" ] || fail "CSM failure wrote panel configuration"
  if grep -Eq '^(systemctl|openssl) ' "$log"; then
    fail "CSM failure was detected after host changes"
  fi
done
csm_status="$good_csm_status"
csm_status_exit=0

# The hint must follow the saved gRPC port and switch to the public TLS
# ports once nginx fronts the panel. Backend ports must stay private.
root="$tmp/csm-custom-port"
mkdir -p "$root/opt/csm"
cp "$tmp/csm-root/opt/csm/csm" "$root/opt/csm/csm"
PHPANEL_GRPC_PORT=9091 run_install http://192.0.2.10:7980
grep -qx 'CSM owns the firewall; allow tcp 22 9091 7979 7980 in CSM' "$tmp/out" || \
  fail "CSM hint does not use the selected gRPC port"
grep -qx 'CSM must also allow outbound tcp 9090 (firewall.tcp_out): the panel dials each node agent there, or at the port in its agent URL' "$tmp/out" || \
  fail "the outbound agent port follows the panel's own gRPC port"
mkdir -p "$root/etc/nginx/sites-enabled"
: >"$root/etc/nginx/sites-enabled/phpanel"
run_install http://192.0.2.10:7980
grep -qx 'CSM owns the firewall; allow tcp 22 9091 80 443 in CSM' "$tmp/out" || \
  fail "CSM hint omits the TLS overlay ports or exposes backend ports"
grep -q 'close tcp 7979 7980 5177 8081 8082 8083 in CSM' "$tmp/out" || \
  fail "CSM hint does not explain how to keep the TLS backends private"

# A CSM host needs no ufw binary. Bootstrap the JSON reader when absent,
# using a closed PATH so host-installed ufw or jq cannot mask this case.
saved_bin="$bin"
bin="$tmp/csm-bin"
mkdir -p "$bin"
for utility in awk bash cat chmod cp cut dirname grep id ln mkdir sed seq tr; do
  ln -s "$(command -v "$utility")" "$bin/$utility"
done
for utility in useradd systemctl chown curl sleep sudo openssl; do
  ln -s "$saved_bin/$utility" "$bin/$utility"
done
cat >"$bin/apt-get" <<'SH'
#!/usr/bin/env bash
printf 'apt-get %s\n' "$*" >>"$PHPANEL_TEST_INSTALL_LOG"
if [ "$*" = 'install -y -qq jq' ]; then
  [ "${DEBIAN_FRONTEND:-}" = noninteractive ] || exit 2
  ln -s "$PHPANEL_TEST_JQ_SOURCE" "$PHPANEL_TEST_BIN/jq"
fi
SH
chmod +x "$bin/apt-get"
root="$tmp/csm-no-ufw"
mkdir -p "$root/opt/csm"
cp "$tmp/csm-root/opt/csm/csm" "$root/opt/csm/csm"
PHPANEL_TEST_JQ_SOURCE="$(command -v jq)" PHPANEL_TEST_BIN="$bin" PATH="$bin" \
  run_install http://192.0.2.10:7980 || fail "CSM install without ufw or jq failed"
grep -qx 'apt-get install -y -qq jq' "$log" || fail "installer did not bootstrap jq"
if grep -Eq '^ufw |^apt-get install .* ufw( |$)' "$log"; then
  fail "CSM install introduced ufw"
fi
bin="$saved_bin"
root="$saved_root"

# An incomplete existing install must not silently replace a lost key.
grep -v '^ENCRYPTION_KEY=' "$secrets" >"$tmp/secrets-missing-key"
cat "$tmp/secrets-missing-key" >"$secrets"
grep -v '^ENCRYPTION_KEY=' "$panel_env" >"$tmp/env-missing-key"
cat "$tmp/env-missing-key" >"$panel_env"
if run_install http://192.0.2.10:7980; then
  fail "installer generated a replacement for a lost encryption key"
fi
cmp -s "$secrets" "$tmp/secrets-missing-key" || fail "missing key changed persisted secrets"
cmp -s "$panel_env" "$tmp/env-missing-key" || fail "missing key changed the panel env"

echo "bare-vm install ok"
