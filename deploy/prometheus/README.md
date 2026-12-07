# Prometheus rules

`phpanel.rules.yml` defines the production alert set for the
PH Panel control plane.

## Loading

```yaml
# /etc/prometheus/prometheus.yml
rule_files:
  - /etc/prometheus/phpanel.rules.yml

scrape_configs:
  - job_name: phpanel-panel
    static_configs:
      - targets: ["panel.internal:9080"]
  - job_name: phpanel-webmail
    static_configs:
      - targets: ["webmail.internal:9177"]
  - job_name: phpanel-agent
    static_configs:
      - targets: ["node-1.internal:9100", "node-2.internal:9100"]
        labels:
          fleet: prod
```

## Alerts at a glance

| Alert | Severity | When it fires |
|---|---|---|
| `PanelHTTP5xxRate` | critical | Panel API 5xx rate > 1% over 5m |
| `PanelDBPoolSaturated` | warning | DB pool > 80% open for 10m |
| `PanelDBPoolWaiting` | warning | Connection-acquisition waits > 100/min for 5m |
| `PanelAgentPushFailing` | critical | Agent push failure rate > 10/min for 5m |
| `AgentScrapeDown` | critical | `up{job=phpanel-agent} == 0` for 5m |
| `AgentHeartbeatStale` | warning | Last heartbeat older than 60s for 2m |
| `ACMERenewalsFailing` | warning | More than 3 ACME renewal failures fleet-wide in the last hour |

The `severity` label drives Alertmanager routing — critical
alerts page on first occurrence; warnings batch into the digest
channel.

## Runbooks

Each rule's `runbook_url` annotation points at a runbook page
under `docs/book/src/runbooks/` (one page per alert name). The
runbooks are short — symptom, likely cause, the three or four
commands to run, and what state the alert returning to means.
