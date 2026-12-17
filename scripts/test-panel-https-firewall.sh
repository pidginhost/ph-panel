#!/usr/bin/env bash
# deploy/bare-vm/install.sh enables ufw and opens only the panel + app
# ports. The TLS overlay then puts nginx on 80/443 and asks Let's Encrypt
# to fetch an HTTP-01 challenge over port 80 — which the firewall drops
# unless the overlay opens it. This test pins that the overlay opens both
# ports, and opens them before certbot runs.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

prefix="$tmp/root"
bin="$tmp/bin"
log="$tmp/commands.log"

mkdir -p "$bin" \
         "$prefix/etc/nginx/sites-available" \
         "$prefix/etc/nginx/sites-enabled" \
         "$prefix/etc/ssl/certs" \
         "$prefix/etc/ssl/private" \
         "$prefix/etc/phpanel"
: >"$log"

printf 'snakeoil-cert\n' >"$prefix/etc/ssl/certs/ssl-cert-snakeoil.pem"
printf 'snakeoil-key\n' >"$prefix/etc/ssl/private/ssl-cert-snakeoil.key"
printf 'JWT_SECRET=test\n' >"$prefix/etc/phpanel/env"
chmod 0640 "$prefix/etc/phpanel/env"

# Every external command the overlay shells out to becomes a logging
# no-op. `ip` and `getent` returning nothing exercises the "DNS does not
# resolve" warning path, which must stay non-fatal.
for cmd in nginx certbot systemctl apt-get openssl getent ip; do
  cat >"$bin/$cmd" <<SH
#!/usr/bin/env bash
printf '%s %s\n' "$cmd" "\$*" >>"\$PHPANEL_TEST_HTTPS_LOG"
exit 0
SH
  chmod +x "$bin/$cmd"
done

# `nginx -v` reports PHPANEL_TEST_NGINX_VERSION on stderr, as nginx does,
# so the vhost can be rendered for an old and a new release.
cat >"$bin/nginx" <<'SH'
#!/usr/bin/env bash
printf 'nginx %s\n' "$*" >>"$PHPANEL_TEST_HTTPS_LOG"
if [ "${1:-}" = "-v" ] && [ -n "${PHPANEL_TEST_NGINX_VERSION:-}" ]; then
  printf 'nginx version: %s\n' "$PHPANEL_TEST_NGINX_VERSION" >&2
fi
exit 0
SH
chmod +x "$bin/nginx"

# ufw reports whatever PHPANEL_TEST_UFW_STATUS asks for so both the
# active and the inactive host can be exercised. The rule table lives in
# PHPANEL_TEST_UFW_RULES, printed the way `ufw status` prints it, and
# `ufw delete allow <port>/tcp` drops that port's allow-from-anywhere rules.
cat >"$bin/ufw" <<'SH'
#!/usr/bin/env bash
printf 'ufw %s lc=%s\n' "$*" "${LC_ALL:-}" >>"$PHPANEL_TEST_HTTPS_LOG"
if [ "${1:-}" = "status" ]; then
  printf 'Status: %s\n\n' "${PHPANEL_TEST_UFW_STATUS:-active}"
  printf 'To                         Action      From\n'
  printf -- '--                         ------      ----\n'
  cat "$PHPANEL_TEST_UFW_RULES" 2>/dev/null || true
  exit "${PHPANEL_TEST_UFW_STATUS_EXIT:-0}"
fi
if [ "${1:-}" = "allow" ]; then
  if [ -z "${PHPANEL_TEST_UFW_ALLOW_PORT:-}" ] || [ "${2:-}" = "$PHPANEL_TEST_UFW_ALLOW_PORT" ]; then
    exit "${PHPANEL_TEST_UFW_ALLOW_EXIT:-0}"
  fi
fi
if [ "${1:-}" = "delete" ] && [ "${2:-}" = "allow" ]; then
  [ "${PHPANEL_TEST_UFW_DELETE_EXIT:-0}" = "0" ] || exit "$PHPANEL_TEST_UFW_DELETE_EXIT"
  { grep -Ev "^${3}( \(v6\))?[[:space:]]+ALLOW[[:space:]]+Anywhere" "$PHPANEL_TEST_UFW_RULES" || true; } >"$PHPANEL_TEST_UFW_RULES.new"
  mv "$PHPANEL_TEST_UFW_RULES.new" "$PHPANEL_TEST_UFW_RULES"
fi
exit 0
SH
chmod +x "$bin/ufw"

rules="$tmp/ufw.rules"
# What bare-vm/install.sh and install-apps.sh leave open, plus a rule the
# operator scoped to one address, which is not the overlay's to remove.
seed_rules() {
  : >"$rules"
  for port in 22 7979 7980 9090 8081 8082 8083 5177; do
    printf '%-26s ALLOW       Anywhere\n' "$port/tcp" >>"$rules"
  done
  printf '%-26s ALLOW       198.51.100.7\n' "7980/tcp" >>"$rules"
  for port in 22 7979 7980 9090 8081 8082 8083 5177; do
    printf '%-26s ALLOW       Anywhere (v6)\n' "$port/tcp (v6)" >>"$rules"
  done
}

real_sed="$(command -v sed)"
cat >"$bin/sed" <<SH
#!/usr/bin/env bash
if [ "\${PHPANEL_TEST_SED_FAIL:-0}" = "1" ]; then
  printf 'partial-secret\n'
  exit 1
fi
exec "$real_sed" "\$@"
SH
chmod +x "$bin/sed"

fail() {
  echo "panel-https firewall: $*" >&2
  echo "--- commands.log ---" >&2
  cat "$log" >&2
  exit 1
}

file_mode() {
  stat -c '%a' "$1" 2>/dev/null || stat -f '%Lp' "$1"
}

file_owner() {
  stat -c '%u:%g' "$1" 2>/dev/null || stat -f '%u:%g' "$1"
}

env_owner="$(file_owner "$prefix/etc/phpanel/env")"

usage_output="$(bash "$ROOT_DIR/deploy/panel-https/install.sh" 2>&1 || true)"
if ! grep -q 'panel/admin/webmail/files/db/dns.example.com' <<<"$usage_output"; then
  fail "installer usage does not list all six certificate names"
fi

# A host without apt-get must be refused before nginx config is written.
mkdir -p "$tmp/empty-path"
if PHPANEL_INSTALL_ROOT="$prefix" PATH="$tmp/empty-path" \
  "$BASH" "$ROOT_DIR/deploy/panel-https/install.sh" example.test admin@example.test >"$tmp/non-apt.out" 2>&1; then
  fail "installer ran on a host without apt-get"
fi
grep -q 'Debian-family hosts only' "$tmp/non-apt.out" || \
  fail "non-apt refusal does not name the supported distros"
[ ! -e "$prefix/etc/nginx/sites-available/phpanel" ] || \
  fail "installer wrote the nginx vhost before refusing a non-apt distro"

nginx_version=""
run_installer() {
  : >"$log"
  PHPANEL_TEST_HTTPS_LOG="$log" \
  PHPANEL_TEST_UFW_STATUS="$1" \
  PHPANEL_TEST_UFW_STATUS_EXIT="${2:-0}" \
  PHPANEL_TEST_UFW_ALLOW_EXIT="${3:-0}" \
  PHPANEL_TEST_SED_FAIL="${4:-0}" \
  PHPANEL_TEST_UFW_ALLOW_PORT="${5:-}" \
  PHPANEL_TEST_UFW_DELETE_EXIT="${6:-0}" \
  PHPANEL_TEST_UFW_RULES="$rules" \
  PHPANEL_TEST_NGINX_VERSION="$nginx_version" \
  PHPANEL_INSTALL_ROOT="$prefix" \
  PATH="$bin:$PATH" \
    bash "$ROOT_DIR/deploy/panel-https/install.sh" example.test admin@example.test >/dev/null
}

seed_rules
run_installer active

line_of() {
  # First matching line number, or empty when absent.
  { grep -n "$1" "$log" || true; } | head -1 | cut -d: -f1
}

http_line="$(line_of 'ufw allow 80/tcp')"
https_line="$(line_of 'ufw allow 443/tcp')"
certbot_line="$(line_of '^certbot certonly')"

[ -n "$http_line" ] || fail "installer never runs 'ufw allow 80/tcp'"
[ -n "$https_line" ] || fail "installer never runs 'ufw allow 443/tcp'"
[ -n "$certbot_line" ] || fail "installer never invoked certbot — test fixture is wrong"
grep -q '^ufw status lc=C$' "$log" || \
  fail "installer did not force stable English output for ufw status"

[ "$http_line" -lt "$certbot_line" ] || \
  fail "port 80 opened after certbot ran; the HTTP-01 challenge would still be dropped"
[ "$https_line" -lt "$certbot_line" ] || \
  fail "port 443 opened after certbot ran"

# Once nginx serves TLS, the plain-HTTP ports it fronts must close: left
# open they take admin logins in clear text around the proxy. Agents dial
# the gRPC control port (9090), which stays open, as does ssh.
for port in 7979 7980 5177 8081 8082 8083; do
  delete_line="$(line_of "^ufw delete allow $port/tcp ")"
  [ -n "$delete_line" ] || fail "installer never closes plain-HTTP port $port"
  [ "$delete_line" -gt "$certbot_line" ] || fail "port $port closed before the certificate was issued"
  if grep -Eq "^$port/tcp( \(v6\))? +ALLOW +Anywhere" "$rules"; then
    fail "port $port is still open to anywhere"
  fi
done
for port in 22 9090; do
  if grep -q "^ufw delete allow $port/tcp " "$log"; then
    fail "installer closed port $port, which nodes or ssh still need"
  fi
done
grep -Eq '^7980/tcp +ALLOW +198\.51\.100\.7$' "$rules" || \
  fail "installer removed a rule the operator scoped to one address"

# The panel sits behind this nginx, so it must trust loopback for the client
# address. Without it every visitor is 127.0.0.1 and shares one login lockout.
assert_trusted_proxies() {
  local found
  found="$(grep '^PHPANEL_TRUSTED_PROXIES=' "$prefix/etc/phpanel/env" || true)"
  [ "$found" = "PHPANEL_TRUSTED_PROXIES=$1" ] || \
    fail "$2: got '${found:-nothing}'"
}
assert_trusted_proxies "127.0.0.1/32" "installer does not make the panel trust the local nginx"

# Rerunning is idempotent: nothing left to close, nothing deleted.
run_installer active
assert_trusted_proxies "127.0.0.1/32" "rerun changed or repeated the trusted proxies"
if grep -q '^ufw delete' "$log"; then
  fail "rerun tried to delete rules that are already gone"
fi

# The overlay must not reach outside the prefix while testing, which also
# proves it would not clobber an unrelated host path in production.
[ -f "$prefix/etc/nginx/sites-available/phpanel" ] || \
  fail "nginx vhost was not written under the install root"

[ "$(file_mode "$prefix/etc/phpanel/env")" = "640" ] || \
  fail "env-file replacement did not preserve mode 0640"
[ "$(file_owner "$prefix/etc/phpanel/env")" = "$env_owner" ] || \
  fail "env-file replacement did not preserve ownership"

# An operator with more proxies in front, or who trusts none, keeps their value.
env_saved="$(cat "$prefix/etc/phpanel/env")"
for own in "127.0.0.1/32,192.0.2.0/24" ""; do
  printf 'JWT_SECRET=test\nPHPANEL_TRUSTED_PROXIES=%s\n' "$own" >"$prefix/etc/phpanel/env"
  run_installer active
  assert_trusted_proxies "$own" "installer overwrote the operator's trusted proxies"
done
printf '%s\n' "$env_saved" >"$prefix/etc/phpanel/env"

# Outside generated nginx heredocs, every absolute host path must pass
# through prefix_path. This keeps the staged test from ever unlinking or
# overwriting the machine's real /etc, /usr, or /var.
if ! awk '
  NR == 1 { next }
  /^[[:space:]]*#/ { next }
  /^[[:space:]]*cat <<EOF[[:space:]]*$/ { heredoc = 1; next }
  heredoc && /^EOF$/ { heredoc = 0; next }
  heredoc { next }
  {
    line = $0
    while (match(line, /\/(etc|usr|var)\//)) {
      before = substr(line, 1, RSTART - 1)
      if (before !~ /prefix_path[[:space:]]+"?$/) {
        print
        bad = 1
        break
      }
      line = substr(line, RSTART + RLENGTH)
    }
  }
  END { exit bad }
' "$ROOT_DIR/deploy/panel-https/install.sh"; then
  fail "installer contains an unprefixed absolute host path"
fi

# An operator firewalling the host some other way must not have rules
# injected behind their back.
seed_rules
run_installer inactive
if grep -q 'ufw allow' "$log"; then
  fail "installer added ufw rules on a host where ufw is inactive"
fi
if grep -q 'ufw delete' "$log"; then
  fail "installer removed ufw rules on a host where ufw is inactive"
fi
[ -n "$(line_of '^certbot certonly')" ] || \
  fail "installer skipped certbot when ufw was inactive"
[ "$(file_mode "$prefix/etc/phpanel/env")" = "640" ] || \
  fail "env-file replacement widened mode 0640"
[ "$(file_owner "$prefix/etc/phpanel/env")" = "$env_owner" ] || \
  fail "env-file replacement changed ownership"

# Unknown firewall state cannot be reported as a completed TLS lockdown.
if run_installer active 1; then
  fail "installer accepted a failed ufw status probe"
fi
if grep -q 'ufw allow\|ufw delete' "$log"; then
  fail "installer trusted output from a failed ufw status probe"
fi
[ -z "$(line_of '^certbot certonly')" ] || \
  fail "failed ufw status did not stop before certificate issuance"
if run_installer unknown; then
  fail "installer accepted an unrecognized ufw status"
fi

# Once an active firewall is detected, failure to install either rule is
# fatal; otherwise certbot just times out behind the still-closed port.
for port in 80/tcp 443/tcp; do
  if run_installer active 0 1 0 "$port"; then
    fail "installer ignored a failed 'ufw allow $port' command"
  fi
done

# A plain-HTTP port that fails to close is reported, not left open quietly.
seed_rules
if run_installer active 0 0 0 "" 1; then
  fail "installer ignored a failed 'ufw delete allow' command"
fi

# A failed rewrite must leave the original secret file and no readable
# sibling containing a partial copy of JWT_SECRET or DATABASE_URL.
env_before="$(cat "$prefix/etc/phpanel/env")"
if run_installer inactive 0 0 1; then
  fail "installer ignored a failed env-file rewrite"
fi
[ "$(cat "$prefix/etc/phpanel/env")" = "$env_before" ] || \
  fail "failed env-file rewrite changed the original"
if find "$prefix/etc/phpanel" -name 'env.??????' -print | grep -q .; then
  fail "failed env-file rewrite left a secret-bearing temp file"
fi

# nginx 1.25.1 deprecated `listen ... http2` for the `http2 on;`
# directive and warns on every reload; older releases (Ubuntu 24.04 ships
# 1.24) do not know the directive. An unreadable version keeps the listen
# form, which every release accepts.
vhost="$prefix/etc/nginx/sites-available/phpanel"
assert_http2() {
  nginx_version="$1"
  run_installer inactive
  case "$2" in
    directive)
      grep -q '^    listen 443 ssl;$' "$vhost" || fail "${1:-unknown nginx}: 443 listener is not plain ssl"
      grep -q '^    listen \[::\]:443 ssl;$' "$vhost" || fail "${1:-unknown nginx}: IPv6 443 listener is not plain ssl"
      [ "$(grep -c '^    http2 on;$' "$vhost")" = "6" ] || fail "${1:-unknown nginx}: not every https server sets http2 on"
      if grep -q 'ssl http2' "$vhost"; then fail "${1:-unknown nginx}: vhost still uses the deprecated listen http2"; fi
      ;;
    listen)
      [ "$(grep -c '^    listen 443 ssl http2;$' "$vhost")" = "6" ] || fail "${1:-unknown nginx}: 443 listeners lack http2"
      grep -q '^    listen \[::\]:443 ssl http2;$' "$vhost" || fail "${1:-unknown nginx}: IPv6 443 listener lacks http2"
      if grep -q 'http2 on;' "$vhost"; then fail "${1:-unknown nginx}: vhost uses a directive this release does not know"; fi
      ;;
  esac
}
assert_http2 "nginx/1.28.0" directive
assert_http2 "nginx/1.26.3" directive
assert_http2 "nginx/1.25.1" directive
assert_http2 "nginx/1.25.0" listen
assert_http2 "nginx/1.24.0 (Ubuntu)" listen
assert_http2 "nginx/2.0.0" directive
assert_http2 "" listen
nginx_version=""

echo "panel-https firewall ok"
