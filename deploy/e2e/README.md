# PH Panel e2e feature harness

`harness.py` exercises every tenant/admin feature of a **deployed** PH Panel
against its live API (and optionally the agent host over SSH), so you can
confirm each feature still works after any deploy.

It's config-driven: point it at any e2e deployment by giving it that
deployment's details. Each test creates its own resources, asserts the
behaviour, and cleans up, so it's safe to re-run. Python 3 stdlib only — no
dependencies.

## How to use

### Prerequisites

- **Python 3.8+** (standard library only — nothing to `pip install`).
- **`dig`** on your PATH — only for the optional authoritative-resolution check
  (`dns_ns_host`). Without it, set no `dns_ns_host` and that sub-check is skipped.
- **`ssh`** + a key with access to the agent host — only for the optional
  agent-host checks (`agent_ssh`). Skip them with `--no-agent`.
- A tenant that **already exists** on the deployment, with the `domain_name`
  you point at. The harness drives that tenant's features; it does not create
  the tenant or domain.

### 1. Create your config

```bash
cd deploy/e2e
cp e2e.config.example.json e2e.config.json
$EDITOR e2e.config.json          # fill in URLs, admin/tenant passwords, domain
```

Keep `e2e.config.json` out of version control (it holds passwords) — it is
git-ignored if you add it to `.gitignore`, or keep it outside the repo and pass
an absolute path to `--config`. See the [Config](#config) table for every key.

### 2. Run it

```bash
# all features
python3 harness.py --config e2e.config.json

# just a subset (comma-separated feature names from "Features covered")
python3 harness.py --config e2e.config.json --only dns,email,subdomains

# skip the agent-host (SSH) checks — API-only
python3 harness.py --config e2e.config.json --no-agent
```

### 3. Read the result

```
PH Panel e2e harness → https://panel.example.com (domain e2e-tenant.example.com)
  PASS  auth 0.0s
  PASS  dns 8.3s
  PASS  email 0.2s
  ...
  PASS  agent-nginx 0.2s

13 passed, 0 failed, 0 skipped
```

Each line is one feature: `PASS` / `FAIL` (with the failing assertion) / `SKIP`
(e.g. agent checks when `agent_ssh` is absent or `--no-agent` is set). The
process **exit code is non-zero if any selected feature failed**, so it drops
straight into CI or a post-deploy gate:

```bash
python3 harness.py --config e2e.config.json || echo "deploy verification FAILED"
```

The harness is **safe to re-run**: every test uses unique per-run resource
names and sweeps leftovers from earlier runs before creating, then deletes what
it created.

## Config

| Key | Meaning |
|-----|---------|
| `admin_url` / `panel_url` | owner (`/api/admin`) and tenant (`/api/account`) base URLs |
| `admin_user` / `admin_pass` | owner login |
| `tenant_user` / `tenant_pass` | the tenant whose features are tested |
| `domain_name` | the tenant's domain the harness drives (must already exist) |
| `insecure_tls` | `true` to skip TLS verification (self-signed staging) |
| `test_prefix` | prefix for all created resources (default `e2e`) |
| `web_live_checks` | `true` to have the `web` test verify redirects / protected dirs / custom-404 over real HTTP against `domain_name` (needs the domain to resolve to the node); off = API-create only |
| `web_settle_attempts` / `web_settle_seconds` | retry budget for the live `web` checks while nginx reload settles (defaults 8 / 4) |
| `test_reseller` | `true` to run the `reseller` provisioning + isolation test (OPT-IN — it creates live resellers/accounts, then cleans them up) |
| `expect.email_quota_mb` | plan per-mailbox cap; enables the over-quota rejection test |
| `dns_ns_host` | (optional) the node's nameserver IP, for authoritative `dig` checks |
| `dns_settle_seconds` | wait before resolving freshly-created records (default 6) |
| `agent_ssh` | (optional) `{host,user,key}` to run host-side checks on the agent |

## Features covered

`auth`, `domains`, `dns` (CRUD + round-robin + exact-duplicate dedup +
authoritative resolution), `subdomains` (valid + empty/malformed-prefix
rejection), `email` (create + over-quota rejection), `forwarders`,
`databases` (create or plan-limit), `apps` (install WordPress via the generic
app installer + assert it serves), `apps-subdomain` (create a subdomain +
install WordPress on it via `/subdomains/{id}/apps/{slug}/install`, assert it
serves at `<prefix>.<domain>` with its own docroot, then delete the subdomain),
`apps-shared` (install WordPress twice — once on the main domain, once on a
throwaway subdomain — and assert exactly ONE database is created whose name ends
with `_shared`; proves the shared-database feature), `cron`, `web` (redirects, IP rules,
protected directories, custom error pages — with optional live HTTP verification
gated by `web_live_checks`), `runtime` (account choices +
admin built-ins), `ssl` (ssl_enabled + HTTPS reachability), `reseller` (opt-in
via `test_reseller`: provisions two resellers + an account each, asserts
cross-reseller isolation — list scoping, `not_your_account` on cross suspend /
connections, `plan_not_assignable` on an unowned plan, and a positive
own-account suspend/activate — then cleans everything up).

Agent-host checks (need `agent_ssh`): `agent-dns` (knot zone has no duplicate
records, apex NS is not self-pointing, no recent DNS-sync failures),
`agent-nginx` (`nginx -t` clean).

### `apps` feature notes

- **Prerequisites:** the WordPress manifest must be seeded on the panel (admin
  side) and `wp-cli` must be installed on the agent node.
- **Unique sub-path per run:** installs at `/{tag}-wp` (e.g. `/e2e12345-wp`)
  so re-runs never collide.  There is no generic uninstall API yet — old
  installs accumulate under distinct sub-paths and can be cleaned up manually.
- **Optional SSH check:** if `agent_ssh` is configured, the test SSHs to the
  agent host and confirms `wp-config.php` exists at
  `/home/{tenant_user}/public_html/{install_path}/wp-config.php`.  The exact
  docroot path may vary per deployment; this is a best-effort check.
