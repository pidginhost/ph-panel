# Panel HTTPS via nginx + Let's Encrypt

`install.sh` provisions an nginx reverse proxy on the panel host
that fronts the panel and the per-account apps with TLS terminated
by a single multi-SAN Let's Encrypt certificate. Auto-renewal
happens via certbot's shipped systemd timer — there's nothing
for you to schedule.

## Prerequisites

The script issues for **six subdomains** under a base domain.
Add public DNS A records for each, all pointing at this host's
public IP:

```
panel.<base>      A  <public-ip>
admin.<base>      A  <public-ip>
webmail.<base>    A  <public-ip>
files.<base>      A  <public-ip>
db.<base>         A  <public-ip>
dns.<base>        A  <public-ip>
```

A wildcard `*.<base>` works too. The script prints a warning for
any subdomain that doesn't resolve to a local interface, but
proceeds — useful when you're staging some of the names ahead
of others.

Port 80 has to be reachable from the internet for the HTTP-01
challenge.

## Usage

```bash
sudo ./install.sh example.com admin@example.com
```

Two arguments:

- **base-domain** — the parent domain. The script issues for
  `panel.<base>`, `admin.<base>`, `webmail.<base>`, `files.<base>`,
  `db.<base>`, `dns.<base>`.
- **admin-email** — used by certbot for expiry-warning emails.

After it finishes:

| URL | Backend |
|-----|---------|
| `https://panel.<base>/` | PH Panel account UI (`:7979`) |
| `https://admin.<base>/` | PH Panel admin UI (`:7980`) |
| `https://webmail.<base>/` | webmail SPA (`:5177`) |
| `https://files.<base>/` | file-manager SPA (`:8081`) |
| `https://db.<base>/` | db-manager SPA (`:8082`) |
| `https://dns.<base>/` | dns-manager SPA (`:8083`) |

The script also rewrites `APP_URLS` in `/etc/phpanel/env` to these
`https://` subdomains (the SPAs launch the per-tenant apps via those
URLs; an https origin blocks loading an http app), and restarts the
panel.

App launches must come from the account origin in
`PHPANEL_ACCOUNT_PUBLIC_URL`, which the installer sets to
`https://panel.<base>`. Keep the browser's `Origin` header intact through
any additional proxy. Default ports and equivalent IPv6 spellings match;
core encodes internationalized account hostnames as ASCII. A failed launch
needs a fresh token, so retry from the panel instead of resubmitting the form.

Webmail must list nginx's backend source address in `TRUSTED_PROXY_CIDRS`
in `/etc/phpanel/webmail.env`. The bare-VM app installer defaults this to
`127.0.0.1/32`. Keep that entry when nginx runs on this host; add other
proxy addresses only when they are trusted. Restart webmail after changes.
The proxy must preserve `Origin` and `Host` and overwrite
`X-Forwarded-Proto` with the browser connection's scheme. Without a trusted
proxy, HTTPS origin checks fail and cookies lose their `Secure` flag.

The panel has its own setting, `PHPANEL_TRUSTED_PROXIES` in `/etc/phpanel/env`.
The installer sets it to `127.0.0.1/32` and keeps a value that is already there.
Without it the panel sees every request as coming from nginx: API token IP
allowlists do not match, all users share one login failure counter and one
request limit, and the session list shows `127.0.0.1`. Earlier releases did not
set it, and an upgrade with an earlier `deploy/bare-vm/install.sh` removed it.
Rerunning either installer puts a missing line back. To set your own value, or an
empty one, use this line or `/etc/phpanel/operator.env`, which wins.

Plain HTTP (`:80`) returns `301` to the HTTPS equivalent on every
subdomain — except `/.well-known/acme-challenge/` which has to
stay on HTTP for cert renewals.

## Firewall

When ufw is active, the script opens 80 and 443 before requesting the
certificate. After the certificate is in place it closes the plain-HTTP
backend ports nginx now fronts (7979, 7980, 5177, 8081, 8082, 8083), so
logins cannot bypass TLS. It removes only the allow-from-anywhere rules
the bare-VM installers add; rules you scoped to an address stay. The
gRPC control port 9090 stays open for agent nodes. With ufw inactive or
absent the script changes no firewall rules. If ufw status cannot be read,
the installer stops instead of reporting a successful TLS lockdown.

## Why subdomains, not path prefixes

Path-prefix proxying (`/admin/`, `/webmail/`, etc.) breaks
because the SPAs reference absolute paths in their built bundles
(`/api/...`, `/static/...`, `/assets/...`). Even with an nginx
`rewrite` to strip the prefix, the SPA's own JavaScript would
construct URLs relative to the origin root — bypassing the
prefix entirely and 404'ing on requests like `/api/info`.

A single multi-SAN cert covers all six subdomains, so this
costs nothing in cert management, and routing by Host header
needs no rewrites — exactly what each backend expects.

## Re-running

Idempotent. Re-run after a panel host upgrade or a config
change — the cert isn't re-requested if it's still valid and
already covers every requested SAN (`--keep-until-expiring`).
nginx gets a clean reload, certbot's timer keeps doing its job.

## Adding more apps

Edit the `SUBS` and `ORDER` arrays at the top of `install.sh`,
re-run. certbot detects the new SAN and re-issues; nginx picks
up the new server block.

## Backing out

```bash
sudo rm /etc/nginx/sites-enabled/phpanel
sudo systemctl reload nginx
for port in 7979 7980 5177 8081 8082 8083; do sudo ufw allow "$port/tcp"; done
```

The LE cert and certbot timer stay in place — to remove them as
well, `sudo certbot delete --cert-name panel.<base>` and
`sudo systemctl disable --now certbot.timer`.

## Why a script and not a panel subcommand

The panel binary doesn't currently know about its own host's
HTTP/TLS layer — agents own ACME for tenant domains, but the
panel itself was running on plain HTTP. Folding nginx + certbot
into the panel would mean shipping yet another long-running
ACME path duplicate to what the agent already has. The script
plus standard distro packages keep the moving pieces minimal,
lets us reuse the certbot systemd timer, and the operator can
audit the nginx config in one file.

A future iteration could move this into a `phpanel host-bootstrap`
subcommand that calls the same `internal/acme` code the agent
uses — worth doing once we want fully unattended panel-host
installs.
