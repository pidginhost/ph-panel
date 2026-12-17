# Test a static deployment with phctl

Run from the panel root with Go 1.27, Docker and compatible checkouts
of phctl and phpanel-server-agent. Supply the two paths in that order.
The agent must include the Linux integration worker in `internal/sites`.

```sh
# Hosting account with static publishing enabled
bash scripts/static-site-test/run.sh ../phctl ../phpanel-server-agent

# Dedicated static node and a one-site plan
PHCTL_TEST_STATIC_NODE=1 bash scripts/static-site-test/run.sh ../phctl ../phpanel-server-agent
```

The runner builds phctl normally. It builds the account test in the panel
and the worker in the agent with the `phctl_integration` tag. Neither test
is part of a production build. Go modules and the Docker image may require
network access during the build.

The test runs in a temporary Debian container with external networking
disabled. It starts PostgreSQL, the panel HTTPS routes, the deployment
runner, the agent gRPC service, the file worker and nginx. The CLI uses a
site-scoped token and a private test CA. No live credentials are needed.

In dedicated mode the panel sends tenant protobuf messages through files
in place of enrollment and the control channel. The worker validates the
static profile. The test checks the unpublished page and a canonical redirect
that preserves the path and query. Both modes check a page, a 9 MiB asset,
SPA routing, an update, rollback and rejection of an invalid configuration.
DNS, ACME and billing are outside this test.

Look for `PASS: deploy, update, rollback and rejected version` and an exit
status of zero. The assertions that call phctl and curl are in `check.sh`.
