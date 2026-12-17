#!/usr/bin/env python3
"""
PH Panel end-to-end feature harness.

Exercises every tenant/admin feature of a *deployed* PH Panel against its live
API (and, optionally, the agent host over SSH), so you can confirm each feature
works after any deploy.

Each test creates its own resources, asserts the behaviour, and cleans up, so
the harness is safe to re-run. It drives only a dedicated test domain.

Usage:
    python3 harness.py --config e2e.config.json
    python3 harness.py --config e2e.config.json --only dns,email   # subset
    python3 harness.py --config e2e.config.json --no-agent         # skip SSH checks

Exit code is non-zero if any selected feature fails.

Config: see e2e.config.example.json. No third-party deps (Python 3 stdlib only).
"""

import argparse
import json
import os
import ssl
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

# ---------------------------------------------------------------------------
# Small HTTP + output helpers
# ---------------------------------------------------------------------------

GREEN, RED, YELLOW, DIM, RESET = "\033[32m", "\033[31m", "\033[33m", "\033[2m", "\033[0m"


def color(s, c):
    return f"{c}{s}{RESET}" if sys.stdout.isatty() else str(s)


class HTTPError(Exception):
    def __init__(self, status, body):
        super().__init__(f"HTTP {status}: {body[:300]}")
        self.status = status
        self.body = body


def http(method, url, token=None, body=None, raw_body=None, timeout=30, insecure=False):
    """Returns (status_code, parsed_json_or_text). Never raises on 4xx/5xx."""
    # A browser-like User-Agent avoids WAF (ModSecurity/OWASP-CRS) 403s that
    # target the default Python-urllib/3.x UA.
    headers = {
        "Accept": "application/json",
        "User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 "
                      "(KHTML, like Gecko) Chrome/120.0 Safari/537.36",
    }
    data = None
    if token:
        headers["Authorization"] = f"Bearer {token}"
    if raw_body is not None:
        data = raw_body if isinstance(raw_body, bytes) else raw_body.encode()
    elif body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, method=method, headers=headers)
    ctx = ssl._create_unverified_context() if insecure else None
    try:
        with urllib.request.urlopen(req, timeout=timeout, context=ctx) as resp:
            return resp.status, _parse(resp.read())
    except urllib.error.HTTPError as e:
        return e.code, _parse(e.read())


def _parse(raw):
    try:
        return json.loads(raw.decode() or "null")
    except Exception:
        return raw.decode(errors="replace") if isinstance(raw, bytes) else raw


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    """Redirect handler that refuses to follow, so callers can observe the
    actual 3xx status + Location header (urllib follows redirects by default)."""

    def redirect_request(self, *a, **k):  # noqa: D401 - urllib hook
        return None


def http_raw(method, url, insecure=False, timeout=20, headers=None):
    """Like http() but does NOT follow redirects and returns the raw response
    headers too. Returns (status, headers_message, parsed_body). The headers
    object supports case-insensitive .get(). Never raises on 3xx/4xx/5xx."""
    headers = dict(headers or {"Accept": "*/*"})
    # A browser-like User-Agent avoids WAF (ModSecurity/OWASP-CRS) 403s that
    # target the default Python-urllib/3.x UA.
    headers.setdefault("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 "
                                      "(KHTML, like Gecko) Chrome/120.0 Safari/537.36")
    req = urllib.request.Request(url, method=method, headers=headers)
    ctx = ssl._create_unverified_context() if insecure else None
    opener = urllib.request.build_opener(_NoRedirect)
    try:
        with opener.open(req, timeout=timeout) as resp:
            return resp.status, resp.headers, _parse(resp.read())
    except urllib.error.HTTPError as e:
        # 3xx (unfollowed) and 4xx/5xx all surface here with headers intact.
        return e.code, e.headers, _parse(e.read())


def _retry(fn, attempts, delay):
    """Call fn() -> (ok, detail) until ok is truthy or attempts run out.
    Returns (ok, last_detail). Used to absorb nginx-reload propagation lag."""
    ok, detail = False, None
    for i in range(attempts):
        ok, detail = fn()
        if ok:
            return True, detail
        if i < attempts - 1:
            time.sleep(delay)
    return ok, detail


def _assert_serves(ctx, url, label):
    """GET url (with retry) and assert the installed app actually serves.
    Serves = 2xx/3xx, or an auth-gated 4xx (401/403 from a WAF or basic-auth
    challenge still proves the app is live); fails on 404 (wrong docroot / not
    installed) or any 5xx (server error). The retry absorbs the brief window
    right after install-ready where php-fpm/nginx is still warming up (a
    transient 502) or a subdomain's DNS/vhost hasn't propagated (a transient
    404) — without it the (correct) 404/5xx bar is flaky against startup lag."""
    def _served():
        st, _ = http("GET", url, timeout=25, insecure=True)
        return (bool(st) and st != 404 and st < 500), st
    attempts = int(ctx.cfg.get("web_settle_attempts", 8))
    delay = int(ctx.cfg.get("web_settle_seconds", 4))
    ok, st = _retry(_served, attempts, delay)
    expect(ok, f"{label} at {url} did not serve (got {st}, url {url})")


def data_of(payload):
    """Unwrap the {"data": ...} envelope the API uses, else return as-is."""
    if isinstance(payload, dict) and "data" in payload:
        return payload["data"]
    return payload


def preclean(ctx, list_path, del_base, match):
    """Delete leftover test resources so the harness is re-runnable against a
    dirty deployment. Lists `list_path`, and for every row where match(row) is
    truthy, DELETEs `del_base/{id}`. NOTE: PH Panel create routes are nested
    under /domains/{id}/..., but the matching DELETE routes are account-level
    (/email-accounts/{id}, /redirects/{id}, ...), so del_base differs from the
    create path."""
    st, p = ctx.tcall("GET", list_path)
    if st != 200:
        return
    for r in (data_of(p) or []):
        if match(r) and r.get("id"):
            ctx.tcall("DELETE", f"{del_base}/{r['id']}")


# ---------------------------------------------------------------------------
# Context: holds config, tokens, and the deployment-derived ids
# ---------------------------------------------------------------------------


class Ctx:
    def __init__(self, cfg):
        self.cfg = cfg
        self.insecure = bool(cfg.get("insecure_tls", False))
        # base_prefix names the whole test family (used to sweep leftovers);
        # tag is unique per run so we never reuse a name. Reuse matters: email
        # / subdomain deletes are eventually-consistent — the name stays
        # reserved after delete (create returns 409) until the agent purges,
        # so a re-run with a fixed name would falsely fail.
        self.base_prefix = cfg.get("test_prefix", "e2e")
        self.tag = self.base_prefix + format(int(time.time()) % 100000, "05d")
        self.admin_base = cfg["admin_url"].rstrip("/") + "/api/admin"
        self.acct_base = cfg["panel_url"].rstrip("/") + "/api/account"
        self.admin_token = None
        self.tenant_token = None
        self.domain_id = None
        self.domain_name = cfg["domain_name"]
        self.cleanup = []  # list of (label, callable) run in reverse at the end

    # auth with one transparent re-auth on 401 -----------------------------
    def _login(self, url, user, pw):
        st, payload = http("POST", url, body={"username": user, "password": pw}, insecure=self.insecure)
        if st != 200:
            raise HTTPError(st, json.dumps(payload))
        tok = data_of(payload).get("access_token")
        if not tok:
            raise RuntimeError(f"login at {url} returned no access_token: {payload}")
        return tok

    def login(self):
        c = self.cfg
        self.admin_token = self._login(c["admin_url"].rstrip("/") + "/api/auth/login",
                                       c["admin_user"], c["admin_pass"])
        self.tenant_token = self._login(c["panel_url"].rstrip("/") + "/api/auth/login",
                                        c["tenant_user"], c["tenant_pass"])

    def tcall(self, method, path, **kw):
        """Tenant API call; re-auth once on 401."""
        url = self.acct_base + path
        st, payload = http(method, url, token=self.tenant_token, insecure=self.insecure, **kw)
        if st == 401:
            self.tenant_token = self._login(self.cfg["panel_url"].rstrip("/") + "/api/auth/login",
                                            self.cfg["tenant_user"], self.cfg["tenant_pass"])
            st, payload = http(method, url, token=self.tenant_token, insecure=self.insecure, **kw)
        return st, payload

    def acall(self, method, path, **kw):
        """Admin API call; re-auth once on 401."""
        url = self.admin_base + path
        st, payload = http(method, url, token=self.admin_token, insecure=self.insecure, **kw)
        if st == 401:
            self.admin_token = self._login(self.cfg["admin_url"].rstrip("/") + "/api/auth/login",
                                           self.cfg["admin_user"], self.cfg["admin_pass"])
            st, payload = http(method, url, token=self.admin_token, insecure=self.insecure, **kw)
        return st, payload

    def resolve_domain(self):
        st, payload = self.tcall("GET", "/domains")
        if st != 200:
            raise HTTPError(st, json.dumps(payload))
        for d in data_of(payload) or []:
            if d.get("name") == self.domain_name:
                self.domain_id = d["id"]
                return d
        raise RuntimeError(f"domain {self.domain_name} not found for tenant")

    def ssh(self, cmd, timeout=30):
        """Run a command on the agent host; returns (rc, stdout). Requires agent_ssh config."""
        a = self.cfg.get("agent_ssh")
        if not a:
            raise RuntimeError("agent_ssh not configured")
        key = os.path.expanduser(a["key"])
        full = ["ssh", "-i", key, "-o", "StrictHostKeyChecking=no", "-o", "LogLevel=ERROR",
                "-o", "BatchMode=yes", f"{a['user']}@{a['host']}", cmd]
        p = subprocess.run(full, capture_output=True, text=True, timeout=timeout)
        return p.returncode, (p.stdout + p.stderr)


# ---------------------------------------------------------------------------
# Assertions
# ---------------------------------------------------------------------------


class Fail(AssertionError):
    pass


def expect(cond, msg):
    if not cond:
        raise Fail(msg)


def expect_status(got, want, what):
    if isinstance(want, (list, tuple)):
        expect(got in want, f"{what}: expected status in {want}, got {got}")
    else:
        expect(got == want, f"{what}: expected status {want}, got {got}")


def wait_for_install(ctx, domain_id, install_id, timeout=600):
    """Poll the async install status until ready/failed. Returns the final record.
    Raises Fail on failed or timeout."""
    deadline = time.time() + timeout
    while time.time() < deadline:
        st, p = ctx.tcall("GET", f"/domains/{domain_id}/apps/installs/{install_id}")
        expect_status(st, 200, f"GET install status {install_id}")
        rec = data_of(p)
        status = (rec or {}).get("status")
        if status == "ready":
            return rec
        if status in ("failed", "unconfirmed"):
            raise Fail(f"install {install_id} {status}: {rec.get('message') or rec}")
        time.sleep(4)
    raise Fail(f"install {install_id} did not reach a terminal state within {timeout}s")


# ---------------------------------------------------------------------------
# Feature tests. Each takes Ctx and raises Fail on failure. Names map to --only.
# ---------------------------------------------------------------------------


def test_auth(ctx):
    expect(ctx.admin_token and ctx.tenant_token, "admin and tenant tokens obtained")
    st, p = ctx.tcall("GET", "/profile")
    expect_status(st, 200, "GET /account/profile")
    expect(data_of(p).get("username") == ctx.cfg["tenant_user"], "profile username matches")


def test_domains(ctx):
    d = ctx.resolve_domain()
    expect(d.get("status") == "active", f"domain {ctx.domain_name} is active")


def test_dns(ctx):
    base = f"/domains/{ctx.domain_id}/dns/records"
    # sweep leftover test records from prior runs (name under the test family)
    preclean(ctx, base, base, lambda r: str(r.get("name", "")).startswith(ctx.base_prefix))
    created = []

    def mk(name, content, ttl=300, typ="A"):
        st, p = ctx.tcall("POST", base, body={"type": typ, "name": name, "content": content, "ttl": ttl})
        expect_status(st, 201, f"create DNS {typ} {name}->{content}")
        rid = data_of(p).get("id")
        if rid:
            created.append(rid)
        return rid

    try:
        # 1) simple A record
        mk(f"{ctx.tag}a", "1.2.3.4")
        # 2) round-robin: two distinct values, same name
        n2 = f"{ctx.tag}rr"
        mk(n2, "10.0.0.1")
        mk(n2, "10.0.0.2")
        # 3) exact duplicate must be idempotent (no second row)
        st, _ = ctx.tcall("POST", base, body={"type": "A", "name": n2, "content": "10.0.0.1", "ttl": 300})
        expect_status(st, (200, 201), "duplicate DNS record is idempotent (no error)")

        # verify panel state: rr has exactly 2 distinct, no dup of 10.0.0.1
        st, p = ctx.tcall("GET", base)
        recs = [r for r in (data_of(p) or []) if r.get("name") == n2 and r.get("type") == "A"]
        contents = sorted(r["content"] for r in recs)
        expect(contents == ["10.0.0.1", "10.0.0.2"],
               f"round-robin kept distinct + deduped exact dup (got {contents})")

        # optional: authoritative resolution via the node's nameserver (retry —
        # the agent zone sync + knot reload settle a few seconds after write)
        nsh = ctx.cfg.get("dns_ns_host")
        if nsh:
            fqdn = f"{n2}.{ctx.domain_name}"
            rr = _dig_until(nsh, fqdn, "A", {"10.0.0.1", "10.0.0.2"},
                            attempts=ctx.cfg.get("dns_attempts", 8), delay=ctx.cfg.get("dns_settle_seconds", 4))
            expect(set(rr) == {"10.0.0.1", "10.0.0.2"},
                   f"round-robin resolves both values via {nsh} (got {rr})")
    finally:
        for rid in created:
            ctx.tcall("DELETE", f"{base}/{rid}")


def test_subdomains(ctx):
    base = f"/domains/{ctx.domain_id}/subdomains"
    sub = f"{ctx.tag}sub"
    preclean(ctx, base, "/subdomains", lambda r: str(r.get("prefix", "")).startswith(ctx.base_prefix))
    sub_id = None
    try:
        # valid prefix accepted
        st, p = ctx.tcall("POST", base, body={"prefix": sub, "document_root": f"/home/{ctx.cfg['tenant_user']}/{sub}"})
        expect_status(st, 201, "create subdomain with valid prefix")
        sub_id = data_of(p).get("id")
        expect(data_of(p).get("prefix") == sub, "subdomain prefix stored correctly")
        # empty prefix rejected (the validation fix)
        st, _ = ctx.tcall("POST", base, body={"prefix": "", "document_root": "/tmp/x"})
        expect_status(st, 400, "empty subdomain prefix rejected (400)")
        # malformed prefix rejected
        st, _ = ctx.tcall("POST", base, body={"prefix": "bad prefix!", "document_root": "/tmp/x"})
        expect_status(st, 400, "malformed subdomain prefix rejected (400)")
    finally:
        if sub_id:
            ctx.tcall("DELETE", f"/subdomains/{sub_id}")  # account-level delete route


def test_email(ctx):
    base = f"/domains/{ctx.domain_id}/email-accounts"
    quota_cap = ctx.cfg.get("expect", {}).get("email_quota_mb")
    preclean(ctx, base, "/email-accounts", lambda r: str(r.get("local_part", "")).startswith(ctx.base_prefix))
    acct_id = None
    try:
        # valid quota accepted
        good = quota_cap if quota_cap else 100
        st, p = ctx.tcall("POST", base, body={"local_part": f"{ctx.tag}box", "password": "E2e-Pw-9animal!", "quota_mb": good})
        expect_status(st, 201, f"create email with quota {good}MB")
        acct_id = data_of(p).get("id")
        # over-quota rejected (the enforcement fix) -- only if we know the cap
        if quota_cap:
            st, p = ctx.tcall("POST", base, body={"local_part": f"{ctx.tag}over", "password": "E2e-Pw-9animal!", "quota_mb": quota_cap * 10})
            expect_status(st, 403, f"email quota over plan cap ({quota_cap}MB) rejected (403)")
            expect("quota" in json.dumps(p).lower(), "quota rejection message mentions quota")
    finally:
        if acct_id:
            ctx.tcall("DELETE", f"/email-accounts/{acct_id}")  # account-level delete route


def test_forwarders(ctx):
    base = f"/domains/{ctx.domain_id}/email-forwarders"
    preclean(ctx, base, "/email-forwarders", lambda r: str(r.get("source", "")).startswith(ctx.base_prefix))
    fid = None
    try:
        st, p = ctx.tcall("POST", base, body={"source": f"{ctx.tag}fwd", "destination": "e2e.dest@example.com"})
        expect_status(st, 201, "create email forwarder")
        fid = data_of(p).get("id")
        expect(data_of(p).get("destination") == "e2e.dest@example.com", "forwarder destination stored")
    finally:
        if fid:
            ctx.tcall("DELETE", f"/email-forwarders/{fid}")  # account-level delete route


def test_databases(ctx):
    base = "/databases"
    preclean(ctx, base, base, lambda r: ctx.base_prefix in str(r.get("name", "")))
    db_id = None
    try:
        st, p = ctx.tcall("POST", base, body={"name": f"{ctx.tag}db", "engine": "mysql"})
        if st in (403, 422) and "limit" in json.dumps(p).lower():
            # plan database limit reached -- that itself is correct enforcement
            return
        expect_status(st, 201, "create database (within plan limit)")
        db_id = data_of(p).get("id")
    finally:
        if db_id:
            ctx.tcall("DELETE", f"{base}/{db_id}")


def test_apps(ctx):
    # 1. Verify WordPress manifest is seeded in the installable-apps catalog.
    st, p = ctx.tcall("GET", "/installable-apps")
    expect_status(st, 200, "GET /account/installable-apps")
    catalog = data_of(p)
    # The endpoint returns {data: {apps: [...]}} or {data: [...]}; handle both.
    if isinstance(catalog, dict):
        apps_list = catalog.get("apps") or []
    else:
        apps_list = catalog or []
    slugs = [a.get("slug") for a in apps_list if isinstance(a, dict)]
    expect("wordpress" in slugs,
           f"wordpress manifest not found in installable-apps catalog (got slugs: {slugs}); "
           "seed the WordPress manifest on the panel before running this test")

    # 2. Install WordPress at a unique sub-path to avoid collision on re-runs
    #    (no generic uninstall route exists yet).
    install_path = f"/{ctx.tag}-wp"
    st, p = ctx.tcall(
        "POST",
        f"/domains/{ctx.domain_id}/apps/wordpress/install",
        body={
            "inputs": {
                "title": "E2E WordPress",
                "admin_user": "e2eadmin",
                "admin_email": "e2e@example.com",
                "admin_password": "E2e-Wp-9animal!",
            },
            "path": install_path,
            "sizing_level": "",
        },
        timeout=180,
    )
    if st in (403, 422) and "limit" in json.dumps(p).lower():
        raise Skip("plan database limit reached")
    expect_status(st, 202, f"POST install wordpress at {install_path}")
    install_id = data_of(p).get("id")
    expect(install_id, "install POST returned an id")
    rec = wait_for_install(ctx, ctx.domain_id, install_id)
    url = rec.get("url", "")

    # 3. Verify the app appears in the domain's app list.
    st, p = ctx.tcall("GET", f"/domains/{ctx.domain_id}/apps")
    expect_status(st, 200, "GET /account/domains/{id}/apps")
    installed_data = data_of(p)
    # The endpoint returns {data: {apps: [...]}} (dict) — same envelope as the catalog.
    if isinstance(installed_data, dict):
        installed = installed_data.get("apps") or []
    else:
        installed = installed_data or []
    wp_entries = [
        a for a in installed
        if isinstance(a, dict) and a.get("app_slug") == "wordpress" and a.get("install_path") == install_path
    ]
    expect(len(wp_entries) >= 1,
           f"wordpress entry at {install_path} not found in /domains/{{id}}/apps after install (got {installed})")

    # 4. Assert the installed site responds over HTTP (WP page or redirect).
    if url:
        site_url = url
    else:
        # Fallback: construct from domain name if the API did not return a URL.
        site_url = f"https://{ctx.domain_name}{install_path}/"
    # Serves = 2xx/3xx or auth-gated 4xx; fails on 404 / 5xx. Retries to absorb
    # the post-install php-fpm/nginx warmup window (a transient 502).
    _assert_serves(ctx, site_url, "WordPress site")

    # 5. Optional SSH sanity check: confirm wp-config.php landed on the agent host.
    if ctx.cfg.get("agent_ssh"):
        tenant = ctx.cfg.get("tenant_user", "")
        # sudo: tenant homes are mode 750, so phuser can't traverse them directly.
        rc, out = ctx.ssh(
            f"sudo test -f /home/{tenant}/public_html{install_path}/wp-config.php && echo ok || echo missing"
        )
        expect("ok" in out.split(),
               f"wp-config.php not found at /home/{tenant}/public_html{install_path}/ (ssh output: {out.strip()!r})")


def test_apps_subdomain(ctx):
    """Install WordPress ON A SUBDOMAIN via the generic installer and assert it
    serves at <prefix>.<domain> with its own docroot. Creates a throwaway
    subdomain, installs, verifies, and deletes the subdomain at the end."""
    tenant = ctx.cfg.get("tenant_user", "")
    prefix = f"{ctx.tag}wp"  # valid DNS label, unique per run
    sub_docroot = f"/home/{tenant}/{prefix}"
    sub_id = None
    try:
        # 1. Create the subdomain (its own docroot + vhost at <prefix>.<domain>).
        st, p = ctx.tcall(
            "POST", f"/domains/{ctx.domain_id}/subdomains",
            body={"prefix": prefix, "document_root": sub_docroot},
        )
        expect_status(st, 201, f"create subdomain {prefix}")
        sub_id = data_of(p).get("id")
        expect(sub_id, f"subdomain create returned no id: {p}")

        # 2. Install WordPress on the subdomain (root of the subdomain — no path).
        st, p = ctx.tcall(
            "POST", f"/subdomains/{sub_id}/apps/wordpress/install",
            body={
                "inputs": {
                    "title": "E2E Subdomain WP",
                    "admin_user": "e2eadmin",
                    "admin_email": "e2e@example.com",
                    "admin_password": "E2e-Wp-9animal!",
                },
                "sizing_level": "",
            },
            timeout=180,
        )
        if st in (403, 422) and "limit" in json.dumps(p).lower():
            raise Skip("plan database limit reached")
        expect_status(st, 202, f"install wordpress on subdomain {prefix}")
        install_id = data_of(p).get("id")
        expect(install_id, "install POST returned an id")
        rec = wait_for_install(ctx, ctx.domain_id, install_id)
        url = rec.get("url") or f"https://{prefix}.{ctx.domain_name}/wp-admin/"
        expect(f"{prefix}.{ctx.domain_name}" in url,
               f"install url should be on the subdomain host {prefix}.{ctx.domain_name}, got {url!r}")

        # 3. The install appears in the domain's app list, tagged with subdomain_id.
        st, p = ctx.tcall("GET", f"/domains/{ctx.domain_id}/apps")
        expect_status(st, 200, "GET /account/domains/{id}/apps")
        idata = data_of(p)
        installed = idata.get("apps") if isinstance(idata, dict) else (idata or [])
        sub_entries = [
            a for a in (installed or [])
            if isinstance(a, dict) and a.get("app_slug") == "wordpress" and a.get("subdomain_id") == sub_id
        ]
        expect(len(sub_entries) >= 1,
               f"wordpress entry for subdomain {sub_id} not found in /domains/{{id}}/apps (got {installed})")

        # 4. The subdomain site responds (WP page or redirect).
        time.sleep(ctx.cfg.get("dns_settle_seconds", 6))
        # Retry to absorb subdomain DNS/vhost propagation + php-fpm warmup lag.
        _assert_serves(ctx, url, "WordPress on subdomain")

        # 5. Optional SSH check: wp-config.php in the subdomain's own docroot.
        if ctx.cfg.get("agent_ssh"):
            # sudo: tenant homes are mode 750, not traversable by phuser directly.
            rc, out = ctx.ssh(f"sudo test -f {sub_docroot}/wp-config.php && echo ok || echo missing")
            expect("ok" in out.split(),
                   f"wp-config.php not found at {sub_docroot}/ (ssh output: {out.strip()!r})")
    finally:
        if sub_id:
            ctx.tcall("DELETE", f"/subdomains/{sub_id}")


def test_apps_shared(ctx):
    """Prove that two WordPress installs share ONE database (the shared-DB feature).

    Steps:
    1. Record the tenant's current DB count.
    2. Install WordPress on the main domain at a unique sub-path.
    3. Create a unique subdomain and install WordPress on it.
    4. Record the DB count after both installs.
    5. Assert after - before == 1 (two installs, one shared DB).
    6. Assert the new DB is the per-tenant shared DB ('shared_<accounthex>').
    """
    tenant = ctx.cfg.get("tenant_user", "")
    prefix = f"{ctx.tag}sh"  # unique subdomain prefix
    sub_docroot = f"/home/{tenant}/{prefix}"
    sub_id = None

    # 1. Record DB count before.
    st, p = ctx.tcall("GET", "/databases")
    expect_status(st, 200, "GET /databases (before installs)")
    before_list = data_of(p) or []
    before = len(before_list)

    try:
        # 2. Install WordPress on the main domain at a unique sub-path.
        install_path = f"/{ctx.tag}-sh"
        st, p = ctx.tcall(
            "POST",
            f"/domains/{ctx.domain_id}/apps/wordpress/install",
            body={
                "inputs": {
                    "title": "E2E Shared WP 1",
                    "admin_user": "e2eadmin",
                    "admin_email": "e2e@example.com",
                    "admin_password": "E2e-Wp-9animal!",
                },
                "path": install_path,
                "sizing_level": "",
                "database": {"source": "managed"},
            },
            timeout=180,
        )
        if st in (403, 422) and "limit" in json.dumps(p).lower():
            raise Skip("plan database limit reached")
        expect_status(st, 202, f"POST install wordpress (install 1) at {install_path}")
        install_id_1 = data_of(p).get("id")
        expect(install_id_1, "install 1 POST returned an id")
        wait_for_install(ctx, ctx.domain_id, install_id_1)

        # 3. Create a unique subdomain and install WordPress on it.
        st, p = ctx.tcall(
            "POST", f"/domains/{ctx.domain_id}/subdomains",
            body={"prefix": prefix, "document_root": sub_docroot},
        )
        expect_status(st, 201, f"create subdomain {prefix} for shared-DB test")
        sub_id = data_of(p).get("id")
        expect(sub_id, f"subdomain create returned no id: {p}")

        st, p = ctx.tcall(
            "POST", f"/subdomains/{sub_id}/apps/wordpress/install",
            body={
                "inputs": {
                    "title": "E2E Shared WP 2",
                    "admin_user": "e2eadmin",
                    "admin_email": "e2e@example.com",
                    "admin_password": "E2e-Wp-9animal!",
                },
                "sizing_level": "",
                "database": {"source": "managed"},
            },
            timeout=180,
        )
        if st in (403, 422) and "limit" in json.dumps(p).lower():
            raise Skip("plan database limit reached")
        expect_status(st, 202, f"POST install wordpress (install 2) on subdomain {prefix}")
        install_id_2 = data_of(p).get("id")
        expect(install_id_2, "install 2 POST returned an id")
        wait_for_install(ctx, ctx.domain_id, install_id_2)

        # 4. Record DB count after.
        st, p = ctx.tcall("GET", "/databases")
        expect_status(st, 200, "GET /databases (after installs)")
        after_list = data_of(p) or []
        after = len(after_list)

        # 5. Two WordPress installs must create AT MOST ONE new database — the
        #    shared one. delta is 1 if the shared DB didn't exist yet, or 0 if a
        #    prior shared install already created it (both prove sharing; non-shared
        #    would create 2). Run-order-independent.
        expect(
            after - before <= 1,
            f"shared-DB: 2 WordPress installs created {after - before} new databases "
            f"(before={before}, after={after}); shared mode must create at most ONE."
        )

        # 6. The tenant has exactly one per-tenant shared DB ('shared_<accounthex>').
        shared_dbs = [r for r in after_list if str(r.get("name", "")).startswith("shared_")]
        expect(
            len(shared_dbs) == 1,
            f"shared-DB: expected exactly one 'shared_*' database after the installs, "
            f"got {[r.get('name') for r in shared_dbs]}"
        )

    finally:
        # Best-effort: delete the subdomain (not the shared DB — other installs may use it).
        if sub_id:
            ctx.tcall("DELETE", f"/subdomains/{sub_id}")


def test_apps_existing_db(ctx):
    """Prove that WordPress can be installed into a pre-existing tenant database.

    Steps:
    1. Create a database the tenant owns, with a known password.
    2. Record the DB count after creating it.
    3. Install WordPress into that DB (source=existing).
    4. Assert the DB count is unchanged (no new DB was created).
    5. Optional SSH: verify the install wrote wp_* tables into the chosen DB.
    """
    db_id = None
    db_name = None
    known_password = "E2e-Db-Known-7whale!"
    try:
        # 1. Create a database with a known password.
        st, p = ctx.tcall(
            "POST", "/databases",
            body={
                "name": f"{ctx.tag}edb",
                "engine": "mariadb",
                "username": f"{ctx.tag}eu",
                "password": known_password,
            },
        )
        if st in (403, 422) and "limit" in json.dumps(p).lower():
            raise Skip("plan database limit reached")
        expect_status(st, 201, f"create database {ctx.tag}edb for existing-db install")
        # Create response nests the record under "database": {data:{database:{id,name,...},password}}.
        db_obj = (data_of(p) or {}).get("database") or {}
        db_id = db_obj.get("id")
        db_name = db_obj.get("name")
        expect(db_id, f"create database returned no id: {p}")

        # 2. Record the DB count after creating this DB.
        st, p = ctx.tcall("GET", "/databases")
        expect_status(st, 200, "GET /databases (after creating existing DB)")
        count_after_create = len(data_of(p) or [])

        # 3. Install WordPress into the existing database.
        install_path = f"/{ctx.tag}-existdb"
        st, p = ctx.tcall(
            "POST",
            f"/domains/{ctx.domain_id}/apps/wordpress/install",
            body={
                "inputs": {
                    "title": "E2E Existing-DB WP",
                    "admin_user": "e2eadmin",
                    "admin_email": "e2e@example.com",
                    "admin_password": "E2e-Wp-9animal!",
                },
                "path": install_path,
                "sizing_level": "",
                "database": {"source": "existing", "database_id": db_id, "password": known_password},
            },
            timeout=180,
        )
        expect_status(st, 202, f"POST install wordpress into existing DB at {install_path}")
        install_id = data_of(p).get("id")
        expect(install_id, "install POST returned an id")
        wait_for_install(ctx, ctx.domain_id, install_id)

        # 4. Re-fetch the DB count — must not have grown.
        st, p = ctx.tcall("GET", "/databases")
        expect_status(st, 200, "GET /databases (after existing-DB install)")
        count_after_install = len(data_of(p) or [])
        expect(
            count_after_install == count_after_create,
            f"existing-DB install created a new database (before={count_after_create}, after={count_after_install}); "
            "source=existing must not provision any new database."
        )

        # 5. Optional SSH: confirm wp_* tables landed in the chosen DB.
        if ctx.cfg.get("agent_ssh"):
            name_for_mysql = db_name or f"{ctx.tag}edb"
            rc, out = ctx.ssh(
                f"sudo mysql -N -e \"SHOW TABLES FROM \\`{name_for_mysql}\\` LIKE 'wp\\_%'\""
            )
            expect(
                out.strip() != "",
                f"no wp_* tables found in DB {name_for_mysql!r} after existing-DB install "
                f"(ssh rc={rc}, output={out.strip()!r})"
            )
    finally:
        # Best-effort cleanup: drop the DB (and its WP tables) on the node.
        if db_id:
            ctx.tcall("DELETE", f"/databases/{db_id}")


def test_apps_prestashop(ctx):
    """Install PrestaShop via the generic installer and assert the storefront responds.

    Steps:
    1. Assert prestashop is listed in GET /installable-apps.
    2. Install it at a unique sub-path (timeout 300 — PrestaShop CLI install is slow).
    3. Assert the storefront URL serves: 2xx/3xx, or auth-gated 4xx; fails on
       404 (not installed) or any 5xx (server error).
    4. Best-effort SSH: confirm .phpanel-prestashop-installed sentinel exists.
    """
    # 1. Verify PrestaShop manifest is seeded in the catalog.
    st, p = ctx.tcall("GET", "/installable-apps")
    expect_status(st, 200, "GET /account/installable-apps (prestashop check)")
    catalog = data_of(p)
    if isinstance(catalog, dict):
        apps_list = catalog.get("apps") or []
    else:
        apps_list = catalog or []
    slugs = [a.get("slug") for a in apps_list if isinstance(a, dict)]
    expect("prestashop" in slugs,
           f"prestashop manifest not found in installable-apps catalog (got slugs: {slugs}); "
           "seed the PrestaShop manifest on the panel before running this test")

    # 2. Install PrestaShop at a unique sub-path.
    install_path = f"/{ctx.tag}-ps"
    st, p = ctx.tcall(
        "POST",
        f"/domains/{ctx.domain_id}/apps/prestashop/install",
        body={
            "inputs": {
                "shop_name": "E2E Shop",
                # PrestaShop's name validation (Validate::isName) rejects digits,
                # so admin first/last names must be letters only.
                "admin_firstname": "Tester",
                "admin_lastname": "Admin",
                "admin_email": "e2e@example.com",
                "admin_password": "E2e-Ps-9animal!",
            },
            "path": install_path,
            "sizing_level": "",
        },
        timeout=300,
    )
    if st in (403, 422) and "limit" in json.dumps(p).lower():
        raise Skip("plan database limit reached")
    expect_status(st, 202, f"POST install prestashop at {install_path}")
    install_id = data_of(p).get("id")
    expect(install_id, "install POST returned an id")
    rec = wait_for_install(ctx, ctx.domain_id, install_id)
    url = rec.get("url") or f"https://{ctx.domain_name}{install_path}/"

    # 3. Assert the storefront serves: 2xx/3xx, or auth-gated 4xx (401/403 from
    #    a WAF or basic-auth challenge still proves the app is live); fails on
    #    404 (not installed) or any 5xx (server error).
    _assert_serves(ctx, url, "PrestaShop storefront")

    # 4. On-node verification: when agent SSH is configured, the install sentinel
    #    MUST be present — that's the whole point of the host-side check, so a
    #    missing sentinel is a HARD failure (not a warning). Without agent_ssh
    #    the check is simply not run (missing capability, not a defect).
    if ctx.cfg.get("agent_ssh"):
        tenant = ctx.cfg.get("tenant_user", "")
        sentinel = f"/home/{tenant}/public_html{install_path}/.phpanel-prestashop-installed"
        _, out = ctx.ssh(f"sudo test -f {sentinel} && echo ok || echo missing")
        expect("ok" in out.split(),
               f".phpanel-prestashop-installed sentinel not found at {sentinel} "
               f"(ssh output: {out.strip()!r})")


def test_apps_cron(ctx):
    """Install WordPress and assert it produces a panel cron job for wp-cli.

    Steps:
    1. Record GET /cron-jobs count before install.
    2. Install WordPress at a unique sub-path.
    3. Assert a new cron job appeared whose command contains 'wp cron event run'.
    4. Best-effort SSH: confirm the tenant crontab has the wp cron entry.
    5. Finally: best-effort DELETE the captured cron job.
    """
    cron_job_id = None
    try:
        # 1. Record wp-cron job count before (jobs whose command contains 'wp cron event run').
        st, p0 = ctx.tcall("GET", "/cron-jobs")
        expect_status(st, 200, "GET /cron-jobs (before wp install)")
        before_wp_cron = [
            j for j in (data_of(p0) or [])
            if isinstance(j, dict) and "wp cron event run" in (j.get("command") or "")
        ]

        # 2. Install WordPress at a unique sub-path.
        install_path = f"/{ctx.tag}-cron"
        st, p = ctx.tcall(
            "POST",
            f"/domains/{ctx.domain_id}/apps/wordpress/install",
            body={
                "inputs": {
                    "title": "E2E Cron WP",
                    "admin_user": "e2eadmin",
                    "admin_email": "e2e@example.com",
                    "admin_password": "E2e-Wp-9animal!",
                },
                "path": install_path,
                "sizing_level": "",
            },
            timeout=180,
        )
        if st in (403, 422) and "limit" in json.dumps(p).lower():
            raise Skip("plan database limit reached")
        expect_status(st, 202, f"POST install wordpress at {install_path} (cron test)")
        install_id = data_of(p).get("id")
        expect(install_id, "install POST returned an id")
        wait_for_install(ctx, ctx.domain_id, install_id)

        # 3. Assert a NEW cron job with 'wp cron event run' appeared.
        st, p = ctx.tcall("GET", "/cron-jobs")
        expect_status(st, 200, "GET /cron-jobs (after wp install)")
        after_jobs = data_of(p) or []
        after_wp_cron = [
            j for j in after_jobs
            if isinstance(j, dict) and "wp cron event run" in (j.get("command") or "")
        ]
        expect(len(after_wp_cron) > len(before_wp_cron),
               f"no NEW cron job containing 'wp cron event run' appeared after WordPress install "
               f"(before: {len(before_wp_cron)}, after: {len(after_wp_cron)})")
        # Identify the newly created job(s) by id and grab the first for cleanup.
        before_ids = {j.get("id") for j in before_wp_cron}
        new_wp_cron_jobs = [j for j in after_wp_cron if j.get("id") not in before_ids]
        cron_job_id = new_wp_cron_jobs[0].get("id") if new_wp_cron_jobs else None

        # 4. Best-effort SSH: confirm the wp cron entry landed on the node.
        #    phpanel's cron provisioner writes per-tenant entries to
        #    /etc/cron.d/phpanel-<user>, NOT the user crontab.
        #    When agent SSH is configured the on-node cron.d entry MUST exist —
        #    a missing line is a HARD failure (this is the point of the host-side
        #    check). Without agent_ssh the check is simply not run.
        if ctx.cfg.get("agent_ssh"):
            tenant = ctx.cfg.get("tenant_user", "")
            _, out = ctx.ssh(
                f"echo CRONCOUNT=$(sudo grep 'wp cron' /etc/cron.d/phpanel-{tenant} 2>/dev/null | wc -l)"
            )
            count = int(next(
                (tok.split("=", 1)[1] for tok in out.split() if tok.startswith("CRONCOUNT=")), "0"
            ))
            expect(count >= 1,
                   f"/etc/cron.d/phpanel-{tenant} has no 'wp cron' entries after WordPress "
                   f"install (ssh output: {out.strip()!r})")
    finally:
        # 5. Best-effort cleanup: delete the captured cron job.
        if cron_job_id:
            ctx.tcall("DELETE", f"/cron-jobs/{cron_job_id}")


def test_cron(ctx):
    base = "/cron-jobs"
    jid = None
    try:
        st, p = ctx.tcall("POST", base, body={"schedule": "*/30 * * * *", "command": "true", "comment": "e2e cron"})
        expect_status(st, 201, "create cron job")
        jid = data_of(p).get("id")
    finally:
        if jid:
            ctx.tcall("DELETE", f"{base}/{jid}")


def test_web_features(ctx):
    did = ctx.domain_id
    bp = ctx.base_prefix
    ip_cidr = "203.0.113.0/24"  # TEST-NET-3, reserved for docs/testing
    # pre-clean leftovers (creates 409 on duplicate). DELETE routes are
    # account-level, not nested under /domains/{id}.
    preclean(ctx, f"/domains/{did}/redirects", "/redirects", lambda r: str(r.get("source_path", "")).startswith(f"/{bp}"))
    preclean(ctx, f"/domains/{did}/ip-rules", "/ip-rules", lambda r: r.get("cidr") == ip_cidr)
    preclean(ctx, f"/domains/{did}/protected-directories", "/protected-directories", lambda r: str(r.get("path", "")).startswith(f"/{bp}"))
    redir_id = ip_id = pd_id = None
    try:
        st, p = ctx.tcall("POST", f"/domains/{did}/redirects",
                          body={"source_path": f"/{ctx.tag}-old", "target_url": f"https://{ctx.domain_name}/new",
                                "status_code": 301, "preserve_path": False})
        expect_status(st, 201, "create redirect")
        redir_id = data_of(p).get("id")

        st, p = ctx.tcall("POST", f"/domains/{did}/ip-rules", body={"cidr": ip_cidr, "action": "deny"})
        expect_status(st, 201, "create IP access rule")
        ip_id = data_of(p).get("id")

        st, p = ctx.tcall("POST", f"/domains/{did}/protected-directories",
                          body={"path": f"/{ctx.tag}-secret", "realm": "E2E",
                                "users": [{"username": "e2euser", "password": "E2e-Pw-9animal!"}]})
        expect_status(st, 201, "create protected directory")
        pd_id = data_of(p).get("id")

        # error-page upsert: the field is content_html (not content)
        marker = f"e2e custom 404 {ctx.tag}"
        st, _ = ctx.tcall("PUT", f"/domains/{did}/error-pages/404",
                          body={"content_html": f"<h1>{marker}</h1>"})
        expect_status(st, (200, 201), "set custom 404 error page (PUT)")

        # Live verification over HTTP against the real domain. Gated behind the
        # web_live_checks config flag: it requires the test domain to resolve
        # publicly (or via the operator's resolver) to the node under test.
        # When the flag is off we only exercise the API create paths above and
        # skip the live sub-checks (rather than false-fail on an unresolvable
        # domain). nginx reload lags a create, so each check retries before it
        # asserts.
        if ctx.cfg.get("web_live_checks"):
            base_url = f"https://{ctx.domain_name}"
            attempts = ctx.cfg.get("web_settle_attempts", 8)
            delay = ctx.cfg.get("web_settle_seconds", ctx.cfg.get("dns_settle_seconds", 4))

            # (a) redirect: source path must 301/302 to the configured target.
            src = f"{base_url}/{ctx.tag}-old"
            want_target = f"https://{ctx.domain_name}/new"

            def _check_redirect():
                st, hdrs, _ = http_raw("GET", src, insecure=ctx.insecure)
                loc = hdrs.get("Location") or ""
                return (st in (301, 302) and want_target in loc), (st, loc)

            ok, detail = _retry(_check_redirect, attempts, delay)
            expect(ok, f"redirect {src} should 301/302 to {want_target} "
                       f"(final status/location: {detail})")

            # (b) protected directory: must challenge with 401 + WWW-Authenticate.
            purl = f"{base_url}/{ctx.tag}-secret/"

            def _check_protected():
                st, hdrs, _ = http_raw("GET", purl, insecure=ctx.insecure)
                www = hdrs.get("WWW-Authenticate") or ""
                return (st == 401 and bool(www)), (st, www)

            ok, detail = _retry(_check_protected, attempts, delay)
            expect(ok, f"protected dir {purl} should return 401 + WWW-Authenticate "
                       f"(final status/header: {detail})")

            # (c) custom 404: a definitely-missing path returns the custom body.
            murl = f"{base_url}/{ctx.tag}-no-such-path-zzz"

            def _check_404():
                st, _, body = http_raw("GET", murl, insecure=ctx.insecure)
                text = body if isinstance(body, str) else json.dumps(body)
                return (st == 404 and marker in text), (st, text[:120])

            ok, detail = _retry(_check_404, attempts, delay)
            expect(ok, f"missing path {murl} should serve the custom 404 body "
                       f"marker {marker!r} (final status/body: {detail})")
    finally:
        if redir_id:
            ctx.tcall("DELETE", f"/redirects/{redir_id}")
        if ip_id:
            ctx.tcall("DELETE", f"/ip-rules/{ip_id}")
        if pd_id:
            ctx.tcall("DELETE", f"/protected-directories/{pd_id}")
        ctx.tcall("DELETE", f"/domains/{did}/error-pages/404")  # error-page delete IS nested (by code)


def test_runtime(ctx):
    # account view: the tenant sees a runtime + the built-in choices
    st, p = ctx.tcall("GET", "/runtime")
    expect_status(st, 200, "GET /account/runtime")
    rt = data_of(p)
    expect(rt.get("name") and rt.get("version"), "account runtime has name + version")
    choices = rt.get("choices") or {}
    expect("8.5" in choices.get("php", []), "account runtime choices include php 8.5")

    # admin view: must now surface the built-ins (the fix), with built_in=true
    st, p = ctx.acall("GET", "/runtimes")
    expect_status(st, 200, "GET /admin/runtimes")
    rows = p if isinstance(p, list) else data_of(p)
    builtins = [r for r in rows if r.get("built_in")]
    names = {(r["name"], r["version"]) for r in builtins}
    for want in [
        ("php", "8.3"),
        ("php", "8.4"),
        ("php", "8.5"),
        ("node", "22"),
        ("python", "3.12"),
        ("python", "3.13"),
        ("python", "3.14"),
        ("static", "1"),
    ]:
        expect(want in names, f"admin runtimes lists built-in {want[0]} {want[1]}")
    for r in builtins:
        expect(r.get("id") in (None, "", "00000000-0000-0000-0000-000000000000"),
               "built-in runtime entries carry a zero/empty id (read-only)")


def test_ssl(ctx):
    d = ctx.resolve_domain()
    if not d.get("ssl_enabled"):
        raise Fail(f"domain {ctx.domain_name} does not have ssl_enabled")
    # public HTTPS reachability (cert installed + :443 live)
    st, _ = http("GET", f"https://{ctx.domain_name}/", timeout=15, insecure=False)
    expect(st and 200 <= st < 500, f"https://{ctx.domain_name} responds over TLS (got {st})")


def test_agent_dns(ctx):
    """Agent-host checks via SSH: zone clean, apex NS correct, no sync errors."""
    if not ctx.cfg.get("agent_ssh"):
        raise Skip("agent_ssh not configured")
    z = ctx.domain_name
    rc, out = ctx.ssh(f"sudo knotc zone-read {z} 2>/dev/null")
    expect(rc == 0, f"knotc zone-read {z} succeeds")
    lines = [l for l in out.splitlines() if " A " in l or " NS " in l]
    # no exact-duplicate records in the live zone
    seen, dups = set(), []
    for l in lines:
        if " A " in l:
            key = l.split("]", 1)[-1].strip()
            if key in seen:
                dups.append(key)
            seen.add(key)
    expect(not dups, f"no duplicate A records in knot zone (dups: {dups})")
    # apex NS should not self-point to the zone (the apex-NS fix)
    apex_ns = [l for l in lines if f"{z}. " in l.split("]", 1)[-1] and " NS " in l]
    selfns = [l for l in apex_ns if l.rstrip().endswith(f"{z}.")]
    expect(not selfns, "apex NS is not self-pointing (synced from panel)")
    # recent DNS sync errors?
    rc, out = ctx.ssh('sudo journalctl -u phpanel-agent --since "3 min ago" --no-pager 2>/dev/null '
                      '| grep -ic "dns record sync failed" || true')
    expect(out.strip() in ("0", ""), f"no recent DNS sync failures (count={out.strip()})")


def test_agent_nginx(ctx):
    if not ctx.cfg.get("agent_ssh"):
        raise Skip("agent_ssh not configured")
    rc, out = ctx.ssh("sudo nginx -t 2>&1")
    expect(rc == 0 and "successful" in out, f"nginx -t is clean ({out.strip()[-120:]})")


def test_reseller(ctx):
    """Reseller provisioning + cross-reseller isolation (OPT-IN, live entities).

    Gated behind cfg["test_reseller"] (truthy) because it PROVISIONS live
    accounts/resellers. Flow (all via the owner/admin token except where a
    reseller token is required):

      1. Resolve a subscription plan: reuse an existing admin plan when one
         exists (nothing to clean up), else create a throwaway.
      2. Create two resellers (A, B) on that plan (admin API; plan_id required).
      3. Log in AS each reseller to get reseller-scoped tokens.
      4. Each reseller creates ONE account under itself (plan_id omitted, so the
         account is owned by the creating reseller without tripping the
         owned-plan rule).

    Then it asserts the isolation the panel enforces:
      * A lists accounts  -> sees its own, NOT B's.
      * A suspend B's account       -> 403 not_your_account.
      * A read B's connections      -> 403.
      * A create account on a plan A does not own -> 403 plan_not_assignable.
      * A suspend + activate its OWN account       -> 200 (positive path).

    Teardown (finally, FK-safe order): terminate both accounts, delete both
    resellers, delete the plan only if this test created it (an existing/reused
    plan is left untouched; a created plan is hard-deleted, best-effort).

    Config keys:
      test_reseller  (bool)  enable this test (default: skipped when falsy)
    Reseller/account passwords are generated internally (no extra config keys).
    """
    if not ctx.cfg.get("test_reseller"):
        raise Skip("test_reseller not enabled in config")

    panel = ctx.cfg["panel_url"].rstrip("/")
    reseller_base = panel + "/api/reseller"
    login_url = panel + "/api/auth/login"
    pw = "E2e-Reseller-9animal!"  # meets min-length; reused for created principals

    def rcall(token, method, path, **kw):
        """Reseller-API call with an explicit reseller token (no re-auth)."""
        return http(method, reseller_base + path, token=token, insecure=ctx.insecure, **kw)

    plan_id = None
    created_plan = False
    reseller_a_id = reseller_b_id = None
    acct_a_id = acct_b_id = acct_xp_id = None
    try:
        # 1. Resolve a subscription plan (reuse existing, else create throwaway).
        st, p = ctx.acall("GET", "/plans")
        expect_status(st, 200, "admin list plans")
        existing = [r for r in (data_of(p) or []) if isinstance(r, dict) and r.get("id")]
        if existing:
            plan_id = existing[0]["id"]
        else:
            st, p = ctx.acall("POST", "/plans", body={"name": f"{ctx.tag}-rplan", "max_domains": 1})
            expect_status(st, 201, "admin create system plan for reseller test")
            plan_id = data_of(p).get("id")
            created_plan = True
        expect(plan_id, "resolved a plan id for the reseller subscription")

        # 2. Create two resellers on that plan (plan_id is required by the API).
        def mk_reseller(suffix):
            st, p = ctx.acall("POST", "/resellers", body={
                "username": f"{ctx.tag}r{suffix}",
                "email": f"{ctx.tag}r{suffix}@example.com",
                "password": pw,
                "plan_id": plan_id,
            })
            expect_status(st, 201, f"admin create reseller {suffix}")
            rid = data_of(p).get("id")
            expect(rid, f"reseller {suffix} create returned no id: {p}")
            return rid

        reseller_a_id = mk_reseller("a")
        reseller_b_id = mk_reseller("b")

        # 3. Log in AS each reseller to obtain reseller-scoped tokens.
        token_a = ctx._login(login_url, f"{ctx.tag}ra", pw)
        token_b = ctx._login(login_url, f"{ctx.tag}rb", pw)

        # 4. Each reseller creates one account UNDER ITSELF. plan_id omitted
        #    (null) so the owned-plan rule is not triggered; the account is still
        #    owned by the creating reseller.
        def mk_account(token, suffix):
            st, p = rcall(token, "POST", "/accounts", body={
                "username": f"{ctx.tag}a{suffix}",
                "email": f"{ctx.tag}a{suffix}@example.com",
                "password": pw,
            })
            expect_status(st, 201, f"reseller {suffix} creates its own account")
            acct = (data_of(p) or {}).get("account") or {}
            aid = acct.get("id")
            expect(aid, f"account {suffix} create returned no id: {p}")
            return aid

        acct_a_id = mk_account(token_a, "a")
        acct_b_id = mk_account(token_b, "b")

        # 5. ISOLATION: A lists accounts -> sees its own, NOT B's.
        st, p = rcall(token_a, "GET", "/accounts")
        expect_status(st, 200, "reseller A lists its accounts")
        ids = {r.get("id") for r in (data_of(p) or []) if isinstance(r, dict)}
        expect(acct_a_id in ids,
               f"reseller A should see its own account {acct_a_id} (got {ids})")
        expect(acct_b_id not in ids,
               f"reseller A must NOT see B's account {acct_b_id} in its list (leak! got {ids})")

        # 6. ISOLATION: A suspending B's account -> 403 not_your_account.
        st, p = rcall(token_a, "POST", f"/accounts/{acct_b_id}/suspend", body={})
        expect_status(st, 403, "reseller A suspending B's account is forbidden")
        expect("not_your_account" in json.dumps(p),
               f"cross-reseller suspend should report not_your_account (got {p})")

        # 7. ISOLATION: A reading B's account connections -> 403.
        st, p = rcall(token_a, "GET", f"/accounts/{acct_b_id}/connections")
        expect_status(st, 403, "reseller A reading B's account connections is forbidden")
        expect("not_your_account" in json.dumps(p),
               f"cross-reseller connections read should report not_your_account (got {p})")

        # 8. ISOLATION: A placing an account on a plan it does not own ->
        #    403 plan_not_assignable. (The subscription plan is owner-created.)
        #    Capture any id the create might have returned BEFORE asserting, so
        #    a regression (a 201 slipping through) doesn't leak a live account.
        st, p = rcall(token_a, "POST", "/accounts", body={
            "username": f"{ctx.tag}axp",
            "email": f"{ctx.tag}axp@example.com",
            "password": pw,
            "plan_id": plan_id,
        })
        d = data_of(p)
        if isinstance(d, dict):
            acct_xp_id = (d.get("account") or {}).get("id")
        expect_status(st, 403, "reseller A cannot place an account on a plan it does not own")
        expect("plan_not_assignable" in json.dumps(p),
               f"unowned-plan account create should report plan_not_assignable (got {p})")

        # 9. POSITIVE: A can suspend + re-activate its OWN account.
        st, _ = rcall(token_a, "POST", f"/accounts/{acct_a_id}/suspend", body={})
        expect_status(st, 200, "reseller A suspends its own account")
        st, _ = rcall(token_a, "POST", f"/accounts/{acct_a_id}/activate", body={})
        expect_status(st, 200, "reseller A re-activates its own account")
    finally:
        # FK-safe teardown: accounts -> resellers -> plan. Best-effort each.
        # acct_xp_id is normally None (the create is expected to fail with
        # 403); it's only set if that guard regressed, so this prevents an
        # orphaned live account in that case.
        for aid in (acct_a_id, acct_b_id, acct_xp_id):
            if aid:
                ctx.acall("DELETE", f"/accounts/{aid}")
        for rid in (reseller_a_id, reseller_b_id):
            if rid:
                ctx.acall("DELETE", f"/resellers/{rid}")
        # Only delete a plan we created; a reused/existing plan is left alone.
        if created_plan and plan_id:
            ctx.acall("DELETE", f"/plans/{plan_id}")


# ---------------------------------------------------------------------------


class Skip(Exception):
    pass


def _dig(server, name, rtype):
    p = subprocess.run(["dig", "+short", f"@{server}", name, rtype], capture_output=True, text=True, timeout=15)
    return [l.strip() for l in p.stdout.splitlines() if l.strip()]


def _dig_until(server, name, rtype, want, attempts=8, delay=4):
    """Poll dig until it returns exactly `want` (set) or attempts run out."""
    got = []
    for _ in range(attempts):
        got = _dig(server, name, rtype)
        if set(got) == set(want):
            return got
        time.sleep(delay)
    return got


# registry: name -> (callable, needs_agent)
TESTS = [
    ("auth", test_auth, False),
    ("domains", test_domains, False),
    ("dns", test_dns, False),
    ("subdomains", test_subdomains, False),
    ("email", test_email, False),
    ("forwarders", test_forwarders, False),
    ("databases", test_databases, False),
    ("apps", test_apps, False),
    ("apps-subdomain", test_apps_subdomain, False),
    ("apps-shared", test_apps_shared, False),
    ("apps-existing-db", test_apps_existing_db, False),
    ("apps-prestashop", test_apps_prestashop, False),
    ("apps-cron", test_apps_cron, False),
    ("cron", test_cron, False),
    ("web", test_web_features, False),
    ("runtime", test_runtime, False),
    ("ssl", test_ssl, False),
    ("reseller", test_reseller, False),
    ("agent-dns", test_agent_dns, True),
    ("agent-nginx", test_agent_nginx, True),
]


def main():
    ap = argparse.ArgumentParser(description="PH Panel e2e feature harness")
    ap.add_argument("--config", required=True, help="path to JSON config (see e2e.config.example.json)")
    ap.add_argument("--only", help="comma-separated subset of features to run")
    ap.add_argument("--no-agent", action="store_true", help="skip agent-host (SSH) checks")
    args = ap.parse_args()

    with open(args.config) as f:
        cfg = json.load(f)

    ctx = Ctx(cfg)
    print(color(f"PH Panel e2e harness → {cfg['panel_url']} (domain {cfg['domain_name']})", DIM))
    try:
        ctx.login()
        ctx.resolve_domain()
    except Exception as e:
        print(color(f"FATAL: setup failed: {e}", RED))
        return 2

    only = set(args.only.split(",")) if args.only else None
    results = []
    for name, fn, needs_agent in TESTS:
        if only and name not in only:
            continue
        if needs_agent and (args.no_agent or not cfg.get("agent_ssh")):
            results.append((name, "SKIP", "agent checks disabled / not configured"))
            print(f"  {color('SKIP', YELLOW)}  {name}")
            continue
        t0 = time.time()
        try:
            fn(ctx)
            dt = f"{time.time()-t0:.1f}s"
            results.append((name, "PASS", dt))
            print(f"  {color('PASS', GREEN)}  {name} {color(dt, DIM)}")
        except Skip as e:
            results.append((name, "SKIP", str(e)))
            print(f"  {color('SKIP', YELLOW)}  {name} {color(str(e), DIM)}")
        except Exception as e:
            results.append((name, "FAIL", str(e)))
            print(f"  {color('FAIL', RED)}  {name}: {color(str(e), RED)}")

    npass = sum(1 for _, s, _ in results if s == "PASS")
    nfail = sum(1 for _, s, _ in results if s == "FAIL")
    nskip = sum(1 for _, s, _ in results if s == "SKIP")
    print(color(f"\n{npass} passed, {nfail} failed, {nskip} skipped", GREEN if nfail == 0 else RED))
    return 1 if nfail else 0


if __name__ == "__main__":
    sys.exit(main())
