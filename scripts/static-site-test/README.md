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
without opening a ticket. After the last check the worker looks at the disk.
Of an account with the setting for earlier versions only the live version is
complete, it shares no file, at most `keep` earlier versions are stored and the
release volume is empty. Without the setting there are exactly two release
trees with their settings. No upload slots are pending either way.

## Earlier versions

The check above turns earlier versions on before the first publish when the
panel and the agent have the switch. Two more scenarios are about the switch.

```sh
# A new account: off, on, going back, an incomplete version, off again
PHCTL_TEST_SCENARIO=revisions PHCTL_TEST_STATIC_NODE=1 bash scripts/static-site-test/run.sh ../phctl ../phpanel-server-agent ../phclient

# An account from before the switch, whose node is upgraded
PHCTL_TEST_SCENARIO=upgrade PHCTL_TEST_OLD_AGENT=../agent-main PHCTL_TEST_STATIC_NODE=1 bash scripts/static-site-test/run.sh ../phctl ../phpanel-server-agent
```

The optional third path is a phclient checkout. Its own `PanelClient` then
calls the panel's service API from a Python in the container, which needs `uv`
on the machine that builds. phclient itself does not run: the fixture answers
its `revisions` route for `phctl static revisions`.

`PHCTL_TEST_OLD_AGENT` is an agent checkout from before the switch. `upgrade`
publishes on it and then starts the new agent on the same homes and the same
stored state. Add `PHCTL_TEST_MANAGED=1` for a site with its rollback on the
release volume, or leave `PHCTL_TEST_STATIC_NODE` out for a hosting account.
There `PHCTL_TEST_SITE_OFF=1` turns the site off before the upgrade. In the
default scenario the old agent stays, so nothing may be offered or stored.
`PHCTL_TEST_OLD_PANEL` does the same with a panel checkout from before the
switch, which needs its agent in `../phpanel-server-agent` as every checkout
does. The test files come from this checkout; the old ones are not changed.

`PHCTL_TEST_CONTAINER` names the container.

The runner builds phctl normally. It builds the account test in the panel
and the worker in the agent with the `phctl_integration` tag. Neither test
is part of a production build. Go modules and the Docker image may require
network access during the build.

The test runs in a temporary Debian container with external networking
disabled. It starts PostgreSQL, the panel HTTPS routes, the deployment
runner, the agent gRPC service, the file worker and nginx. The CLI uses a
site-scoped token and a private test CA. No live credentials are needed.

The panel sends the agent its own messages over gRPC without TLS, in place of
enrollment and the control channel. There is no heartbeat: the scripts write
what the node reports into the database. In dedicated mode the worker validates
the static profile. The test checks the unpublished page and a canonical redirect
that preserves the path and query. Both modes check a page, a 9 MiB asset,
SPA routing, an update, rollback and rejection of an invalid configuration.
DNS, ACME and billing are outside this test.

Look for `PASS: deploy, update, rollback and rejected version` and an exit
status of zero; the other scenarios end with a `PASS:` line of their own. The
assertions that call phctl and curl are in `check.sh`, `revisions.sh` and
`upgrade.sh`.
