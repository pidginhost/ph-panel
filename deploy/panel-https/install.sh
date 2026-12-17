#!/usr/bin/env bash
# Provisions nginx + Let's Encrypt in front of phpanel + the
# per-account apps (webmail, file-manager, db-manager, dns-manager). Run this
# once on the panel host; certbot's systemd timer takes over the
# renewals. Re-running is safe — idempotent at every step.
#
# Each backend gets its own subdomain rather than a path prefix.
# Path-prefix proxying breaks SPAs that reference absolute paths
# (`/api`, `/static`, `/assets`) — the SPA-side code calls
# `/api/whatever` and the nginx prefix-strip would forward it
# unchanged, bypassing the rewrite. Subdomains route by Host
# header, no rewriting required, and a single multi-SAN
# certificate from Let's Encrypt covers all of them.
#
# Usage:
#   sudo ./install.sh <base-domain> <admin-email>
#
# After this completes the panel and apps are reachable at:
#
#   https://panel.<base-domain>/    → phpanel account UI (7979)
#   https://admin.<base-domain>/    → phpanel admin UI (7980)
#   https://webmail.<base-domain>/  → webmail (5177)
#   https://files.<base-domain>/    → file-manager (8081)
#   https://db.<base-domain>/       → db-manager (8082)
#   https://dns.<base-domain>/      → dns-manager (8083)
#
# Plain HTTP (port 80) returns 301 → the HTTPS equivalent on
# every subdomain.
#
# Prerequisites:
#   - Each subdomain (panel, admin, webmail, files, db, dns) must
#     already resolve in PUBLIC DNS to this host's public IP.
#     Add six A records, or one CNAME wildcard *.your-base
#     plus an A record on the wildcard target.
#   - Port 80 reachable from the internet (Let's Encrypt's
#     HTTP-01 challenge).

set -euo pipefail

if [[ $# -lt 2 ]]; then
  echo "usage: $0 <base-domain> <admin-email>" >&2
  echo "example: $0 example.com admin@example.com" >&2
  echo "  → issues a cert for panel/admin/webmail/files/db/dns.example.com" >&2
  exit 2
fi

BASE="$1"
EMAIL="$2"

# Same knob deploy/bare-vm/install-apps.sh uses: stage every host path
# below a prefix so the script can be exercised without a real /etc.
# Empty in production, which leaves the paths exactly as they were.
ROOT_PREFIX="${PHPANEL_INSTALL_ROOT:-}"
ROOT_PREFIX="${ROOT_PREFIX%/}"

prefix_path() {
  printf '%s%s' "$ROOT_PREFIX" "$1"
}

if [[ -z "$ROOT_PREFIX" && "$EUID" -ne 0 ]]; then
  echo "must run as root (sudo)" >&2
  exit 1
fi

# nginx and certbot come from apt. Refuse other distros before writing
# any config.
if ! command -v apt-get >/dev/null 2>&1; then
  echo "this installer supports Debian-family hosts only (Ubuntu 26.04, Ubuntu 24.04, Debian 13): apt-get not found" >&2
  exit 1
fi

if ! [[ "$BASE" =~ \. ]]; then
  echo "base-domain $BASE must be fully qualified (contain a dot)" >&2
  exit 1
fi

# Subdomains we'll provision. Each maps to a backend port. The
# array order is also the certbot -d order; certbot uses the
# first as the "primary" name (cert filename / common name).
# Subdomain -> backend port. These MUST match the ports
# deploy/bare-vm/install-apps.sh actually binds the per-tenant apps to
# (file-manager 8081, db-manager 8082, dns-manager 8083, webmail 5177),
# not dev-server vite ports — a mismatch yields 502s behind nginx.
declare -A SUBS=(
  [panel]=7979
  [admin]=7980
  [webmail]=5177
  [files]=8081
  [db]=8082
  [dns]=8083
)
ORDER=(panel admin webmail files db dns)

# 1) Sanity-check DNS for every subdomain. certbot would fail
#    with a less helpful error inside its HTTP-01 challenge, so
#    print a clear list up-front. Don't hard-fail — operator
#    might be intentionally testing on a partial DNS setup.
echo "==> verifying DNS for ${#ORDER[@]} subdomains"
LOCAL_IPS=$(ip -4 -o addr show | awk '{print $4}' | cut -d/ -f1 | tr '\n' ' ')
for sub in "${ORDER[@]}"; do
  fqdn="${sub}.${BASE}"
  resolved=$(getent hosts "$fqdn" | awk '{print $1}' | head -1 || true)
  if [[ -z "$resolved" ]]; then
    echo "WARN: $fqdn does not resolve in DNS — certbot will fail to issue this name" >&2
  elif ! grep -qw "$resolved" <<<"$LOCAL_IPS"; then
    echo "WARN: $fqdn resolves to $resolved (not local: $LOCAL_IPS)" >&2
  else
    echo "      $fqdn → $resolved (local)"
  fi
done

# 2) Install packages. apt-get is idempotent.
echo "==> installing nginx + certbot"
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq nginx certbot python3-certbot-nginx

# nginx 1.25.1 deprecated the http2 parameter of `listen` for the
# `http2 on;` directive and warns about it on every reload; older
# releases (Ubuntu 24.04 ships 1.24) do not know the directive. Pick the
# form by version. An unreadable version keeps the listen parameter,
# which every release still accepts.
listen_http2=" http2"
http2_directive=""
if [[ "$(nginx -v 2>&1)" =~ nginx/([0-9]+)\.([0-9]+)\.([0-9]+) ]]; then
  ngx_major="${BASH_REMATCH[1]}" ngx_minor="${BASH_REMATCH[2]}" ngx_patch="${BASH_REMATCH[3]}"
  if (( ngx_major > 1 || (ngx_major == 1 && (ngx_minor > 25 || (ngx_minor == 25 && ngx_patch >= 1))) )); then
    listen_http2=""
    http2_directive=$'\n    http2 on;'
  fi
fi

# 3) Drop one server block per subdomain. Each terminates TLS
#    locally and reverse-proxies to the corresponding backend on
#    127.0.0.1. Backends speak plain HTTP and don't need to know
#    about the proxy beyond X-Forwarded-{For,Proto}.
NGINX_CONF="$(prefix_path /etc/nginx/sites-available/phpanel)"
echo "==> writing $NGINX_CONF"
{
cat <<EOF
# Managed by phpanel deploy/panel-https/install.sh — do not hand-edit.
# Reverse-proxies the panel + per-account apps with TLS terminated
# here. Backend services keep listening on plain HTTP on localhost.

# Long-running operations (file uploads, large mailbox listings,
# db imports) need timeouts wider than nginx defaults to avoid
# 504 Gateway Timeout under normal usage.
proxy_read_timeout    300s;
proxy_send_timeout    300s;
proxy_buffering       off;
client_max_body_size  100m;

EOF

# Upstream definitions — one per backend. Named blocks let us
# reference each twice (HTTP→redirect server + HTTPS proxy server)
# without duplicating the address.
for sub in "${ORDER[@]}"; do
  port="${SUBS[$sub]}"
  echo "upstream phpanel_${sub} { server 127.0.0.1:${port}; }"
done

echo
# HTTP→HTTPS redirect server, one per FQDN. The explicit
# /.well-known/acme-challenge/ location below keeps the HTTP-01 challenge
# on HTTP (served from the webroot certbot issues against); everything
# else 301s to HTTPS.
for sub in "${ORDER[@]}"; do
  fqdn="${sub}.${BASE}"
  cat <<EOF
server {
    listen 80;
    listen [::]:80;
    server_name ${fqdn};

    location /.well-known/acme-challenge/ { root /var/www/html; }
    location / { return 301 https://\$host\$request_uri; }
}

EOF
done

# HTTPS server blocks. ssl_certificate paths point at certbot's
# canonical live/<primary>/ directory — certbot writes the symlink
# there and rotates it on renewal. All subdomains share the cert
# (multi-SAN), so they reference the same path.
PRIMARY="${ORDER[0]}.${BASE}"
for sub in "${ORDER[@]}"; do
  fqdn="${sub}.${BASE}"
  cat <<EOF
server {
    listen 443 ssl${listen_http2};
    listen [::]:443 ssl${listen_http2};
    server_name ${fqdn};${http2_directive}

    ssl_certificate     /etc/letsencrypt/live/${PRIMARY}/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/${PRIMARY}/privkey.pem;
    include /etc/letsencrypt/options-ssl-nginx.conf;
    ssl_dhparam /etc/letsencrypt/ssl-dhparams.pem;

    # HSTS once you've verified everything works without it.
    # Commented because operators need a backout window before
    # locking themselves into HTTPS-only.
    # add_header Strict-Transport-Security "max-age=31536000" always;

    proxy_http_version 1.1;
    proxy_set_header Host              \$host;
    proxy_set_header X-Real-IP         \$remote_addr;
    proxy_set_header X-Forwarded-For   \$proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto https;
    proxy_set_header Upgrade           \$http_upgrade;
    proxy_set_header Connection        "upgrade";

    location / { proxy_pass http://phpanel_${sub}; }
}

EOF
done
} > "$NGINX_CONF"

# 4) Enable + sanity-check before reload.
ln -sf "$NGINX_CONF" "$(prefix_path /etc/nginx/sites-enabled/phpanel)"
rm -f "$(prefix_path /etc/nginx/sites-enabled/default)"

# certbot's nginx plugin expects to find the cert/key files
# referenced by the vhost. On a clean install neither exists —
# stub them with the snakeoil pair so `nginx -t` passes; certbot
# then replaces them with the real LE chain on first run.
PRIMARY="${ORDER[0]}.${BASE}"
mkdir -p "$(prefix_path "/etc/letsencrypt/live/${PRIMARY}")"
if [[ ! -f "$(prefix_path "/etc/letsencrypt/live/${PRIMARY}/fullchain.pem")" ]]; then
  cp "$(prefix_path /etc/ssl/certs/ssl-cert-snakeoil.pem)"  "$(prefix_path "/etc/letsencrypt/live/${PRIMARY}/fullchain.pem")"
  cp "$(prefix_path /etc/ssl/private/ssl-cert-snakeoil.key)" "$(prefix_path "/etc/letsencrypt/live/${PRIMARY}/privkey.pem")"
fi
[[ -f "$(prefix_path /etc/letsencrypt/options-ssl-nginx.conf)" ]] || \
  cp "$(prefix_path /usr/lib/python3/dist-packages/certbot_nginx/_internal/tls_configs/options-ssl-nginx.conf)" \
     "$(prefix_path /etc/letsencrypt/options-ssl-nginx.conf)" 2>/dev/null || true
[[ -f "$(prefix_path /etc/letsencrypt/ssl-dhparams.pem)" ]] || \
  openssl dhparam -dsaparam -out "$(prefix_path /etc/letsencrypt/ssl-dhparams.pem)" 2048

nginx -t
systemctl reload nginx

# 5) Open the web ports. deploy/bare-vm/install.sh enables ufw and
#    opens only ssh + the panel/app backend ports, because nothing
#    listened on 80/443 at that point. nginx does now, and Let's
#    Encrypt fetches the HTTP-01 challenge over port 80 from the
#    outside — without this the challenge times out and every
#    issuance fails on a host that followed the documented order.
#    Skipped when ufw is absent or inactive: a host firewalled some
#    other way must not have rules injected behind the operator's back.
ufw_status=""
ufw_active=0
if command -v ufw >/dev/null 2>&1; then
  if ! ufw_status="$(LC_ALL=C ufw status)"; then
    echo "cannot determine ufw status; refusing to claim the backend ports are protected" >&2
    exit 1
  fi
  if grep -qx 'Status: active' <<<"$ufw_status"; then
    ufw_active=1
    echo "==> opening ufw 80/443 for HTTP-01 + HTTPS"
    ufw allow 80/tcp >/dev/null
    ufw allow 443/tcp >/dev/null
  elif ! grep -qx 'Status: inactive' <<<"$ufw_status"; then
    echo "unrecognized ufw status; refusing to change firewall rules" >&2
    exit 1
  fi
fi

# 6) Issue one multi-SAN cert covering every subdomain. certbot
#    accepts repeated -d flags and bundles them into a single
#    certificate. --keep-until-expiring makes re-runs no-op when
#    the cert is still valid AND already covers every -d we
#    passed (certbot detects a SAN mismatch and re-issues).
DOMAIN_FLAGS=()
for sub in "${ORDER[@]}"; do
  DOMAIN_FLAGS+=(-d "${sub}.${BASE}")
done
echo "==> requesting cert for: ${DOMAIN_FLAGS[*]//-d /}"
# Issue via the webroot the vhosts already expose at
# /.well-known/acme-challenge/ -> /var/www/html, NOT the --nginx
# installer. The vhost references the LE live path, and on a fresh host
# we stubbed it with a snakeoil pair so `nginx -t` passes; certbot's
# --nginx plugin then aborts with "live directory exists for <primary>"
# (certbot >= 2.x refuses to create a new lineage when live/<primary>/
# is already populated). Clearing the stub lineage — only when no real
# renewal config exists yet, so re-runs never wipe a managed cert — and
# issuing with `certonly --webroot` sidesteps that. It is also reload-
# safe: nginx keeps serving the in-memory snakeoil until the real chain
# lands. The http->https redirect lives in the vhost itself, so the
# dropped --nginx/--redirect installer is not needed.
mkdir -p "$(prefix_path /var/www/html)"
if [[ ! -f "$(prefix_path "/etc/letsencrypt/renewal/${PRIMARY}.conf")" ]]; then
  rm -rf "$(prefix_path "/etc/letsencrypt/live/${PRIMARY}")" "$(prefix_path "/etc/letsencrypt/archive/${PRIMARY}")"
fi
certbot certonly --webroot -w "$(prefix_path /var/www/html)" \
        "${DOMAIN_FLAGS[@]}" \
        -m "$EMAIL" \
        --agree-tos --non-interactive \
        --keep-until-expiring --expand \
        --cert-name "${PRIMARY}"

# The real chain is now in live/<primary>/; validate + reload so nginx
# swaps the snakeoil stub for the issued certificate.
nginx -t
systemctl reload nginx

# 7) Make sure the renewal timer is enabled. Debian's certbot
#    package ships a systemd timer; on a fresh install it's
#    enabled by default but a re-run won't harm.
systemctl enable --now certbot.timer

# 8) Point the panel at its real external origins. bare-vm/install.sh
#    seeds /etc/phpanel/env with http://host:port placeholders; behind
#    TLS the true origins are the subdomains. PHPANEL_ACCOUNT_PUBLIC_URL
#    / PHPANEL_ADMIN_PUBLIC_URL drive the cross-origin impersonation
#    redirect (admin SPA -> account SPA and back), so they must be the
#    https subdomains or impersonation breaks with a mixed-content /
#    wrong-host redirect. Idempotent upsert; restart picks up the env.
ENV_FILE="$(prefix_path /etc/phpanel/env)"
if [[ -f "$ENV_FILE" ]]; then
  echo "==> updating $ENV_FILE origins for TLS"
  # Rewrite through a temp file rather than `sed -i`: BSD sed wants an
  # explicit backup suffix, so the in-place form silently differs by
  # platform. The mv also keeps the env file whole if we die mid-write.
  ENV_TMP=""
  cleanup_env_tmp() {
    if [[ -n "$ENV_TMP" ]]; then
      rm -f "$ENV_TMP" 2>/dev/null || true
      ENV_TMP=""
    fi
  }
  trap cleanup_env_tmp EXIT

  upsert_env() {
    local key="$1" val="$2" tmp
    if grep -q "^${key}=" "$ENV_FILE"; then
      tmp="$(mktemp "${ENV_FILE}.XXXXXX")"
      ENV_TMP="$tmp"
      # Preserve ownership and mode. The service reads this root-owned,
      # group-readable file, while mktemp would otherwise replace it with
      # a root-only file and stop the panel from restarting.
      if ! cp -p "$ENV_FILE" "$tmp"; then
        cleanup_env_tmp
        return 1
      fi
      if ! sed "s#^${key}=.*#${key}=${val}#" "$ENV_FILE" >"$tmp"; then
        cleanup_env_tmp
        return 1
      fi
      if ! mv "$tmp" "$ENV_FILE"; then
        cleanup_env_tmp
        return 1
      fi
      ENV_TMP=""
    else
      printf '%s=%s\n' "$key" "$val" >>"$ENV_FILE"
    fi
  }
  upsert_env PHPANEL_PUBLIC_URL "https://admin.${BASE}"
  upsert_env PHPANEL_ADMIN_PUBLIC_URL "https://admin.${BASE}"
  upsert_env PHPANEL_ACCOUNT_PUBLIC_URL "https://panel.${BASE}"
  # APP_URLS must move to the https subdomains too. bare-vm/install-apps.sh
  # seeds them as http://<host>:<port>; the admin/account SPAs (now https)
  # hand these URLs to the browser on app launch, and an https origin
  # blocks loading an http app (mixed content). Each app maps to its own
  # subdomain — keep these keys/ports in lockstep with the SUBS map above.
  upsert_env APP_URLS "file-manager=https://files.${BASE},db-manager=https://db.${BASE},dns-manager=https://dns.${BASE},webmail=https://webmail.${BASE}"
  # nginx reaches the panel over loopback. Unless the panel trusts that peer it
  # takes 127.0.0.1 for every client: one shared login lockout and request
  # limit, and API token allowlists that never match. A value the operator set,
  # even an empty one, stays.
  if ! grep -q '^PHPANEL_TRUSTED_PROXIES=' "$ENV_FILE"; then
    upsert_env PHPANEL_TRUSTED_PROXIES "127.0.0.1/32"
  fi
  systemctl restart phpanel
fi

# 9) Close the plain-HTTP ports nginx now fronts. bare-vm/install.sh and
#    install-apps.sh opened them for direct access before TLS existed;
#    left open they take admin logins in clear text around the proxy.
#    nginx reaches the backends over loopback, which ufw does not filter.
#    Nodes need only the gRPC control port (9090) and the public https
#    origin, so 9090 stays open. Only the allow-from-anywhere rules those
#    installers add are removed, and only when present, so a rerun is a
#    no-op and a rule the operator scoped to an address survives. Both
#    installers skip these ports on later runs once this vhost exists.
if [[ "$ufw_active" -eq 1 ]]; then
  for sub in "${ORDER[@]}"; do
    port="${SUBS[$sub]}"
    if grep -Eq "^${port}/tcp( \(v6\))?[[:space:]]+ALLOW[[:space:]]+Anywhere" <<<"$ufw_status"; then
      echo "==> closing ufw ${port}/tcp (now behind nginx)"
      ufw delete allow "${port}/tcp" >/dev/null
    fi
  done
fi

echo
echo "==> done."
for sub in "${ORDER[@]}"; do
  echo "    https://${sub}.${BASE}/"
done
