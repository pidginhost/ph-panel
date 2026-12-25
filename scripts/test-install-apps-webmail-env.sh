#!/usr/bin/env bash
set -euo pipefail
# The installed modes must not depend on the operator's umask.
umask 002

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

bundle="$tmp/bundle"
install_root="$tmp/root"
log_file="$tmp/commands.log"
mkdir -p "$bundle/apps" "$install_root/etc/phpanel" "$tmp/bin"
: >"$log_file"

for app in file-manager db-manager dns-manager webmail; do
  mkdir -p "$bundle/apps/$app/dist"
  printf '#!/usr/bin/env bash\nexit 0\n' >"$bundle/apps/$app/$app"
  chmod +x "$bundle/apps/$app/$app"
  printf '<html>%s</html>\n' "$app" >"$bundle/apps/$app/dist/index.html"
done
# The staged webmail binary answers gen-vapid-keys with a new pair on
# every call, so a key that gets regenerated shows up as a changed value.
cat >"$bundle/apps/webmail/webmail" <<'SH'
#!/usr/bin/env bash
if [ "${1:-}" = "gen-vapid-keys" ]; then
  count="$(dirname "$0")/gen-vapid.count"
  n=$(( $(cat "$count" 2>/dev/null || echo 0) + 1 ))
  printf '%s\n' "$n" >"$count"
  if [ "${PHPANEL_TEST_PARTIAL_VAPID:-0}" = "1" ]; then
    printf 'VAPID_PRIVATE_KEY=partial\nVAPID_PUBLIC_KEY=partial\n'
    exit 0
  fi
  printf 'VAPID_PRIVATE_KEY=private%s\nVAPID_PUBLIC_KEY=public%s\nVAPID_KEY_ID=key%s\n' "$n" "$n" "$n"
fi
SH

panel_key="0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
old_webmail_key="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
database_url="postgres://phpanel:secret@127.0.0.1:5432/phpanel?sslmode=disable"
cat >"$install_root/etc/phpanel/env" <<EOF
JWT_SECRET=jwt-secret
DATABASE_URL=$database_url
ENCRYPTION_KEY=$panel_key
CORE_SERVICE_TOKEN=core-token
APP_URLS=old
EOF

custom_data="$install_root/custom-webmail-data"
mkdir -p "$custom_data/spa"
printf 'stale\n' >"$custom_data/spa/stale.txt"
cat >"$install_root/etc/phpanel/webmail.env" <<EOF
# operator-managed settings must survive install-apps reruns
DATABASE_URL=postgres://old.example.invalid/phpanel
ENCRYPTION_KEY=$old_webmail_key
CORE_SERVICE_TOKEN=old-core-token
WEBMAIL_DATA_DIR=$custom_data
PANEL_ORIGIN=https://panel.example.test
TRUSTED_PROXY_CIDRS=10.0.0.0/8
VAPID_PRIVATE_KEY=keep-private
WEBMAIL_AGENT_DAV_INSECURE_TLS=true
EOF

cat >"$tmp/bin/systemctl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'systemctl' >>"$PHPANEL_TEST_INSTALL_APPS_LOG"
for arg in "$@"; do
  printf ' %s' "$arg" >>"$PHPANEL_TEST_INSTALL_APPS_LOG"
done
printf '\n' >>"$PHPANEL_TEST_INSTALL_APPS_LOG"
if [[ "${1:-}" == "is-active" ]]; then
  printf 'active\n'
fi
SH
chmod +x "$tmp/bin/systemctl"

cat >"$tmp/bin/ufw" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'ufw' >>"$PHPANEL_TEST_INSTALL_APPS_LOG"
for arg in "$@"; do
  printf ' %s' "$arg" >>"$PHPANEL_TEST_INSTALL_APPS_LOG"
done
printf '\n' >>"$PHPANEL_TEST_INSTALL_APPS_LOG"
if [[ "$*" == status || "$*" == 'status verbose' ]]; then
  if [[ "${PHPANEL_TEST_UFW_BROKEN:-}" == partial && "$*" == status ]]; then echo "Status: inactive"; exit 1; fi
  if [[ -n "${PHPANEL_TEST_UFW_BROKEN:-}" ]]; then echo "ERROR: problem running iptables" >&2; exit 1; fi
  if [[ -n "${PHPANEL_TEST_UFW_INACTIVE:-}" ]]; then echo "Status: inactive"; exit 0; fi
  printf 'Status: active\n\n8081/tcp                   ALLOW       192.0.2.20\n'
  if [[ "$*" == 'status verbose' ]]; then
    echo '8082,8083/tcp (Managers)   DENY IN     Anywhere'
  else
    echo 'Managers                   DENY        Anywhere'
  fi
fi
SH
chmod +x "$tmp/bin/ufw"

real_awk="$(command -v awk)"
cat >"$tmp/bin/awk" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$@" >>"\$PHPANEL_TEST_INSTALL_APPS_LOG"
exec "$real_awk" "\$@"
SH
chmod +x "$tmp/bin/awk"
chmod 0777 "$bundle/apps/file-manager/dist"
chmod 0666 "$bundle/apps/file-manager/dist/index.html"

if PHPANEL_INSTALL_ROOT="$install_root" \
PHPANEL_BUNDLE_ROOT="$bundle" \
PHPANEL_SERVICE_USER="$(id -un)" \
PHPANEL_SERVICE_GROUP="$(id -gn)" \
PHPANEL_SYSTEMCTL_BIN="$tmp/bin/systemctl" \
PHPANEL_UFW_BIN="$tmp/bin/ufw" \
PHPANEL_TEST_INSTALL_APPS_LOG="$log_file" \
PHPANEL_MAIL_FQDN=$'mail.example.test"\nEnvironment="INSECURE_TLS=true' \
  "$ROOT_DIR/deploy/bare-vm/install-apps.sh" 192.0.2.50 192.0.2.51 >"$tmp/out-invalid-fqdn" 2>"$tmp/err-invalid-fqdn"; then
  echo "install-apps accepted an invalid PHPANEL_MAIL_FQDN" >&2
  exit 1
fi
grep -q "PHPANEL_MAIL_FQDN must be a DNS hostname" "$tmp/err-invalid-fqdn"

mkdir -p "$install_root/opt/phpanel"
chmod 0775 "$install_root/opt/phpanel"

# Units written by earlier installers carried the signing key inline. A
# rerun must replace them with units that hold no secret.
mkdir -p "$install_root/etc/systemd/system"
for app in file-manager db-manager dns-manager webmail; do
  printf '[Service]\nEnvironment="JWT_SECRET=jwt-secret"\n' >"$install_root/etc/systemd/system/phpanel-${app}.service"
  chmod 0644 "$install_root/etc/systemd/system/phpanel-${app}.service"
done

PHPANEL_INSTALL_ROOT="$install_root" \
PHPANEL_BUNDLE_ROOT="$bundle" \
PHPANEL_SERVICE_USER="$(id -un)" \
PHPANEL_SERVICE_GROUP="$(id -gn)" \
PHPANEL_SYSTEMCTL_BIN="$tmp/bin/systemctl" \
PHPANEL_UFW_BIN="$tmp/bin/ufw" \
PHPANEL_TEST_INSTALL_APPS_LOG="$log_file" \
  "$ROOT_DIR/deploy/bare-vm/install-apps.sh" panel.example.test mail.example.test >"$tmp/out"

file_mode() {
  stat -c '%a' "$1" 2>/dev/null || stat -f '%Lp' "$1"
}

# The service user runs the apps but must not be able to replace them.
apps_dir="$install_root/opt/phpanel/apps"
[[ "$(file_mode "$install_root/opt/phpanel")" == 755 ]] || { echo "service can replace apps directory" >&2; exit 1; }
if [[ -n "$(find "$apps_dir" -perm /022)" || -n "$(find "$apps_dir" ! -perm -044)" ]]; then
  echo "staged apps have the wrong mode" >&2
  find "$apps_dir" -printf '%m %p\n' >&2
  exit 1
fi

# Unit files are world-readable and `systemctl show` prints inline
# Environment= values, so the signing key lives only in a 0640 env file.
apps_env="$install_root/etc/phpanel/apps.env"
grep -qx "JWT_SECRET=jwt-secret" "$apps_env"
if [[ "$(file_mode "$apps_env")" != "640" ]]; then
  echo "apps env holding JWT_SECRET is mode $(file_mode "$apps_env"), want 640" >&2
  exit 1
fi
if compgen -G "$apps_env.??????" >/dev/null; then
  echo "install-apps left a temporary apps env file behind" >&2
  exit 1
fi
for app in file-manager db-manager dns-manager webmail; do
  unit="$install_root/etc/systemd/system/phpanel-${app}.service"
  if grep -q "jwt-secret\|JWT_SECRET" "$unit"; then
    echo "phpanel-${app}.service still carries the JWT secret" >&2
    exit 1
  fi
  if [[ "$(file_mode "$unit")" != "644" ]]; then
    echo "phpanel-${app}.service is mode $(file_mode "$unit"), want 644" >&2
    exit 1
  fi
  if [[ "$app" != "webmail" ]]; then
    grep -qx "EnvironmentFile=$apps_env" "$unit"
  fi
done

webmail_env="$install_root/etc/phpanel/webmail.env"
grep -qx "DATABASE_URL=$database_url" "$webmail_env"
grep -qx "ENCRYPTION_KEY=$panel_key" "$webmail_env"
grep -qx "CORE_SERVICE_TOKEN=core-token" "$webmail_env"
if grep -q "$old_webmail_key" "$webmail_env"; then
  echo "webmail env kept its old standalone encryption key" >&2
  exit 1
fi
if grep -q "old-core-token" "$webmail_env"; then
  echo "webmail env kept its old core service token" >&2
  exit 1
fi
grep -qx "WEBMAIL_DATA_DIR=$custom_data" "$webmail_env"
grep -qx "PANEL_ORIGIN=https://panel.example.test" "$webmail_env"
grep -qx "TRUSTED_PROXY_CIDRS=10.0.0.0/8" "$webmail_env"
grep -qx "VAPID_PRIVATE_KEY=keep-private" "$webmail_env"
# An operator's partial VAPID setup is theirs to finish: never generate a
# pair over it.
if grep -q '^VAPID_PUBLIC_KEY=' "$webmail_env"; then
  echo "install-apps generated VAPID keys over an existing private key" >&2
  exit 1
fi
grep -qx "VAPID_SUBJECT=mailto:postmaster@panel.example.test" "$webmail_env"
if grep -q "^WEBMAIL_STORAGE_LOCALITY=" "$webmail_env"; then
  echo "webmail env should not set retired WEBMAIL_STORAGE_LOCALITY" >&2
  exit 1
fi
grep -qx "WEBMAIL_AGENT_DAV_URL=https://mail.example.test:8843" "$webmail_env"
grep -qx "WEBMAIL_AGENT_DAV_INSECURE_TLS=false" "$webmail_env"
grep -qx "WEBMAIL_AGENT_DAV_ROOT_CA_FILE=" "$webmail_env"

if [[ ! -L "$custom_data/spa" ]]; then
  echo "expected webmail data spa path to be a symlink" >&2
  exit 1
fi
expected_spa="$install_root/opt/phpanel/apps/webmail/dist"
if [[ "$(readlink "$custom_data/spa")" != "$expected_spa" ]]; then
  echo "unexpected webmail spa symlink target" >&2
  exit 1
fi

webmail_unit="$install_root/etc/systemd/system/phpanel-webmail.service"
grep -qx "WorkingDirectory=$install_root/opt/phpanel/apps/webmail" "$webmail_unit"
grep -qx "EnvironmentFile=$webmail_env" "$webmail_unit"
grep -qx 'Environment="IMAP_HOST=mail.example.test"' "$webmail_unit"
grep -qx 'Environment="SMTP_HOST=mail.example.test"' "$webmail_unit"
grep -qx 'Environment="INSECURE_TLS=false"' "$webmail_unit"
grep -qx 'Environment="MAIL_ROOT_CA_FILE="' "$webmail_unit"
# Hostname-dialed deployment: no ServerName override needed (the dial
# host already matches the cert SAN).
grep -qx 'Environment="MAIL_TLS_SERVER_NAME="' "$webmail_unit"
grep -qx "WEBMAIL_AGENT_DAV_TLS_SERVER_NAME=" "$webmail_env"
if grep -Fq '\nEnvironment=' "$webmail_unit"; then
  echo "webmail unit contains literal newline escapes" >&2
  exit 1
fi

custom_ca="/etc/phpanel/internal mail ca.pem"
PHPANEL_INSTALL_ROOT="$install_root" \
PHPANEL_BUNDLE_ROOT="$bundle" \
PHPANEL_SERVICE_USER="$(id -un)" \
PHPANEL_SERVICE_GROUP="$(id -gn)" \
PHPANEL_SYSTEMCTL_BIN="$tmp/bin/systemctl" \
PHPANEL_UFW_BIN="$tmp/bin/ufw" \
PHPANEL_TEST_INSTALL_APPS_LOG="$log_file" \
PHPANEL_DEV_INSECURE_TLS="true" \
PHPANEL_MAIL_CA_FILE="$custom_ca" \
  "$ROOT_DIR/deploy/bare-vm/install-apps.sh" panel.example.test mail.example.test >"$tmp/out-custom-tls"

grep -qx "WEBMAIL_AGENT_DAV_INSECURE_TLS=true" "$webmail_env"
grep -qx "WEBMAIL_AGENT_DAV_ROOT_CA_FILE=$custom_ca" "$webmail_env"
grep -qx 'Environment="INSECURE_TLS=true"' "$webmail_unit"
grep -Fqx "Environment=\"MAIL_ROOT_CA_FILE=$custom_ca\"" "$webmail_unit"
if grep -Fq '\nEnvironment=' "$webmail_unit"; then
  echo "webmail unit contains literal newline escapes after TLS override" >&2
  exit 1
fi

grep -qx "APP_URLS=file-manager=http://panel.example.test:8081,db-manager=http://panel.example.test:8082,dns-manager=http://panel.example.test:8083,webmail=http://panel.example.test:5177" "$install_root/etc/phpanel/env"
grep -qx "systemctl enable --now phpanel-webmail.service" "$log_file"
grep -qx "systemctl restart phpanel.service" "$log_file"
grep -qx "ufw allow 5177/tcp" "$log_file"
if grep -qx "ufw allow 8081/tcp" "$log_file"; then
  echo "install-apps reopened a port the operator scoped" >&2
  exit 1
fi
if grep -Eqx 'ufw allow 808[23]/tcp' "$log_file"; then
  echo "install-apps reopened a port covered by a ufw profile" >&2
  exit 1
fi

# IP-dialed bare-VM with PHPANEL_MAIL_FQDN: webmail dials the IP but the
# TLS ServerName is set to the FQDN so verification matches the managed
# cert's DNS SAN — full verification, no CA file, no insecure flag.
sed -i.bak 's|^WEBMAIL_AGENT_DAV_URL=.*|WEBMAIL_AGENT_DAV_URL=https://192.0.2.51:8843|' "$webmail_env"
sed -i.bak 's|^WEBMAIL_AGENT_DAV_TLS_SERVER_NAME=.*|WEBMAIL_AGENT_DAV_TLS_SERVER_NAME=|' "$webmail_env"
PHPANEL_INSTALL_ROOT="$install_root" \
PHPANEL_BUNDLE_ROOT="$bundle" \
PHPANEL_SERVICE_USER="$(id -un)" \
PHPANEL_SERVICE_GROUP="$(id -gn)" \
PHPANEL_SYSTEMCTL_BIN="$tmp/bin/systemctl" \
PHPANEL_UFW_BIN="$tmp/bin/ufw" \
PHPANEL_TEST_INSTALL_APPS_LOG="$log_file" \
PHPANEL_MAIL_FQDN="mail.example.test" \
  "$ROOT_DIR/deploy/bare-vm/install-apps.sh" 192.0.2.50 192.0.2.51 >"$tmp/out-ip-fqdn"

grep -qx 'Environment="IMAP_HOST=192.0.2.51"' "$webmail_unit"
grep -qx 'Environment="INSECURE_TLS=false"' "$webmail_unit"
grep -qx 'Environment="MAIL_TLS_SERVER_NAME=mail.example.test"' "$webmail_unit"
grep -qx "WEBMAIL_AGENT_DAV_TLS_SERVER_NAME=mail.example.test" "$webmail_env"

# A custom DAV endpoint has its own certificate identity. Rerunning the
# installer for an IP-dialed mail host must not replace that explicit
# ServerName with PHPANEL_MAIL_FQDN.
sed -i.bak 's|^WEBMAIL_AGENT_DAV_URL=.*|WEBMAIL_AGENT_DAV_URL=https://dav.other.test:9443|' "$webmail_env"
sed -i.bak 's|^WEBMAIL_AGENT_DAV_TLS_SERVER_NAME=.*|WEBMAIL_AGENT_DAV_TLS_SERVER_NAME=dav.other.test|' "$webmail_env"
PHPANEL_INSTALL_ROOT="$install_root" \
PHPANEL_BUNDLE_ROOT="$bundle" \
PHPANEL_SERVICE_USER="$(id -un)" \
PHPANEL_SERVICE_GROUP="$(id -gn)" \
PHPANEL_SYSTEMCTL_BIN="$tmp/bin/systemctl" \
PHPANEL_UFW_BIN="$tmp/bin/ufw" \
PHPANEL_TEST_INSTALL_APPS_LOG="$log_file" \
PHPANEL_MAIL_FQDN="mail.example.test" \
  "$ROOT_DIR/deploy/bare-vm/install-apps.sh" 192.0.2.50 192.0.2.51 >"$tmp/out-custom-dav"

grep -qx "WEBMAIL_AGENT_DAV_URL=https://dav.other.test:9443" "$webmail_env"
grep -qx "WEBMAIL_AGENT_DAV_TLS_SERVER_NAME=dav.other.test" "$webmail_env"

# The URL form of an IPv6 DAV address needs brackets even though the
# IMAP/SMTP host variables use the bare address. Repair the unbracketed
# value written by the buggy installer as well as creating it correctly.
sed -i.bak 's|^WEBMAIL_AGENT_DAV_URL=.*|WEBMAIL_AGENT_DAV_URL=https://2001:db8::51:8843|' "$webmail_env"
sed -i.bak 's|^WEBMAIL_AGENT_DAV_TLS_SERVER_NAME=.*|WEBMAIL_AGENT_DAV_TLS_SERVER_NAME=|' "$webmail_env"
PHPANEL_INSTALL_ROOT="$install_root" \
PHPANEL_BUNDLE_ROOT="$bundle" \
PHPANEL_SERVICE_USER="$(id -un)" \
PHPANEL_SERVICE_GROUP="$(id -gn)" \
PHPANEL_SYSTEMCTL_BIN="$tmp/bin/systemctl" \
PHPANEL_UFW_BIN="$tmp/bin/ufw" \
PHPANEL_TEST_INSTALL_APPS_LOG="$log_file" \
PHPANEL_MAIL_FQDN="mail.example.test" \
  "$ROOT_DIR/deploy/bare-vm/install-apps.sh" panel.example.test 2001:db8::51 >"$tmp/out-ipv6"

grep -qx 'Environment="IMAP_HOST=2001:db8::51"' "$webmail_unit"
grep -qx "WEBMAIL_AGENT_DAV_URL=https://\[2001:db8::51\]:8843" "$webmail_env"
grep -qx "WEBMAIL_AGENT_DAV_TLS_SERVER_NAME=mail.example.test" "$webmail_env"

# Behind the TLS overlay deploy/panel-https/install.sh has closed the app
# ports and moved APP_URLS to its https subdomains; an upgrade rerun must
# neither reopen the ports nor put the plain-HTTP app URLs back.
mkdir -p "$install_root/etc/nginx/sites-enabled"
: >"$install_root/etc/nginx/sites-enabled/phpanel"
https_app_urls="APP_URLS=file-manager=https://files.example.test,db-manager=https://db.example.test,dns-manager=https://dns.example.test,webmail=https://webmail.example.test"
grep -v '^APP_URLS=' "$install_root/etc/phpanel/env" >"$tmp/env.overlay"
printf '%s\n' "$https_app_urls" >>"$tmp/env.overlay"
cat "$tmp/env.overlay" >"$install_root/etc/phpanel/env"
: >"$log_file"
PHPANEL_INSTALL_ROOT="$install_root" \
PHPANEL_BUNDLE_ROOT="$bundle" \
PHPANEL_SERVICE_USER="$(id -un)" \
PHPANEL_SERVICE_GROUP="$(id -gn)" \
PHPANEL_SYSTEMCTL_BIN="$tmp/bin/systemctl" \
PHPANEL_UFW_BIN="$tmp/bin/ufw" \
PHPANEL_TEST_INSTALL_APPS_LOG="$log_file" \
  "$ROOT_DIR/deploy/bare-vm/install-apps.sh" panel.example.test mail.example.test >"$tmp/out-overlay"
if grep -q '^ufw allow' "$log_file"; then
  echo "install-apps reopened app ports behind the TLS overlay" >&2
  exit 1
fi
if ! grep -qxF "$https_app_urls" "$install_root/etc/phpanel/env"; then
  echo "install-apps replaced the overlay's https APP_URLS" >&2
  exit 1
fi
grep -qx "systemctl enable --now phpanel-webmail.service" "$log_file"

# Fresh install: Web Push works out of the box. The key pair comes from
# the webmail binary, the contact from PHPANEL_ADMIN_EMAIL, and a rerun
# never rotates the keys browsers subscribed with.
fresh_root="$tmp/fresh-root"
mkdir -p "$fresh_root/etc/phpanel"
cp "$install_root/etc/phpanel/env" "$fresh_root/etc/phpanel/env"
run_fresh() {
  PHPANEL_INSTALL_ROOT="$fresh_root" \
  PHPANEL_BUNDLE_ROOT="$bundle" \
  PHPANEL_SERVICE_USER="$(id -un)" \
  PHPANEL_SERVICE_GROUP="$(id -gn)" \
  PHPANEL_SYSTEMCTL_BIN="$tmp/bin/systemctl" \
  PHPANEL_UFW_BIN="${PHPANEL_TEST_UFW_BIN:-$tmp/bin/ufw}" \
  PHPANEL_TEST_INSTALL_APPS_LOG="$log_file" \
  PHPANEL_ADMIN_EMAIL="ops@example.com" \
  PATH="$tmp/bin:$PATH" \
    "$ROOT_DIR/deploy/bare-vm/install-apps.sh" panel.example.test mail.example.test >"$tmp/out-fresh"
}
fresh_env="$fresh_root/etc/phpanel/webmail.env"
printf 'PANEL_ORIGIN=https://panel.example.com\n' >"$fresh_env"
cp "$fresh_env" "$tmp/webmail-before"
if PHPANEL_TEST_PARTIAL_VAPID=1 run_fresh; then
  echo "install-apps accepted incomplete generated VAPID settings" >&2
  exit 1
fi
if ! cmp -s "$fresh_env" "$tmp/webmail-before"; then
  echo "failed VAPID generation partially replaced webmail settings" >&2
  exit 1
fi
if compgen -G "$fresh_env.??????" >/dev/null; then
  echo "failed VAPID generation left a secret-bearing temporary file" >&2
  exit 1
fi
run_fresh
fresh_env="$fresh_root/etc/phpanel/webmail.env"
grep -qx "VAPID_PRIVATE_KEY=private2" "$fresh_env"
grep -qx "VAPID_PUBLIC_KEY=public2" "$fresh_env"
grep -qx "VAPID_KEY_ID=key2" "$fresh_env"
if grep -qF 'private2' "$log_file"; then
  echo "VAPID private key appeared in command arguments" >&2
  exit 1
fi
grep -qx "VAPID_SUBJECT=mailto:ops@example.com" "$fresh_env"
mode="$(stat -c '%a' "$fresh_env" 2>/dev/null || stat -f '%Lp' "$fresh_env")"
if [[ "$mode" != "640" ]]; then
  echo "webmail env holding the VAPID private key is mode $mode, want 640" >&2
  exit 1
fi
run_fresh
grep -qx "VAPID_PRIVATE_KEY=private2" "$fresh_env"
grep -qx "VAPID_PUBLIC_KEY=public2" "$fresh_env"
grep -qx "VAPID_KEY_ID=key2" "$fresh_env"

# A partial upgrade must not publish a new shared signing key while an
# installed app keeps its old process or a unit with the old key inline.
fresh_apps_env="$fresh_root/etc/phpanel/apps.env"
grep -v '^JWT_SECRET=' "$fresh_root/etc/phpanel/env" >"$tmp/panel-rotated"
printf 'JWT_SECRET=rotated-test-jwt\n' >>"$tmp/panel-rotated"
cat "$tmp/panel-rotated" >"$fresh_root/etc/phpanel/env"
for layout in current legacy; do
  for app in file-manager db-manager dns-manager webmail; do
    unit="$fresh_root/etc/systemd/system/phpanel-${app}.service"
    cp "$unit" "$tmp/unit-before"
    if [[ "$layout" == "legacy" ]]; then
      printf '[Service]\nEnvironment="JWT_SECRET=jwt-secret"\n' >"$unit"
    fi
    for artifact in "$app" dist; do
      mv "$bundle/apps/$app/$artifact" "$tmp/missing-artifact"
      cp -R "$fresh_root/etc" "$tmp/etc-before"
      : >"$log_file"
      if run_fresh 2>"$tmp/err-incomplete"; then
        echo "install-apps accepted missing $app/$artifact with an installed $layout unit" >&2
        exit 1
      fi
      if ! grep -Fq "$app missing binary or dist/" "$tmp/err-incomplete"; then
        echo "install-apps did not identify the incomplete $app bundle" >&2
        exit 1
      fi
      if ! diff -qr "$tmp/etc-before" "$fresh_root/etc" >/dev/null; then
        echo "incomplete bundle changed configuration before failing" >&2
        exit 1
      fi
      if [[ -s "$log_file" ]]; then
        echo "incomplete bundle changed services before failing" >&2
        exit 1
      fi
      rm -rf "$tmp/etc-before"
      mv "$tmp/missing-artifact" "$bundle/apps/$app/$artifact"
    done
    cp "$tmp/unit-before" "$unit"
  done
done

# With the complete bundle, rotation replaces the protected copy and
# restarts every app that reads it. No signing key belongs in a unit.
: >"$log_file"
run_fresh
grep -qx 'JWT_SECRET=rotated-test-jwt' "$fresh_apps_env"
if [[ "$(file_mode "$fresh_apps_env")" != "640" ]]; then
  echo "rotated apps env lost its protected permissions" >&2
  exit 1
fi
for app in file-manager db-manager dns-manager webmail; do
  unit="$fresh_root/etc/systemd/system/phpanel-${app}.service"
  if grep -q 'JWT_SECRET' "$unit"; then
    echo "rotation left a signing key in the $app unit" >&2
    exit 1
  fi
  if [[ "$app" != "webmail" ]]; then
    grep -qx "EnvironmentFile=$fresh_apps_env" "$unit"
    awk -v unit="phpanel-${app}.service" '
      $0 == "systemctl stop " unit { stopped = 1 }
      $0 == "systemctl enable --now " unit && stopped { started = 1 }
      END { exit !started }
    ' "$log_file"
  fi
done

# Shared credentials must match the effective panel environment, including
# quoted values and the final assignment in the operator file.
cat >"$fresh_root/etc/phpanel/operator.env" <<EOF
JWT_SECRET=ignored
JWT_SECRET='operator-\$literal'
DATABASE_URL="postgres://db.example.test/panel?sslmode=require&connect_timeout=5"
ENCRYPTION_KEY='$old_webmail_key'
ENCRYPTION_KEY_PREVIOUS='$panel_key'
CORE_SERVICE_TOKEN='operator token'
EOF
cp "$fresh_root/etc/phpanel/operator.env" "$tmp/operator-before"
run_fresh
grep -qxF "JWT_SECRET=operator-\$literal" "$fresh_apps_env"
grep -qxF 'DATABASE_URL=postgres://db.example.test/panel?sslmode=require&connect_timeout=5' "$fresh_env"
grep -qxF "ENCRYPTION_KEY=$old_webmail_key" "$fresh_env"
grep -qxF "ENCRYPTION_KEY_PREVIOUS=$panel_key" "$fresh_env" || {
  echo "webmail lost the panel's previous encryption key" >&2
  exit 1
}
grep -qxF 'CORE_SERVICE_TOKEN=operator token' "$fresh_env"
cmp -s "$fresh_root/etc/phpanel/operator.env" "$tmp/operator-before"

: >"$log_file"
if PHPANEL_TEST_UFW_BROKEN=1 run_fresh 2>"$tmp/ufw-error"; then
  echo "install-apps accepted an unreadable ruleset" >&2
  exit 1
fi
grep -q 'ufw' "$tmp/ufw-error"
if PHPANEL_TEST_UFW_BROKEN=partial run_fresh 2>"$tmp/ufw-error"; then
  echo "install-apps trusted incomplete status from a failed ufw probe" >&2
  exit 1
fi
grep -q 'ufw' "$tmp/ufw-error"
# A host may use another firewall. The upgrade must still finish there.
: >"$log_file"
PHPANEL_TEST_UFW_INACTIVE=1 run_fresh || {
  echo "install-apps stopped on a host where ufw is inactive" >&2
  exit 1
}
grep -q 'restart phpanel.service' "$log_file"
PHPANEL_TEST_UFW_BIN="$tmp/bin/no-ufw" run_fresh || {
  echo "install-apps stopped on a host without ufw" >&2
  exit 1
}
mkdir -p "$fresh_root/opt/csm"
touch "$fresh_root/opt/csm/csm"
chmod +x "$fresh_root/opt/csm/csm"
printf 'TRUSTED_PROXY_CIDRS=\n' >>"$fresh_env"
PHPANEL_TEST_UFW_INACTIVE=1 run_fresh
grep -qx 'TRUSTED_PROXY_CIDRS=' "$fresh_env"
if grep -q '^ufw allow ' "$log_file"; then
  echo "install-apps added rules to an inactive firewall" >&2
  exit 1
fi

# An explicit empty token still overrides the base file in systemd.
# Generating a replacement only in the base file would leave it unused.
printf 'CORE_SERVICE_TOKEN=\n' >>"$fresh_root/etc/phpanel/operator.env"
cp "$fresh_env" "$tmp/webmail-before-empty"
cp "$fresh_root/etc/phpanel/env" "$tmp/panel-before-empty"
cp "$fresh_apps_env" "$tmp/apps-before-empty"
: >"$log_file"
if run_fresh >"$tmp/out-empty" 2>"$tmp/err-empty"; then
  echo "install-apps accepted an empty operator service token" >&2
  exit 1
fi
cmp -s "$fresh_env" "$tmp/webmail-before-empty"
cmp -s "$fresh_root/etc/phpanel/env" "$tmp/panel-before-empty"
cmp -s "$fresh_apps_env" "$tmp/apps-before-empty"
if grep -Eq '^(systemctl|ufw) ' "$log_file"; then
  echo "empty operator token changed services or firewall" >&2
  exit 1
fi

printf 'install-apps webmail env tests passed\n'
