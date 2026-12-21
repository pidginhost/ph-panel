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

To exercise two customers at once, use the dedicated fixture with separate
accounts, scoped tokens, two simultaneous first publishes and two concurrent
incremental updates. Each site has a different 9 MiB asset. The checks compare
the origin responses with both builds and verify the retained releases.

```sh
PHCTL_TEST_CONCURRENT=1 PHCTL_TEST_MANAGED=1 PHCTL_TEST_STATIC_NODE=1 bash scripts/static-site-test/run.sh ../phctl ../phpanel-server-agent
```

For a 1 GiB random asset, run the following command with several GiB of
free Docker space. This uses a synthetic 4 GiB plan and a 1,100 MiB archive
limit. It tests transfer size and content integrity with spare disk space.
It does not simulate a nearly full 1 GiB filesystem quota.

```sh
PHCTL_TEST_LARGE=1 PHCTL_TEST_STATIC_NODE=1 bash scripts/static-site-test/run.sh ../phctl ../phpanel-server-agent
```

For the managed storage test, allow at least 6 GiB of Docker memory.
The runner creates isolated temporary filesystems for the 1 GiB home
and the 4 GiB managed volume. It publishes a 990 MiB asset, probes HTTP
during the update, rolls back, rejects a 1,030 MiB build and checks both
volumes. This exercises a hard filesystem boundary. Per-user ext4 quotas
and persistent mount recovery need a separate enrolled node test.

```sh
PHCTL_TEST_MANAGED=1 PHCTL_TEST_STATIC_NODE=1 PHCTL_TEST_LARGE=1 bash scripts/static-site-test/run.sh ../phctl ../phpanel-server-agent
```

The first publish and update use the default directory behavior. The test
compares nginx output with the original asset, checks the omitted
file and rollback, and verifies that the panel recorded less than 4 KiB
for the incremental upload. The recorded size excludes HTTP and inventory
traffic. Repeating the same build must preserve the live ID and rollback
without opening a ticket. After rollback and rejection the worker checks
that exactly two release trees and their settings remain, with no pending
upload slots.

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
