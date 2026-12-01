# F3 sync-lag perf evidence

Files in this directory are operator-side artefacts produced by the
`TestSyncLag_PerfBudget` test in the parent package. Every run drops
a `sync-lag-<UTC-timestamp>.txt` here with the histogram dump in
Prometheus exposition format.

The `.gitignore` next to this README keeps the dumps out of the
repo. Operators promoting a run as the sign-off evidence should
rename the file to `sync-lag-<env>-<commit>.txt` (e.g.
`sync-lag-vm-176-124-106-54-4438aa7.txt`) and commit it under
`docs/superpowers/evidence/` next to the rest of the Phase 6
artefacts.

## Reading the dump

The Prometheus block matches the panel's production registry
metric `webmail_index_sync_lag_seconds`. The harness adds these
labels so multiple runs can co-exist in one Grafana scrape file:

- `scenario="sync-lag"`
- `mailboxes`, `writes_per_minute`, `logical_duration`, `wall_duration`, `seed`

A quick local sanity check:

```sh
awk '/_bucket\{.*le="0.5".*\}/ { print "<=500ms:", $NF }
     /_bucket\{.*le="5".*\}/    { print "<=5s   :", $NF }
     /_count\{/                  { print "total  :", $NF }' \
  sync-lag-<timestamp>.txt
```

P50 budget breaches show as the `<=500ms` count being below half
the total; P99 breaches show as the `<=5s` count being below 99%
of the total.

## Running the budget

Default (CI-friendly, 5s wall time):

```sh
cd apps/webmail
go test -race ./test/index-sync/... -run TestSyncLag_PerfBudget -v
```

Spec-canonical (5 minutes, operator-only):

```sh
WEBMAIL_PERF_DURATION=5m \
  go test -race ./test/index-sync/... -run TestSyncLag_PerfBudget -v -timeout 15m
```
