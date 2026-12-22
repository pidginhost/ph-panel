# Alerting

The panel runs a small evaluator + notifier pair that derives
operator-visible alerts from data already in the panel database
(`node_events`, `node_health`, `pki_material`, `nodes`, `csm_findings`) and dispatches them to
configured webhook channels, generic JSON or Slack. There is no separate metrics pipeline,
push-gateway, or third-party agent — alerting is just queries over
existing tables on a 5-minute cadence.

## Rules

| Rule                | Severity | Fires when                                                                                          |
| ------------------- | -------- | --------------------------------------------------------------------------------------------------- |
| `cert_expiring`     | warn     | A row in `pki_material` (panel cert) or any active node's `agent_cert_not_after` is within 7 days.  |
| `service_down`      | error    | The latest `service_up` / `service_down` event for a (node, service) is `service_down` and ≥1h old. |
| `orphan_unresolved` | warn     | A `node_events` row with `event_type='orphan_detected'`, `resolved_at IS NULL`, ≥24h old.           |
| `cert_renewal_failed` | warn → error | The latest renewal-related event for a (node, bundle) is `cert_renewal_failed` ≥1h old; escalates to `error` after 3 consecutive failures. A subsequent `cert_renewed` for the same bundle resolves automatically. |
| `runtime_down`      | error    | The latest `runtime_degraded` / `runtime_recovered` event for a (node, tenant) is `runtime_degraded`: the agent stopped restarting a tenant runtime after 5 consecutive failures. Resolves when the agent reports `runtime_recovered` (running again, suspended, removed, or static). |
| `dns_zone_expiring` | error    | The latest `dns_zone_expiring` / `dns_zone_ok` event for a (node, zone) is `dns_zone_expiring`: a secondary zone is within an hour of its SOA expire because transfers from the primary fail. Resolves on `dns_zone_ok`. |
| `static_storage_capacity` | warn / error | [Static storage](#static-node-storage) reaches 70%, 80%, 90% or 95% of usable bytes or inodes, a check fails or readings are missing. |
| `static_profile_missing` | warn | An active static node sent a fresh heartbeat without the static profile capability. Check its installed agent and profile before placing accounts. |
| `node_offline`      | error    | A node that has sent heartbeats has sent none for 5 minutes. A node that never sent one is not evaluated: it runs without the control channel. |
| `csm_finding`       | warn / error | CSM reported a high (warn) or critical (error) finding in the last 26 hours. One alert per node and finding identity, scope `node:<uuid>:csm:<finding id>`; metadata carries the check, CSM severity, node hostname, attacker and resolved account. CSM warnings never alert. A finding CSM stops reporting resolves on the first tick past the window. |

The `csm_finding` window is 26 hours rather than 24 because CSM sends a
condition it still sees again only once its own alert is a day old, at its
next scan. A 24-hour window would resolve a live finding just before that
repeat and fire it again just after.

State events are ordered by occurrence time, then by the agent's outbox
sequence when timestamps tie. Retention uses the same ordering and keeps
the latest state until all older events for that key can expire.

Each rule produces a set of facts keyed by a stable `scope_key`. The
evaluator diffs that set against the `alerts` table on every tick:

- New scope → INSERT firing row.
- Same scope still firing → UPDATE `last_fired_at`.
- Scope no longer in the set → set `resolved_at = NOW()`.

`UNIQUE (rule, scope_key)` keeps at most one open alert per (rule,
scope) at a time. Re-firing after resolution promotes the existing row
back to firing (clears `resolved_at`) rather than inserting a new row,
so the historical timeline of an alert is preserved.

A fact still reported by its rule keeps its alert active or silenced even
if refreshing that alert fails. A failed resolution leaves both firing
alerts and silences unchanged.

## Operator UI

Two pages, owner-only, under the existing fleet nav:

- **`/fleet/alerts`** — lists alerts with filters on rule, severity,
  state (firing/resolved), and node. Auto-refreshes every 30 s. The
  per-row "Silence" action records a reason and stamps `resolved_at`
  immediately so the alert stops notifying. It stays silenced while the
  underlying condition holds. Once the evaluator no longer sees the
  condition the silence ends without a notification, and a later
  recurrence notifies on that evaluation pass without waiting for the
  repeat interval.
- **`/fleet/alerts/channels`** — CRUD for webhook channels, each with a
  payload format: generic JSON or Slack. Each row
  has "Send test alert" — synthesises a firing payload and dispatches
  it once so the operator can confirm the URL is reachable without
  scrolling through the deliveries log.

## Webhook payload

Generic channels receive the same JSON body. The shape is frozen for v1:

```json
{
  "alert_id": "<uuid>",
  "rule": "cert_expiring",
  "severity": "warn",
  "state": "firing",
  "node_id": "<uuid>",
  "scope_key": "node:<uuid>:cert:agent",
  "message": "agent cert on node-2 expires in 4d 12h",
  "first_fired_at": "2026-04-28T10:00:00Z",
  "last_fired_at":  "2026-04-28T10:05:00Z",
  "resolved_at":    null,
  "metadata": {
    "cert_kind":  "agent",
    "node_id":    "<uuid>",
    "node_name":  "node-2",
    "expires_at": "2026-05-02T22:00:00Z"
  },
  "panel_url": "https://panel.example.com/fleet/alerts/<uuid>"
}
```

`panel_url` only appears when `PHPANEL_PUBLIC_URL` is set. Webhook
consumers that integrate with chat or paging systems should fall back
to `alert_id` when it is absent.

### Slack format

A Slack incoming webhook rejects the body above. A channel set to the
Slack format posts a Slack message instead, through the same client,
signing, retries and address policy:

```json
{"text": "FIRING error runtime_down: tenant runtime down on node <uuid> for 12m: ...\nhttps://panel.example.com/fleet/alerts/<uuid>"}
```

The line is the state, severity, rule and message; the panel link
follows on a second line when `PHPANEL_PUBLIC_URL` is set. `&`, `<` and
`>` are escaped as Slack requires. A resolution is sent the same way with
`RESOLVED`. The format is the `format` field of the channel config:
empty for generic JSON, `slack` for Slack; any other value is refused
with `invalid_format`.
On a channel PATCH, omitting `format` preserves its stored value; sending
an empty string explicitly switches to generic JSON. An unreadable stored
config rejects the update without changing the channel.

### HMAC signing

When a channel has a non-empty secret, the panel signs every delivery
with HMAC-SHA256 over the request body and sets:

```
X-PHPanel-Signature: sha256=<hex>
```

Receivers that care about authenticity should reject deliveries where
the header is missing or the digest does not match. Empty secret →
no header.

### Delivery target

Alert channels are set by the operator, who is inside the trust
boundary, and receivers often live on the operator's own network: an
internal Alertmanager, ntfy, or chat server. Unlike a tenant's event
webhook (see [Security](security.md#outbound-webhooks)), a channel URL
may point at any address:

- The address-class rule is lifted entirely. Private (RFC 1918 and IPv6
  unique-local), CGNAT, loopback (a receiver on the panel host itself),
  link-local (including the cloud metadata address 169.254.169.254),
  unspecified, and multicast addresses are all reachable. Only a
  malformed address is refused.
- Redirects are not followed, and `HTTP_PROXY` / `HTTPS_PROXY` are
  ignored.
- Saving a URL fails with `invalid_url` only when it is not `http` or
  `https`, has no host, has an explicit port outside 1-65535, or has a
  host that is not a usable hostname or a canonical address. Malformed
  IPv6, numeric spellings such as `127.1`, invalid hostname characters,
  empty or oversized DNS labels, and leading or trailing label hyphens
  are refused. Names like `alertmanager`, `localhost`, and `ops.internal`
  are accepted, as are Unicode hostnames and private names with underscores.

There is no setting for this; it is the fixed policy for alert
channels, and `Send test alert` follows it too.

### Retries

Each delivery makes up to three attempts on a single tick:

- Transport errors: retry with 1 s, then 3 s backoff.
- 5xx response: retry as above.
- 3xx or 4xx response, or a refused address: terminal, no retry (a
  misconfigured target won't recover by being asked again).

Successful deliveries advance `last_notified_at`; partial failures
leave it untouched so the next evaluator tick retries. Every attempt
is recorded in `alert_deliveries` with the HTTP status and a fixed
reason: `non-2xx response: <status>`, `blocked address` (a malformed
address), `timeout`, `tls handshake failed`, `connection failed`, or
`invalid url`. The raw client error goes to the panel's debug log only.

## Re-notification cadence

Once delivered, a still-firing alert is delivered again every
`PHPANEL_ALERT_RENOTIFY_AFTER` (default 24 h). A recurrence after resolution
is eligible for delivery immediately. Resolution is delivered exactly once.
Neither starting nor ending a silence queues a resolution notification.
A delivery already in progress cannot undo that suppression.

## Configuration

| Variable                       | Default | Effect                                                                 |
| ------------------------------ | ------- | ---------------------------------------------------------------------- |
| `PHPANEL_ALERT_EVAL_INTERVAL`  | `5m`    | Cadence of the evaluator. `0s` disables alerting entirely.             |
| `PHPANEL_ALERT_RENOTIFY_AFTER` | `24h`   | Re-notify cadence for still-firing alerts.                             |
| `PHPANEL_PUBLIC_URL`           | empty   | Origin used to build `panel_url` in delivery payloads. Empty → omitted.|
| `PHPANEL_PAGES_URL`            | empty   | Published docs origin used to build `runbook_url` alert metadata.      |

Channel configurations are stored in the `alert_channels` table,
encrypted at rest with `ENCRYPTION_KEY` (AES-256-GCM via
`core/internal/crypto`). The plaintext secret never leaves the panel
process; the API redacts it to `secret_set: true` on read.

## Service Health Runbook

Agent nodes emit `service_up` and `service_down` events for the systemd
units implied by their enabled provisioners: nginx, Knot DNS, database
engines, Postfix/Dovecot/OpenDKIM/rspamd/Redis, and CSM. The first sample after
agent start records a baseline; later samples record only state changes, so the
fleet event feed becomes the service-health history without generating a row on
every tick.

When a `service_down` alert fires:

1. Open the fleet event feed filtered to the node and service to confirm the
   most recent transition and the reported `state`.
2. On the node, run `systemctl status <unit>` and `journalctl -u <unit> -n 200`
   to inspect the failing unit.
3. For nginx, Postfix, Dovecot, rspamd, Knot, MariaDB, or PostgreSQL, validate
   the service config with the native tool before restarting.
4. Restart or reload the unit only after the config validates. A later
   `service_up` event resolves the alert on the next evaluator tick.

## What is not in v1

These deliberately stayed out:

- **SMTP / email delivery.** The `Channel` interface is built for it;
  adding an `smtp` kind is a small follow-up. The reason it didn't
  ship is scope, not architecture — webhook covers chat, paging, and
  custom forwarders with one mechanism.
- **Per-rule recipient routing.** Channels filter by `min_severity`
  but not by rule. If the operator wants different targets per rule
  they pre-route in their own forwarder.
- **DSL / user-defined rules.** Eight hardcoded rules. New rules ship
  in code with tests.

## Operational tips

- A channel that is repeatedly failing surfaces as `status='failed'`
  rows in `alert_deliveries`. The list endpoint
  (`/api/admin/fleet/alerts/{id}/deliveries`) returns them per alert.
- The `Send test alert` button on the channel page is the production
  smoke check: it goes through the same `WebhookChannel.Deliver`
  code path used at runtime, with HMAC signing, retries, and the
  address check enabled. It reports the same fixed reasons.
- To temporarily mute a noisy alert without disabling the rule, click
  Silence with a reason. The row stays in the audit log; if the
  condition resolves and re-fires, you'll get a fresh alert.

## Static node storage

A static agent sends an optional `HostLoad.storage` snapshot with each
heartbeat. The agent groups system, homes, releases (when configured)
and uploads by filesystem, in that order. Each role appears once. A
sample contains used and available bytes and used and free inodes.
Available space excludes reserved blocks. Zero inode totals mean that the
filesystem does not expose an inode limit. An unavailable sample reports
a failed check. The panel receives no device names or directory paths.

The panel evaluates the higher of space and inode use per filesystem.
The Owner dashboard shows the most urgent active storage alert and links
to **Fleet → Alerts** with the Static storage filter applied. No external
channel is needed. The dashboard refreshes once per minute. The default
alert evaluation interval is five minutes.

| Usage | Owner action | New Static subscriptions |
| --- | --- | --- |
| 70% | Plan additional capacity | Check available space |
| 80% | Expand storage manually | Check available space |
| 90% | Critical pressure, intervene immediately | Check available space |
| 95% | Expand storage to resume orders | Paused on this node |

The billing API checks the latest heartbeat at checkout and again before
creating a new service account. It does not wait for alert evaluation.
New orders resume when all volumes are below 95% on both counters and
the usual plan, space and account checks pass. Existing sites and renewals
continue. Upgrades keep their own capacity checks. A silence suppresses
notifications without changing admission. No volumes are purchased or
resized and no customer files are removed by this policy.

A higher threshold can notify again before the usual repeat interval.
A channel set to **warn** receives all four levels. **Error** skips the
70% notice. A jump across several levels sends only the highest observed
level. A brief spike between evaluations can pass unnoticed. Below 70%
on both counters the alert clears at the next evaluation.

Older agents keep reporting root usage to the fleet dashboard. Static
nodes with no storage snapshot show a coverage warning. If heartbeats
continue for over five minutes without a valid replacement, the panel
keeps the previous readings and warns about the gap. A lost heartbeat
is covered by the separate offline rule. Unreadable storage and managed
paths sharing the system or home device raise an error. Check the
expected mount sources on the host as part of commissioning.
