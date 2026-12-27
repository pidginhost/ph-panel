#!/usr/bin/env bash
# Build the CLI as shipped and both test binaries from their own repositories.
set -euo pipefail
if [[ $# != 2 && $# != 3 ]]; then
    echo "Usage: $0 PHCTL_CHECKOUT AGENT_CHECKOUT [PHCLIENT_CHECKOUT]" >&2
    exit 2
fi
mode="${PHCTL_TEST_STATIC_NODE:-0}"
case "$mode" in
    0|1) ;;
    *) echo "PHCTL_TEST_STATIC_NODE must be 0 or 1" >&2; exit 2 ;;
esac
scenario="${PHCTL_TEST_SCENARIO:-check}"
case "$scenario" in
    check|revisions) ;;
    upgrade) [[ -n "${PHCTL_TEST_OLD_AGENT:-}" ]] || { echo "Scenario upgrade needs PHCTL_TEST_OLD_AGENT" >&2; exit 2; } ;;
    *) echo "PHCTL_TEST_SCENARIO must be check, revisions or upgrade" >&2; exit 2 ;;
esac
cli="$(cd "$1" && pwd)"
node="$(cd "$2" && pwd)"
here="$(cd "$(dirname "$0")" && pwd)"
source="$(cd "$here/../.." && pwd)"
panel="$source"
if [[ -n "${PHCTL_TEST_OLD_PANEL:-}" ]]; then panel="$(cd "$PHCTL_TEST_OLD_PANEL" && pwd)"; fi
if ! grep -qs TEST_ACCOUNTS "$node/internal/sites/phctl_worker_linux_test.go"; then
    echo "Use a phpanel-server-agent checkout containing the phctl integration worker for TEST_ACCOUNTS." >&2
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
# overlay FROM TO FILE... builds the checkout TO with these files of FROM. The
# checkout itself is not changed.
overlay() {
    local from="$1" to="$2" sep='' f
    shift 2
    printf '{"Replace":{'
    for f in "$@"; do
        printf '%s"%s":"%s"' "$sep" "$to/$f" "$from/$f"
        sep=,
    done
    printf '}}'
}
# A node offers the switch when its heartbeat has this capability.
reports() { if grep -q '"static_revisions_v1"' "$1/cmd/agent/main.go"; then echo 1; else echo 0; fi; }
(cd "$cli" && go build -o "$work/phctl" .)
(cd "$node" && go test -c -tags phctl_integration -o "$work/worker.test" ./internal/sites)
first=worker.test
revisions="$(reports "$node")"
if [[ -n "${PHCTL_TEST_OLD_AGENT:-}" ]]; then
    old="$(cd "$PHCTL_TEST_OLD_AGENT" && pwd)"
    overlay "$node" "$old" internal/sites/phctl_worker_linux_test.go >"$work/agent.json"
    (cd "$old" && go test -c -overlay "$work/agent.json" -tags phctl_integration -o "$work/worker-old.test" ./internal/sites)
    first=worker-old.test
    revisions="$(reports "$old")"
fi
switch="$revisions"
if [[ ! -f "$panel/core/internal/staticsite/revisions.go" ]]; then switch=0; fi
account=core/internal/api/account
overlay "$source" "$panel" "$account"/phctl_{publish,hosting,dedicated}_linux_test.go >"$work/panel.json"
# Use the supplied agent checkout, even when it has a nonstandard folder name.
(cd "$work" && unset GOWORK && go work init "$node" "$panel"/{core,pkg/agentclient,pkg/appsdk,pkg/metrics,pkg/updater,apps/db-manager,apps/file-manager,apps/dns-manager,apps/webmail,deploy/combined})
(cd "$panel/core" && GOWORK="$work/go.work" go test -c -overlay "$work/panel.json" -tags phctl_integration -o "$work/panel.test" ./internal/api/account)
cp "$here"/{lib,check,revisions,upgrade}.sh "$work"
if [[ $# == 3 ]]; then
    # The client area's own client of the service API, with the versions of its
    # lock file and a Python for the container.
    client="$(cd "$3" && pwd)"
    env -u GOOS -u GOARCH uv python install --quiet --no-bin --install-dir "$work/uv" "cpython-3.14-linux-${arch/amd64/x86_64}-gnu"
    mv "$work"/uv/cpython-3.14.*-linux-* "$work/python"
    (cd "$client" && uv export --quiet --frozen --no-hashes --no-emit-project --no-dev) |
        grep -E '^(django|asgiref|sqlparse|requests|urllib3|certifi|idna|charset-normalizer)==' >"$work/client.txt"
    uv pip install --quiet --no-deps --target "$work/python/client" --python-version 3.14 --python-platform "${arch/arm64/aarch64}-manylinux_2_28" -r "$work/client.txt"
    mkdir "$work/python/client/op_phpanel"
    cp "$client"/application/op_phpanel/{__init__,client}.py "$work/python/client/op_phpanel"
    cp "$here/client_check.py" "$work"
fi
docker build -t phctl-static-test:local - < "$here/Dockerfile"
volumes=(--network none)
if [[ "${PHCTL_TEST_MANAGED:-0}" == 1 ]]; then
    [[ "$mode" == 1 ]] || exit 2
    volumes+=(--tmpfs /home:mode=0755,size=1g --tmpfs /test-store:mode=0755,size=4g)
fi
docker run --rm --name "${PHCTL_TEST_CONTAINER:-phctl-static-test-$$}" "${volumes[@]}" -e PHCTL_TEST_CONCURRENT="${PHCTL_TEST_CONCURRENT:-0}" -e PHCTL_TEST_MANAGED="${PHCTL_TEST_MANAGED:-0}" -e PHCTL_TEST_LARGE="${PHCTL_TEST_LARGE:-0}" -e PHCTL_TEST_STATIC_NODE="$mode" \
  -e PHCTL_TEST_SCRIPT="$scenario.sh" -e PHCTL_TEST_NODE_REVISIONS="$revisions" -e PHCTL_TEST_SWITCH="$switch" -e PHCTL_TEST_FIRST_NODE="/usr/local/bin/$first" -e PHCTL_TEST_SITE_OFF="${PHCTL_TEST_SITE_OFF:-0}" \
  -v "$work:/fixture:ro" -v "$panel/core/migrations:/sql:ro" \
  phctl-static-test:local bash -eo pipefail -c '
    install -m 755 /fixture/worker*.test /usr/local/bin/
    pg_ctlcluster 15 main start
    runuser -u postgres -- createuser root
    runuser -u postgres -- createdb -O root static_test
    for migration in /sql/*.up.sql; do echo "BEGIN;"; cat "$migration"; echo; echo "COMMIT;"; done | psql -X -q -v ON_ERROR_STOP=1 static_test 2>&1 | { grep -v NOTICE || true; }
    cd /tmp
    /fixture/panel.test -test.list "^TestCLIPublish$" | grep -Fxq TestCLIPublish
    /usr/local/bin/worker.test -test.list "^TestCLIWorker$" | grep -Fxq TestCLIWorker
    /fixture/panel.test -test.run "^TestCLIPublish$" -test.v -test.timeout 14m
    test -f /tmp/done
  '
