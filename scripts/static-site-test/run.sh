#!/usr/bin/env bash
# Build the CLI as shipped and both test binaries from their own repositories.
set -euo pipefail
if [[ $# != 2 ]]; then
    echo "Usage: $0 PHCTL_CHECKOUT AGENT_CHECKOUT" >&2
    exit 2
fi
mode="${PHCTL_TEST_STATIC_NODE:-0}"
case "$mode" in
    0|1) ;;
    *) echo "PHCTL_TEST_STATIC_NODE must be 0 or 1" >&2; exit 2 ;;
esac
cli="$(cd "$1" && pwd)"
node="$(cd "$2" && pwd)"
here="$(cd "$(dirname "$0")" && pwd)"
panel="$(cd "$here/../.." && pwd)"
if [[ ! -f "$node/internal/sites/phctl_worker_linux_test.go" ]]; then
    echo "Use a phpanel-server-agent checkout containing the phctl integration worker." >&2
    exit 1
fi
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
arch="$(docker info --format '{{.Architecture}}')"
case "$arch" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo "Unsupported Docker architecture $arch" >&2; exit 1 ;;
esac
export CGO_ENABLED=0 GOOS=linux GOARCH="$arch" GOWORK=off
(cd "$cli" && go build -o "$work/phctl" .)
(cd "$node" && go test -c -tags phctl_integration -o "$work/worker.test" ./internal/sites)
# Use the supplied agent checkout, even when it has a nonstandard folder name.
(cd "$work" && unset GOWORK && go work init "$node" "$panel"/{core,pkg/agentclient,pkg/appsdk,pkg/metrics,pkg/updater,apps/db-manager,apps/file-manager,apps/dns-manager,apps/webmail,deploy/combined})
(cd "$panel/core" && GOWORK="$work/go.work" go test -c -tags phctl_integration -o "$work/panel.test" ./internal/api/account)
cp "$here/check.sh" "$work"
docker build -t phctl-static-test:local - < "$here/Dockerfile"
volumes=(--network none)
if [[ "${PHCTL_TEST_MANAGED:-0}" == 1 ]]; then
    [[ "$mode" == 1 ]] || exit 2
    volumes+=(--tmpfs /test-homes:mode=0755,size=1g --tmpfs /test-store:mode=0755,size=4g)
fi
docker run --rm "${volumes[@]}" -e PHCTL_TEST_CONCURRENT="${PHCTL_TEST_CONCURRENT:-0}" -e PHCTL_TEST_MANAGED="${PHCTL_TEST_MANAGED:-0}" -e PHCTL_TEST_LARGE="${PHCTL_TEST_LARGE:-0}" -e PHCTL_TEST_STATIC_NODE="$mode" -v "$work:/fixture:ro" -v "$panel/core/migrations:/sql:ro" \
  phctl-static-test:local bash -eo pipefail -c '
    install -m 755 /fixture/worker.test /usr/local/bin/worker.test
    pg_ctlcluster 15 main start
    runuser -u postgres -- createuser root
    runuser -u postgres -- createdb -O root static_test
    for migration in /sql/*.up.sql; do echo "BEGIN;"; cat "$migration"; echo; echo "COMMIT;"; done | psql -X -q -v ON_ERROR_STOP=1 static_test
    cd /tmp
    /fixture/panel.test -test.list "^TestCLIPublish$" | grep -Fxq TestCLIPublish
    /usr/local/bin/worker.test -test.list "^TestCLIWorker$" | grep -Fxq TestCLIWorker
    /fixture/panel.test -test.run "^TestCLIPublish$" -test.v -test.timeout 10m
    test -f /tmp/done
  '
