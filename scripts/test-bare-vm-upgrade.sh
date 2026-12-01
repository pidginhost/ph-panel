#!/usr/bin/env bash
# Runs deploy/bare-vm/upgrade.sh against a staged host: the registry, systemd,
# PostgreSQL and the bundle's installers are stubs that log what they were
# asked to do. Pins the upgrade order, the gates and every rollback path.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
UPGRADE="${UPGRADE_UNDER_TEST:-$ROOT_DIR/deploy/bare-vm/upgrade.sh}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
bin="$tmp/bin"
reg="$tmp/registry"
mkdir -p "$bin" "$reg"
REGISTRY=https://git.example.invalid/api/v4/projects/837/packages/generic/phpanel
TOKEN=deploy-token-secret-value
OLD=aaaaaaaaaaaa-bbbbbbbbbbbb

fail() {
  echo "bare-vm upgrade: $*" >&2
  echo "--- output ---" >&2
  cat "$tmp/out" >&2 2>/dev/null || true
  echo "--- log ---" >&2
  cat "$tmp/log" >&2 2>/dev/null || true
  exit 1
}

# --- stubs -------------------------------------------------------------
cat >"$bin/curl" <<SH
#!/usr/bin/env bash
printf 'curl %s\n' "\$*" >>"\$TEST_LOG"
out=""; prev=""; url=""; headers=""; status=200
for a in "\$@"; do
  [ "\$prev" = "-o" ] && out="\$a"
  [ "\$prev" = "-D" ] && headers="\$a"
  if [ "\$prev" = "--config" ]; then url="\$(sed -n 's/^url = "\(.*\)"$/\1/p' "\$a")"; fi
  if [ "\$prev" = "-H" ]; then case "\$a" in @*) cat "\${a#@}" >>"\$TEST_HEADERS" ;; esac; fi
  case "\$a" in http*) url="\$a" ;; esac
  prev="\$a"
done
case "\$url" in
  $REGISTRY/*)
    src="\$TEST_REGISTRY/\${url#$REGISTRY/}"
    [ -f "\$src" ] || exit 22
    if [ "\${REGISTRY_REDIRECT:-0}" = 1 ]; then
      [ -z "\$headers" ] || printf 'HTTP/1.1 302 Found\r\nLocation: https://objects.example.invalid/%s\r\n\r\n' "\${url#$REGISTRY/}" >"\$headers"
      [ -z "\$out" ] || printf redirect >"\$out"
      case " \$* " in *' --write-out '*) printf 302 ;; esac
      exit 0
    fi
    if [ -n "\$out" ]; then cp "\$src" "\$out"; else cat "\$src"; fi
    [ -z "\$headers" ] || printf 'HTTP/1.1 200 OK\r\n\r\n' >"\$headers"
    case " \$* " in *' --write-out '*) printf %s "\$status" ;; esac ;;
  https://objects.example.invalid/*)
    case " \$* " in *' -H '*) exit 95 ;; esac
    cp "\$TEST_REGISTRY/\${url#https://objects.example.invalid/}" "\$out" ;;
  http://127.0.0.1:7980/api/health)
    [ "\${HEALTH_ALWAYS_FAIL:-0}" = 0 ] || exit 22
    [ "\${HEALTH_OK:-1}" = 1 ] || [ "\$(cat "\$TEST_STATE/schema")" = 179 ] || exit 22 ;;
  https://node.example.invalid:9100/metrics)
    for flag in --cacert --cert --key --resolve --noproxy; do
      case " \$* " in *" \$flag "*) ;; *) exit 96 ;; esac
    done
    case " \$* " in *' -k '*|*' --insecure '*) exit 96 ;; esac
    [ "\${METRICS_ALWAYS_FAIL:-0}" = 0 ] || exit 22
    [ "\${METRICS_OK:-1}" = 1 ] || grep -q '^old ' "\$PHPANEL_INSTALL_ROOT/var/lib/phpanel/bin/phpanel-agent" || exit 22 ;;
  http://127.0.0.1:9100/metrics) exit 22 ;;
  *) echo "unexpected url \$url" >&2; exit 97 ;;
esac
SH
cat >"$bin/systemctl" <<'SH'
#!/usr/bin/env bash
printf 'systemctl %s\n' "$*" >>"$TEST_LOG"
case "$1" in
  is-active) [ "${UNITS_ACTIVE:-1}" = 1 ] || exit 1 ;;
  stop)
    [ "${STOP_EXIT:-0}" = 0 ] || exit 1 ;;
  start) [ "${START_EXIT:-0}" = 0 ] || exit 1 ;;
  restart)
    if [ "${RESTART_FAIL_ONCE:-0}" = 1 ] && [ ! -e "$TEST_STATE/restart-failed" ]; then
      touch "$TEST_STATE/restart-failed"
      exit 1
    fi
    if [ "${AUTO_ROLLBACK:-0}" = 1 ] && [ -f "$PHPANEL_INSTALL_ROOT/var/lib/phpanel/bin/phpanel-agent.prev" ]; then
      mv "$PHPANEL_INSTALL_ROOT/var/lib/phpanel/bin/phpanel-agent.prev" "$PHPANEL_INSTALL_ROOT/var/lib/phpanel/bin/phpanel-agent"
    fi ;;
  show)
    # A crashlooping agent gains an automatic restart between any two reads.
    n="$(cat "$TEST_STATE/nrestarts" 2>/dev/null || echo 0)"
    if [ "${AGENT_CRASHLOOP:-0}" = 1 ] && ! grep -q '^old ' "$PHPANEL_INSTALL_ROOT/var/lib/phpanel/bin/phpanel-agent"; then
      n=$((n + 1))
      echo "$n" >"$TEST_STATE/nrestarts"
    fi
    echo "$n" ;;
esac
exit 0
SH
cat >"$bin/sudo" <<'SH'
#!/usr/bin/env bash
printf 'sudo %s\n' "$*" >>"$TEST_LOG"
[ "$1" = -u ] && shift 2
case "$1" in
  pg_dump) [ "${PG_DUMP_EXIT:-0}" = 0 ] || exit 1; printf 'dump schema=%s\n' "$(cat "$TEST_STATE/schema")" ;;
  pg_restore) [ "${RESTORE_EXIT:-0}" = 0 ] || exit 1; sed -n 's/^dump schema=//p' >"$TEST_STATE/schema" ;;
  psql) printf '%s|f\n' "$(cat "$TEST_STATE/schema")" ;;
esac
exit 0
SH
cat >"$bin/openssl" <<'SH'
#!/usr/bin/env bash
printf 'X509v3 Subject Alternative Name:\n    DNS:node.example.invalid\n'
SH
# macOS has no util-linux flock. fcntl locks the inherited open description,
# so this shim exercises the same lock lifetime as flock on Linux.
if ! command -v flock >/dev/null 2>&1; then
  cat >"$bin/flock" <<'SH'
#!/usr/bin/env python3
import fcntl, sys
try:
    fcntl.flock(int(sys.argv[-1]), fcntl.LOCK_EX | fcntl.LOCK_NB)
except BlockingIOError:
    sys.exit(1)
SH
fi
real_install="$(command -v install)"
cat >"$bin/install" <<SH
#!/usr/bin/env bash
if [ "\${COPY_FAIL_ONCE:-0}" = 1 ] && [[ "\$*" == *phpanel-agent-tool* ]] && [ ! -e "\$TEST_STATE/copy-failed" ]; then
  touch "\$TEST_STATE/copy-failed"
  exit 1
fi
exec "$real_install" "\$@"
SH
real_rm="$(command -v rm)"
cat >"$bin/rm" <<SH
#!/usr/bin/env bash
args=()
failed=0
signal=0
for arg in "\$@"; do
  if [[ "\${CLEAR_INFLIGHT_FAIL:-0}" = 1 && "\$arg" == */phpanel-upgrade/inflight ]]; then
    failed=1
  else
    args+=("\$arg")
    if [[ "\${FINALIZE_SIGNAL:-0}" = 1 && "\$arg" == */phpanel-upgrade/inflight ]]; then signal=1; fi
  fi
done
"$real_rm" "\${args[@]}" || exit 1
if [[ "\$signal" = 1 ]]; then kill -TERM "\$PPID"; fi
exit "\$failed"
SH
printf '#!/usr/bin/env bash\nexit 0\n' >"$bin/sleep"
chmod +x "$bin"/*

# --- fixtures ----------------------------------------------------------
# make_bundle <ref> <build-id> <schema> publishes a bundle the way
# scripts/publish-deploy-bundle.sh does: an immutable build-N version plus a
# <ref>/BUILD-INFO pointer naming it.
pkg_n=0
make_bundle() {
  local ref="$1" id="$2" schema="$3" b="$tmp/build/phpanel-deploy"
  pkg_n=$((pkg_n + 1))
  PKG="build-$pkg_n"
  rm -rf "$tmp/build"
  mkdir -p "$b/deploy/bare-vm" "$b/agent" "$reg/$ref" "$reg/$PKG"
  printf 'BUILD_ID=%s\nPANEL_COMMIT=x\nAGENT_COMMIT=y\nVERSION=0.0.0+git1\nSCHEMA_VERSION=%s\nPIPELINE_ID=1\nPACKAGE_VERSION=%s\n' \
    "$id" "$schema" "$PKG" >"$b/BUILD-INFO"
  cat >"$b/deploy/bare-vm/install.sh" <<SH
#!/usr/bin/env bash
printf 'install.sh %s\n' "\$*" >>"\$TEST_LOG"
[ "\${INSTALL_EXIT:-0}" = 0 ] || exit 1
echo "$id" >"\$PHPANEL_INSTALL_ROOT/opt/phpanel/bin/phpanel"
echo "$schema" >"\$TEST_STATE/schema"
echo new >"\$PHPANEL_INSTALL_ROOT/etc/systemd/system/phpanel.service"
echo new >"\$PHPANEL_INSTALL_ROOT/usr/local/sbin/phpanelctl"
if [ "\${INTERRUPT_INSTALL:-0}" = 1 ]; then kill -TERM "\$PPID"; exit 1; fi
SH
  cat >"$b/deploy/bare-vm/install-apps.sh" <<'SH'
#!/usr/bin/env bash
printf 'install-apps.sh %s\n' "$*" >>"$TEST_LOG"
if [ "${CHECK_MAIL_SETTINGS:-0}" = 1 ]; then
  [ "${PHPANEL_MAIL_CA_FILE:-}" = /etc/phpanel/mail-ca.crt ] || exit 1
  [ "${PHPANEL_MAIL_FQDN:-}" = mail.example.invalid ] || exit 1
  [ "${PHPANEL_DEV_INSECURE_TLS:-}" = false ] || exit 1
fi
SH
  for name in phpanel-agent phpanel-agent-tool phpanel-cgexec; do
    # The fixture reads these variables at runtime.
    # shellcheck disable=SC2016
    printf '#!/usr/bin/env bash\n# %s %s\n[ "$1" != --self-test ] || exit "${SELF_TEST_EXIT:-0}"\n' "$name" "$id" \
      >"$b/agent/$name-linux-amd64"
  done
  chmod +x "$b"/deploy/bare-vm/*.sh "$b"/agent/*
  tar -czf "$reg/$PKG/phpanel-deploy.tar.gz" -C "$tmp/build" phpanel-deploy
  (cd "$reg/$PKG" && sha256sum phpanel-deploy.tar.gz >phpanel-deploy.tar.gz.sha256)
  cp "$b/BUILD-INFO" "$reg/$PKG/BUILD-INFO"
  cp "$b/BUILD-INFO" "$reg/$ref/BUILD-INFO"
}

# setup <role> stages a host already running build $OLD at schema 179.
setup() {
  root="$tmp/root-$RANDOM$RANDOM"
  state="$tmp/state-$RANDOM$RANDOM"
  mkdir -p "$root/etc/phpanel" "$root/opt/phpanel/bin" "$root/var/lib/phpanel/bin" \
    "$root/var/lib/phpanel-upgrade" "$state" "$root/etc/systemd/system" "$root/usr/local/sbin" "$root/etc/phpanel/certs"
  echo old-unit >"$root/etc/systemd/system/phpanel.service"
  echo old-wrapper >"$root/usr/local/sbin/phpanelctl"
  for file in agent-cert.pem agent-key.pem ca-cert.pem; do : >"$root/etc/phpanel/certs/$file"; done
  echo 179 >"$state/schema"
  echo "$OLD" >"$root/var/lib/phpanel-upgrade/current"
  echo old >"$root/opt/phpanel/bin/phpanel"
  echo 'DATABASE_URL=postgres://phpanel:pw@127.0.0.1:5432/phpanel?sslmode=disable' >"$root/etc/phpanel/env"
  printf '%s' "$TOKEN" >"$root/etc/phpanel/deploy-token"
  for name in phpanel-agent phpanel-agent-tool phpanel-cgexec; do echo "old $name" >"$root/var/lib/phpanel/bin/$name"; done
  cat >"$root/etc/phpanel/upgrade.conf" <<EOF
ROLE=$1
REGISTRY_URL=$REGISTRY
TOKEN_FILE=/etc/phpanel/deploy-token
INSTALL_PUBLIC_URL=http://panel.example.invalid:7980
APPS_HOST=panel.example.invalid
MAIL_HOST=node.example.invalid
EOF
  : >"$tmp/log"
  : >"$tmp/headers"
}

run() {
  : >"$tmp/log"
  env PATH="$bin:$PATH" PHPANEL_INSTALL_ROOT="$root" TEST_LOG="$tmp/log" TEST_HEADERS="$tmp/headers" \
    TEST_REGISTRY="$reg" TEST_STATE="$state" "$@" >"$tmp/out" 2>&1
}

line_of() { grep -nF -m1 "$1" "$tmp/log" | cut -d: -f1; }
current() { cat "$root/var/lib/phpanel-upgrade/current"; }

# --- panel role ----------------------------------------------------------
NEW=111111111111-222222222222
make_bundle main "$NEW" 180

setup panel
run bash "$UPGRADE" upgrade || fail "panel happy path exited $?"
stop="$(line_of 'systemctl stop phpanel-webmail')"
dump="$(line_of 'sudo -u postgres pg_dump')"
inst="$(line_of 'install.sh http://panel.example.invalid:7980')"
apps="$(line_of 'install-apps.sh panel.example.invalid node.example.invalid')"
[ -n "$stop" ] && [ -n "$dump" ] && [ -n "$inst" ] && [ -n "$apps" ] || fail "panel steps missing"
[ "$stop" -lt "$dump" ] && [ "$dump" -lt "$inst" ] && [ "$inst" -lt "$apps" ] || fail "panel steps out of order"
[ "$(current)" = "$NEW" ] || fail "current not moved to the new build"
[ "$(cat "$state/schema")" = 180 ] || fail "migrations did not run"
ls "$root"/var/lib/phpanel-upgrade/backups/*/panel.dump >/dev/null 2>&1 || fail "no database dump kept"
if grep -v '^curl' "$tmp/log" | grep -qF "$TOKEN" || grep '^curl' "$tmp/log" | grep -qF "$TOKEN"; then
  fail "the deploy token appears on a command line"
fi
grep -qxF "Deploy-Token: $TOKEN" "$tmp/headers" || fail "the deploy token is not sent as a header"

# rollback restores the previous build and its schema.
run bash "$UPGRADE" rollback || fail "rollback exited $?"
[ "$(current)" = "$OLD" ] || fail "rollback did not restore the build id"
[ "$(cat "$root/opt/phpanel/bin/phpanel")" = old ] || fail "rollback did not restore /opt/phpanel"
[ "$(cat "$state/schema")" = 179 ] || fail "rollback did not restore the database"

setup panel
cp "$reg/$PKG/phpanel-deploy.tar.gz.sha256" "$tmp/good.sha"
echo "0000000000000000000000000000000000000000000000000000000000000000  phpanel-deploy.tar.gz" \
  >"$reg/$PKG/phpanel-deploy.tar.gz.sha256"
if run bash "$UPGRADE" upgrade; then fail "a checksum mismatch was accepted"; fi
! grep -q '^systemctl stop' "$tmp/log" || fail "a checksum mismatch stopped services"
[ "$(current)" = "$OLD" ] || fail "a checksum mismatch moved current"
cp "$tmp/good.sha" "$reg/$PKG/phpanel-deploy.tar.gz.sha256"

setup panel
cp "$reg/main/BUILD-INFO" "$tmp/good-pointer"
grep -v '^PACKAGE_VERSION=' "$tmp/good-pointer" >"$reg/main/BUILD-INFO"
if run bash "$UPGRADE" upgrade; then fail "a pointer without PACKAGE_VERSION was accepted"; fi
! grep -q '^systemctl stop' "$tmp/log" || fail "a pointer without PACKAGE_VERSION stopped services"
cp "$tmp/good-pointer" "$reg/main/BUILD-INFO"

setup panel
status=0; run env PG_DUMP_EXIT=1 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 1 ] || fail "a failed dump exited $status, want 1"
! grep -q '^install.sh' "$tmp/log" || fail "the installer ran without a dump"
grep -q '^systemctl start phpanel' "$tmp/log" || fail "a failed dump left the panel stopped"
[ "$(current)" = "$OLD" ] || fail "a failed dump moved current"

setup panel
status=0; run env HEALTH_OK=0 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 2 ] || fail "a failed gate exited $status, want 2"
grep -q 'pg_restore' "$tmp/log" || fail "a failed gate did not restore the database"
[ "$(cat "$state/schema")" = 179 ] || fail "a failed gate left the new schema"
[ "$(cat "$root/opt/phpanel/bin/phpanel")" = old ] || fail "a failed gate left the new binaries"
grep -q '^systemctl start phpanel' "$tmp/log" || fail "a failed gate left the panel stopped"
[ "$(current)" = "$OLD" ] || fail "a failed gate moved current"

setup panel
status=0; run env INSTALL_EXIT=1 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 2 ] || fail "a failed installer exited $status, want 2"
grep -q 'pg_restore' "$tmp/log" || fail "a failed installer did not restore the database"

setup panel
exec 9>"$root/var/lib/phpanel-upgrade/lock"
PATH="$bin:$PATH" flock -n 9
status=0; run bash "$UPGRADE" upgrade || status=$?
[ "$status" = 75 ] || fail "a held lock exited $status, want 75"
! grep -q '^curl' "$tmp/log" || fail "a held lock still downloaded"
exec 9>&-
run bash "$UPGRADE" upgrade || fail "a released lock blocked the upgrade"

setup panel
status=0; run bash "$UPGRADE" check || status=$?
[ "$status" = 10 ] || fail "check with a newer build exited $status, want 10"
grep -q "installed=$OLD available=$NEW" "$tmp/out" || fail "check does not name both builds"
echo "$NEW" >"$root/var/lib/phpanel-upgrade/current"
run bash "$UPGRADE" check || fail "check with the same build did not exit 0"

setup panel
for i in 1 2 3 4; do
  make_bundle main "33333333333$i-444444444444" 180
  run bash "$UPGRADE" upgrade || fail "upgrade $i failed"
done
[ "$(find "$root/var/lib/phpanel-upgrade/releases" -mindepth 1 -maxdepth 1 -type d | wc -l | tr -d ' ')" = 3 ] || \
  fail "did not keep exactly three releases"
[ "$(find "$root/var/lib/phpanel-upgrade/backups" -mindepth 1 -maxdepth 1 -type d | wc -l | tr -d ' ')" = 3 ] || \
  fail "did not keep exactly three backups"

setup panel
status=0; run bash "$UPGRADE" upgrade --ref 'main;rm' || status=$?
[ "$status" = 1 ] || fail "an unsafe --ref was accepted"

# --- node role -----------------------------------------------------------
make_bundle main "$NEW" 180

setup node
run bash "$UPGRADE" upgrade || fail "node happy path exited $?"
grep -q "phpanel-agent $NEW" "$root/var/lib/phpanel/bin/phpanel-agent" || fail "node agent not replaced"
grep -q "phpanel-cgexec $NEW" "$root/var/lib/phpanel/bin/phpanel-cgexec" || fail "node cgexec not replaced"
[ "$(cat "$root/var/lib/phpanel/bin/phpanel-agent.prev")" = "old phpanel-agent" ] || fail "no .prev copy for the rollback unit"
grep -q '^systemctl restart phpanel-agent' "$tmp/log" || fail "node agent not restarted"
[ "$(current)" = "$NEW" ] || fail "node current not moved"
! grep -q 'pg_dump' "$tmp/log" || fail "the node role touched the panel database"

setup node
status=0; run env SELF_TEST_EXIT=1 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 1 ] || fail "a failed self-test exited $status, want 1"
[ "$(cat "$root/var/lib/phpanel/bin/phpanel-agent")" = "old phpanel-agent" ] || fail "a failed self-test swapped binaries"
! grep -q '^systemctl restart' "$tmp/log" || fail "a failed self-test restarted the agent"

setup node
status=0; run env METRICS_OK=0 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 2 ] || fail "a failed node gate exited $status, want 2"
for name in phpanel-agent phpanel-agent-tool phpanel-cgexec; do
  [ "$(cat "$root/var/lib/phpanel/bin/$name")" = "old $name" ] || fail "a failed node gate left the new $name"
done
[ "$(current)" = "$OLD" ] || fail "a failed node gate moved current"

setup node
status=0; run env AGENT_CRASHLOOP=1 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 2 ] || fail "a crashlooping agent exited $status, want 2"

setup panel
cat >"$root/etc/phpanel/webmail.env" <<'EOF'
WEBMAIL_AGENT_DAV_ROOT_CA_FILE=/etc/phpanel/mail-ca.crt
WEBMAIL_AGENT_DAV_TLS_SERVER_NAME=mail.example.invalid
WEBMAIL_AGENT_DAV_INSECURE_TLS=false
EOF
run env CHECK_MAIL_SETTINGS=1 bash "$UPGRADE" upgrade || fail "upgrade lost mail TLS settings"

setup panel
run env REGISTRY_REDIRECT=1 bash "$UPGRADE" upgrade || fail "object-storage redirect failed"
[ "$(current)" = "$NEW" ] || fail "redirect did not install the new build"

setup panel
cp "$reg/main/BUILD-INFO" "$tmp/pointer"
sed 's/SCHEMA_VERSION=180/SCHEMA_VERSION=181/' "$tmp/pointer" >"$reg/main/BUILD-INFO"
status=0; run bash "$UPGRADE" upgrade || status=$?
[ "$status" = 1 ] || fail "mismatched metadata returned $status instead of 1"
! grep -q '^systemctl stop' "$tmp/log" || fail "mismatched metadata stopped services"
cp "$tmp/pointer" "$reg/main/BUILD-INFO"

setup panel
cp "$reg/$PKG/phpanel-deploy.tar.gz.sha256" "$tmp/checksum"
(cd "$reg/$PKG" && sha256sum BUILD-INFO) >"$reg/$PKG/phpanel-deploy.tar.gz.sha256"
status=0; run bash "$UPGRADE" upgrade || status=$?
[ "$status" = 1 ] || fail "checksum of a different file was accepted"
! grep -q '^systemctl stop' "$tmp/log" || fail "wrong checksum target stopped services"
cp "$tmp/checksum" "$reg/$PKG/phpanel-deploy.tar.gz.sha256"

setup panel
printf 'DATABASE_URL=postgres://phpanel:fixture@db.example.invalid:5432/phpanel\n' >"$root/etc/phpanel/env"
status=0; run bash "$UPGRADE" upgrade || status=$?
[ "$status" = 1 ] || fail "unsupported database target was accepted"
! grep -q '^systemctl stop' "$tmp/log" || fail "unsupported database target stopped services"

# --- recovery and confidentiality ---------------------------------------
setup panel
run bash "$UPGRADE" upgrade || fail "permission fixture failed"
private="$root/var/lib/phpanel-upgrade"
mode="$(stat -c %a "$private" 2>/dev/null || stat -f %Lp "$private")"
[ "$mode" = 700 ] || fail "upgrade state is readable by other users ($mode)"
run bash "$UPGRADE" rollback || fail "service snapshot rollback failed"
[ "$(cat "$root/etc/systemd/system/phpanel.service")" = old-unit ] || fail "rollback left the new systemd unit"
[ "$(cat "$root/usr/local/sbin/phpanelctl")" = old-wrapper ] || fail "rollback left the new CLI wrapper"
echo 181 >"$state/schema"
if run bash "$UPGRADE" rollback; then fail "a consumed backup was restored twice"; fi
[ "$(cat "$state/schema")" = 181 ] || fail "repeated rollback erased subsequent writes"

setup panel
run env PG_DUMP_EXIT=1 bash "$UPGRADE" upgrade && fail "dump failure accepted"
if run bash "$UPGRADE" rollback; then fail "an incomplete backup was accepted"; fi
! grep -q '^systemctl stop' "$tmp/log" || fail "incomplete rollback stopped services"
[ "$(cat "$root/opt/phpanel/bin/phpanel")" = old ] || fail "incomplete rollback removed the panel"

setup panel
status=0; run env STOP_EXIT=1 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 1 ] || fail "stop failure returned $status"
grep -q '^systemctl start phpanel' "$tmp/log" || fail "partial stop was not recovered"
! grep -q 'pg_dump' "$tmp/log" || fail "dump ran despite failed stop"

setup panel
status=0; run env HEALTH_OK=0 START_EXIT=1 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 3 ] || fail "failed restore startup returned $status instead of 3"
run bash "$UPGRADE" rollback || fail "completed backup was unavailable after restore failure"
[ "$(current)" = "$OLD" ] || fail "manual recovery did not restore the old build"

setup panel
status=0; run env HEALTH_ALWAYS_FAIL=1 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 3 ] || fail "unhealthy restore returned $status instead of 3"

setup panel
status=0; run env HEALTH_OK=0 RESTORE_EXIT=1 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 3 ] || fail "failed DB restore returned $status instead of 3"
! grep -q '^systemctl start' "$tmp/log" || fail "panel started after failed DB restore"

setup panel
status=0; run env INTERRUPT_INSTALL=1 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 2 ] || fail "interrupted installer returned $status instead of 2"
[ "$(cat "$state/schema")" = 179 ] || fail "interrupted upgrade left the new schema"
[ "$(cat "$root/opt/phpanel/bin/phpanel")" = old ] || fail "interrupted upgrade left the new panel"

for fault in RESTART_FAIL_ONCE COPY_FAIL_ONCE AUTO_ROLLBACK; do
  setup node
  status=0; run env "$fault=1" bash "$UPGRADE" upgrade || status=$?
  [ "$status" = 2 ] || fail "$fault returned $status instead of 2"
  for name in phpanel-agent phpanel-agent-tool phpanel-cgexec; do
    [ "$(cat "$root/var/lib/phpanel/bin/$name")" = "old $name" ] || fail "$fault left the new $name"
  done
  [ "$(current)" = "$OLD" ] || fail "$fault advanced current"
done

setup node
status=0; run env UNITS_ACTIVE=0 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 3 ] || fail "inactive restored node returned $status instead of 3"

# A dropped ssh session closes stderr. The restore must still run.
setup panel
: >"$tmp/log"
status=0
env PATH="$bin:$PATH" PHPANEL_INSTALL_ROOT="$root" TEST_LOG="$tmp/log" TEST_HEADERS="$tmp/headers" \
  TEST_REGISTRY="$reg" TEST_STATE="$state" HEALTH_OK=0 bash "$UPGRADE" upgrade >"$tmp/out" 2>&- || status=$?
[ "$status" = 2 ] || fail "a failed gate with stderr closed exited $status, want 2"
grep -q 'pg_restore' "$tmp/log" || fail "a failed gate with stderr closed skipped the database restore"
[ "$(cat "$root/opt/phpanel/bin/phpanel")" = old ] || fail "a failed gate with stderr closed left the new panel"
[ "$(cat "$state/schema")" = 179 ] || fail "a failed gate with stderr closed left the new schema"

# The restore drops the database even while the backup job is connected.
grep -qE 'dropdb .*--force' "$tmp/log" || fail "the restore does not force-drop the database"

# A run that ended without a completed restore blocks the next upgrade
# until the operator runs rollback.
setup panel
status=0; run env HEALTH_OK=0 RESTORE_EXIT=1 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 3 ] || fail "failed DB restore returned $status instead of 3"
status=0; run bash "$UPGRADE" upgrade || status=$?
[ "$status" = 1 ] || fail "an unfinished upgrade did not block the next one (exit $status)"
grep -q 'rollback' "$tmp/out" || fail "the blocked upgrade does not tell the operator to run rollback"
! grep -q '^systemctl stop' "$tmp/log" || fail "the blocked upgrade stopped services"
run bash "$UPGRADE" rollback || fail "rollback after an unfinished upgrade failed"
run bash "$UPGRADE" upgrade || fail "upgrade after a completed rollback is still blocked"

# A rollback that fails halfway leaves the host broken too: block upgrades.
setup panel
run bash "$UPGRADE" upgrade || fail "upgrade before the failed rollback failed"
status=0; run env RESTORE_EXIT=1 bash "$UPGRADE" rollback || status=$?
[ "$status" = 3 ] || fail "a failed rollback returned $status instead of 3"
status=0; run bash "$UPGRADE" upgrade || status=$?
[ "$status" = 1 ] || fail "a failed rollback did not block the next upgrade (exit $status)"

# A signal can start recovery after the upgrade clears inflight but before
# it leaves the changed phase. Failed recovery must still block upgrades.
setup panel
status=0; run env FINALIZE_SIGNAL=1 START_EXIT=1 bash "$UPGRADE" upgrade || status=$?
[ "$status" = 3 ] || fail "interrupted finalization returned $status instead of 3"
[ -s "$root/var/lib/phpanel-upgrade/inflight" ] || fail "interrupted finalization lost the recovery target"
status=0; run bash "$UPGRADE" upgrade || status=$?
[ "$status" = 1 ] || fail "interrupted finalization allowed another upgrade"
! grep -q '^systemctl stop' "$tmp/log" || fail "interrupted finalization stopped services again"
run bash "$UPGRADE" rollback || fail "interrupted finalization could not be recovered"

# A restore can consume its backup before clearing inflight fails. Retrying
# must resume that backup, never select an older eligible database snapshot.
setup panel
run bash "$UPGRADE" upgrade || fail "first upgrade before recovery retry failed"
make_bundle main 333333333333-444444444444 181
run bash "$UPGRADE" upgrade || fail "second upgrade before recovery retry failed"
status=0; run env CLEAR_INFLIGHT_FAIL=1 bash "$UPGRADE" rollback || status=$?
[ "$status" = 3 ] || fail "failed restore finalization returned $status instead of 3"
pending="$(cat "$root/var/lib/phpanel-upgrade/inflight")"
[ ! -e "$pending/eligible" ] || fail "restore fixture did not consume the intended backup"
[ "$(current)" = "$NEW" ] || fail "restore fixture did not return to the intended build"
run bash "$UPGRADE" rollback || fail "retrying an unfinished restore failed"
[ "$(current)" = "$NEW" ] || fail "restore retry selected an older backup"
[ "$(cat "$state/schema")" = 180 ] || fail "restore retry erased newer database state"
[ ! -e "$root/var/lib/phpanel-upgrade/inflight" ] || fail "successful restore retry left inflight"
make_bundle main "$NEW" 180

# An unreadable recovery target must never fall back to an older snapshot.
setup panel
run bash "$UPGRADE" upgrade || fail "upgrade before invalid recovery target failed"
printf '%s\n' "$root/var/lib/phpanel-upgrade/backups/missing" >"$root/var/lib/phpanel-upgrade/inflight"
if run bash "$UPGRADE" rollback; then fail "a missing recovery backup was ignored"; fi
! grep -q '^systemctl stop' "$tmp/log" || fail "a missing recovery backup stopped services"
[ "$(current)" = "$NEW" ] || fail "a missing recovery backup restored an older build"

# upgrade.sh dumps and restores the installer's local database. An operator
# DATABASE_URL in operator.env points the panel elsewhere: refuse first.
setup panel
echo 'DATABASE_URL=postgres://phpanel:pw@db.example.invalid:5432/other' >"$root/etc/phpanel/operator.env"
status=0; run bash "$UPGRADE" upgrade || status=$?
[ "$status" = 1 ] || fail "an operator DATABASE_URL exited $status, want 1"
! grep -q '^systemctl stop' "$tmp/log" || fail "an operator DATABASE_URL stopped services"
grep -q 'operator.env' "$tmp/out" || fail "the refusal does not name operator.env"
setup panel
echo 'PHPANEL_CSM_AUTO_RESPONSE=true' >"$root/etc/phpanel/operator.env"
run bash "$UPGRADE" upgrade || fail "operator.env without DATABASE_URL blocked the upgrade"

echo "bare-vm upgrade ok"
