# Grafana dashboards

Two committed dashboards:

| File | Purpose |
|---|---|
| `dashboards/phpanel-fleet.json` | Fleet overview: panel HTTP rate + p99 latency, agent push outcome, DB pool, agent heartbeat freshness, ACME renewal outcomes. |
| `dashboards/phpanel-tenant-usage.json` | Per-tenant view: disk / bandwidth / CPU% / concurrent procs / error rate. Tenant selector at the top. |

## Importing

```bash
# Grafana 10+
curl -X POST -H "Authorization: Bearer $GRAFANA_TOKEN" \
  -H "Content-Type: application/json" \
  -d @dashboards/phpanel-fleet.json \
  https://grafana.example.com/api/dashboards/db
```

Or commit them under your Grafana provisioning path
(`/etc/grafana/provisioning/dashboards/`) so they reload on every
Grafana restart.

## Required metrics

The dashboards assume the panel exposes its standard metric set
on `:9080/metrics`, webmail exposes composer-index metrics on
`:9177/metrics`, and the agent exposes its set on `:9100/metrics`
-- matching the Prometheus rules in `../prometheus/`. The
per-tenant dashboard additionally expects:

- `phpanel_tenant_disk_used_mb{tenant_id, username}`
- `phpanel_tenant_bandwidth_used_mb{tenant_id, username}`
- `phpanel_tenant_cpu_pct_5min{tenant_id, username}`
- `phpanel_tenant_concurrent_procs{tenant_id, username}`
- `phpanel_tenant_error_count_5min{tenant_id, username}`

These are exported by the panel from the same data the
`tenant_usage` event handler writes into `accounts.*`. If your
deployment hasn't yet wired the panel-side exporter for these,
the per-tenant dashboard will show "No data" and operators
should fall back to the admin SPA's Accounts page columns,
which are sourced directly from the DB.
