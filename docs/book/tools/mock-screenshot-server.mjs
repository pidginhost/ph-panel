#!/usr/bin/env node
import http from "node:http";
import fs from "node:fs";
import path from "node:path";
import process from "node:process";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(__dirname, "../../..");

const args = new Map();
for (let i = 2; i < process.argv.length; i += 2) {
  args.set(process.argv[i], process.argv[i + 1]);
}

const app = args.get("--app") || "admin";
const port = Number(args.get("--port") || "4890");
const dist = path.resolve(repoRoot, args.get("--dist") || `core/${app}/dist`);

const now = new Date("2026-05-10T10:30:00Z").toISOString();

const users = {
  admin: {
    id: "11111111-1111-4111-8111-111111111111",
    email: "owner@example.com",
    username: "owner",
    role: "owner",
    display_name: "Owner Admin",
    status: "active",
    totp_enabled: true,
    created_at: now,
    updated_at: now,
  },
  account: {
    id: "22222222-2222-4222-8222-222222222222",
    email: "alice@example.com",
    username: "alice",
    role: "account",
    display_name: "Alice Tenant",
    status: "active",
    plan_id: "starter",
    totp_enabled: true,
    created_at: now,
    updated_at: now,
  },
};

function json(res, data) {
  const body = JSON.stringify({ data });
  res.writeHead(200, {
    "content-type": "application/json",
    "cache-control": "no-store",
    "content-length": Buffer.byteLength(body),
  });
  res.end(body);
}

function notFound(res) {
  res.writeHead(404, { "content-type": "application/json" });
  res.end(JSON.stringify({ error: "not_found" }));
}

function seedPage(target) {
  const user = users[app] || users.admin;
  const auth = {
    state: {
      user,
      accessToken: "demo-token",
      refreshToken: "demo-refresh",
      isAuthenticated: true,
      originalUser: null,
      originalAccessToken: null,
      originalRefreshToken: null,
      isImpersonating: false,
    },
    version: 0,
  };
  return `<!doctype html>
<meta charset="utf-8">
<script>
localStorage.setItem("phpanel-auth", ${JSON.stringify(JSON.stringify(auth))});
localStorage.setItem("phpanel-theme-mode", "light");
location.replace(${JSON.stringify(target || "/")});
</script>`;
}

function mockAPI(req, res, pathname) {
  if (pathname === "/api/info") {
    json(res, { version: "0.9.0-preview" });
    return true;
  }
  if (pathname === "/api/auth/me/preferences/phpanel") {
    json(res, { ui_mode: "\"advanced\"", theme: "\"light\"", language: "\"en\"" });
    return true;
  }
  if (pathname === "/api/admin/fleet/health") {
    json(res, [
      {
        node_id: "node-1",
        name: "web-01",
        hostname: "web-01.hosting.example",
        ip_address: "203.0.113.10",
        status: "active",
        agent_version: "0.9.0",
        bootstrapped: true,
        revoked: false,
        received_at: now,
        agent_sent_at: now,
        uptime_seconds: 86400 * 12 + 3600 * 4,
        tenant_count: 42,
        cpu_pct: 31.4,
        mem_pct: 58.2,
        disk_pct: 67.8,
        cpu_count: 8,
        mem_total_bytes: 32 * 1024 * 1024 * 1024,
        disk_total_bytes: 960 * 1024 * 1024 * 1024,
        is_fresh: true,
      },
      {
        node_id: "node-2",
        name: "mail-01",
        hostname: "mail-01.hosting.example",
        ip_address: "203.0.113.20",
        status: "active",
        agent_version: "0.9.0",
        bootstrapped: true,
        revoked: false,
        received_at: now,
        agent_sent_at: now,
        uptime_seconds: 86400 * 31 + 3600 * 2,
        tenant_count: 116,
        cpu_pct: 72.1,
        mem_pct: 64.8,
        disk_pct: 81.3,
        cpu_count: 16,
        mem_total_bytes: 64 * 1024 * 1024 * 1024,
        disk_total_bytes: 2 * 1024 * 1024 * 1024 * 1024,
        is_fresh: true,
      },
      {
        node_id: "node-3",
        name: "edge-02",
        hostname: "edge-02.hosting.example",
        ip_address: "203.0.113.30",
        status: "active",
        bootstrapped: true,
        revoked: false,
        received_at: "2026-05-10T10:00:00Z",
        uptime_seconds: 86400 * 4,
        tenant_count: 17,
        is_fresh: false,
      },
    ]);
    return true;
  }
  if (pathname === "/api/account/usage") {
    json(res, { quota_summary: { domains: { used: 2, limit: 10, unlimited: false } } });
    return true;
  }
  if (pathname === "/api/account/runtime") {
    json(res, { name: "php", version: "8.3" });
    return true;
  }
  if (pathname === "/api/account/domains") {
    json(res, [
      {
        id: "33333333-3333-4333-8333-333333333333",
        account_id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
        name: "example.com",
        type: "addon",
        document_root: "/home/alice/public_html",
        status: "active",
        mail_routing: "local",
        ssl_enabled: true,
        ssl_expires_at: "2026-08-01T00:00:00Z",
        ssl_issuer: "Let's Encrypt",
        ssl_mode: "acme",
        created_at: now,
      },
      {
        id: "44444444-4444-4444-8444-444444444444",
        account_id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
        name: "shop.example.com",
        type: "parked",
        document_root: "/home/alice/public_html",
        status: "active",
        mail_routing: "remote",
        ssl_enabled: true,
        ssl_expires_at: "2026-07-15T00:00:00Z",
        ssl_issuer: "Custom wildcard",
        ssl_mode: "custom",
        created_at: now,
      },
    ]);
    return true;
  }
  if (pathname === "/api/account/databases") {
    json(res, [
      {
        id: "55555555-5555-4555-8555-555555555555",
        account_id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
        name: "alice_wp",
        engine: "mariadb",
        username: "alice_wp",
        created_at: now,
        updated_at: now,
      },
      {
        id: "66666666-6666-4666-8666-666666666666",
        account_id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
        name: "alice_reports",
        engine: "postgresql",
        username: "alice_reports",
        created_at: now,
        updated_at: now,
      },
    ]);
    return true;
  }
  return false;
}

function serveStatic(req, res, pathname) {
  const requested = pathname === "/" ? "/index.html" : pathname;
  let target = path.join(dist, requested);
  if (!target.startsWith(dist)) {
    notFound(res);
    return;
  }
  if (!fs.existsSync(target) || fs.statSync(target).isDirectory()) {
    target = path.join(dist, "index.html");
  }
  const ext = path.extname(target);
  const type = {
    ".html": "text/html; charset=utf-8",
    ".js": "text/javascript; charset=utf-8",
    ".css": "text/css; charset=utf-8",
    ".svg": "image/svg+xml",
    ".png": "image/png",
    ".woff2": "font/woff2",
  }[ext] || "application/octet-stream";
  res.writeHead(200, { "content-type": type, "cache-control": "no-store" });
  fs.createReadStream(target).pipe(res);
}

const server = http.createServer((req, res) => {
  const url = new URL(req.url || "/", `http://${req.headers.host || "127.0.0.1"}`);
  if (url.pathname === "/__seed") {
    res.writeHead(200, { "content-type": "text/html; charset=utf-8", "cache-control": "no-store" });
    res.end(seedPage(url.searchParams.get("target") || "/"));
    return;
  }
  if (url.pathname.startsWith("/api/")) {
    if (!mockAPI(req, res, url.pathname)) notFound(res);
    return;
  }
  serveStatic(req, res, url.pathname);
});

server.listen(port, "127.0.0.1", () => {
  console.log(`mock screenshot server ${app} on http://127.0.0.1:${port}`);
});
