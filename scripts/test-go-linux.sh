#!/usr/bin/env bash
# Guards scripts/go-linux.sh, the wrapper agents and developers use to run Go
# work inside a Linux container.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$ROOT_DIR/scripts/go-linux.sh"

failures=0
fail() {
  printf 'FAIL: %s\n' "$1" >&2
  failures=$((failures + 1))
}

if [[ ! -x "$SCRIPT" ]]; then
  printf 'scripts/go-linux.sh is missing or not executable\n' >&2
  exit 1
fi

tmp="$(mktemp -d "${TMPDIR:-/tmp}/phpanel-go-linux-test.XXXXXX")"
tmp="$(cd "$tmp" && pwd -P)"
trap 'rm -rf "$tmp"' EXIT

# Dry runs exercise argument construction without starting a container. Disable
# host-cache discovery in the common helper so its output is deterministic on
# both developer hosts and the scripts-test image, which has no Go toolchain.
run_dry() {
  GO_LINUX_DRY_RUN=1 \
  GO_LINUX_HOST_MODCACHE= \
  XDG_CACHE_HOME="$tmp/cache-home" \
    "$SCRIPT" "$@"
}

has_arg() {
  local argv="$1"
  local arg="$2"
  local quoted
  printf -v quoted '%q' "$arg"
  [[ " $argv" == *" $quoted "* ]]
}

has_arg_pair() {
  local argv="$1"
  local first="$2"
  local second="$3"
  local first_quoted second_quoted
  printf -v first_quoted '%q' "$first"
  printf -v second_quoted '%q' "$second"
  [[ " $argv" == *" $first_quoted $second_quoted "* ]]
}

argv="$(run_dry go test ./core/... 2>/dev/null)" || fail 'dry run exited non-zero'

# Cache paths are derived and stable, and the writable module cache is separate
# from the host's module cache.
has_arg "$argv" "$tmp/cache-home/phpanel-linux/go-build:/gocache" ||
  fail 'build cache is not at $XDG_CACHE_HOME/phpanel-linux/go-build'
has_arg "$argv" "$tmp/cache-home/phpanel-linux/go-mod:/gomodcache" ||
  fail 'writable module cache is not at $XDG_CACHE_HOME/phpanel-linux/go-mod'
has_arg "$argv" "$tmp/cache-home/phpanel-linux/golangci-lint:/golangci-cache" ||
  fail 'lint cache is not at $XDG_CACHE_HOME/phpanel-linux/golangci-lint'

# The host module cache is only a read-only proxy seed. Letting a root process
# in the Linux VM write into a macOS cache risks ownership damage, while cache
# locks cannot safely coordinate host and guest Go processes across virtiofs.
host_modcache="$tmp/host module cache"
mkdir -p "$host_modcache/cache/download"
seeded="$(GO_LINUX_DRY_RUN=1 \
  GO_LINUX_HOST_MODCACHE="$host_modcache" \
  XDG_CACHE_HOME="$tmp/cache-home" \
  "$SCRIPT" go test ./... 2>/dev/null)" || fail 'seeded dry run exited non-zero'
has_arg "$seeded" "$host_modcache/cache/download:/host-goproxy:ro" ||
  fail 'host module download cache is not mounted read-only'
has_arg "$seeded" 'GOPROXY=file:///host-goproxy,https://proxy.golang.org,direct' ||
  fail 'host module download cache is not used as the first module proxy'
if has_arg "$seeded" "$host_modcache:/gomodcache"; then
  fail 'host module cache is exposed to container writes'
fi

# An explicit override changes the writable cache without changing the host
# cache's read-only role.
override="$(GO_LINUX_MODCACHE="$tmp/explicit-modcache" \
  GO_LINUX_HOST_MODCACHE="$host_modcache" \
  GO_LINUX_DRY_RUN=1 XDG_CACHE_HOME="$tmp/cache-home" \
  "$SCRIPT" go test ./... 2>/dev/null)" || fail 'override dry run exited non-zero'
has_arg "$override" "$tmp/explicit-modcache:/gomodcache" ||
  fail 'GO_LINUX_MODCACHE override is ignored'
has_arg "$override" "$host_modcache/cache/download:/host-goproxy:ro" ||
  fail 'host read-only seed disappeared under GO_LINUX_MODCACHE override'
if GO_LINUX_MODCACHE="$host_modcache" \
  GO_LINUX_HOST_MODCACHE="$host_modcache" GO_LINUX_DRY_RUN=1 \
  XDG_CACHE_HOME="$tmp/cache-home" \
  "$SCRIPT" go test ./... >/dev/null 2>&1; then
  fail 'host module cache can be selected as the writable module cache'
fi

# Cache mounts must neither overlap each other nor cover the repository or host
# root. Otherwise Go cache cleanup can delete another cache, generated files can
# enter the worktree, or the container can write through an overly broad mount.
if GO_LINUX_MODCACHE="$tmp/cache-home/phpanel-linux/go-build" \
  GO_LINUX_HOST_MODCACHE= GO_LINUX_DRY_RUN=1 \
  XDG_CACHE_HOME="$tmp/cache-home" \
  "$SCRIPT" go test ./... >/dev/null 2>&1; then
  fail 'writable module cache can overlap the build cache'
fi
if GO_LINUX_MODCACHE="$ROOT_DIR/.cache/go-mod" \
  GO_LINUX_HOST_MODCACHE= GO_LINUX_DRY_RUN=1 \
  XDG_CACHE_HOME="$tmp/cache-home" \
  "$SCRIPT" go test ./... >/dev/null 2>&1; then
  fail 'writable module cache can live inside the repository'
fi
if GO_LINUX_MODCACHE=/ GO_LINUX_HOST_MODCACHE= GO_LINUX_DRY_RUN=1 \
  XDG_CACHE_HOME="$tmp/cache-home" \
  "$SCRIPT" go test ./... >/dev/null 2>&1; then
  fail 'host root can be mounted as the writable module cache'
fi
host_modcache_alias="$tmp/host-modcache-alias"
ln -s "$host_modcache" "$host_modcache_alias"
if GO_LINUX_MODCACHE="$host_modcache_alias/new-cache" \
  GO_LINUX_HOST_MODCACHE="$host_modcache" GO_LINUX_DRY_RUN=1 \
  XDG_CACHE_HOME="$tmp/cache-home" \
  "$SCRIPT" go test ./... >/dev/null 2>&1; then
  fail 'symlink alias bypasses host module cache overlap protection'
fi

# Two runs must agree. This is the property that stops per-run cache growth.
second="$(run_dry go test ./core/... 2>/dev/null)" || fail 'second dry run exited non-zero'
if [[ "$argv" != "$second" ]]; then
  fail 'two invocations produced different arguments; cache path is not stable'
fi

# The caches must sit outside the repository so every worktree shares them.
if has_arg "$argv" "$ROOT_DIR/.cache:/gocache"; then
  fail 'cache is inside the repo; worktrees would not share it'
fi
if grep -nE 'mktemp.*(gocache|go-build|go-cache|cache)' "$SCRIPT" >/dev/null; then
  fail 'go-linux.sh uses mktemp for a cache directory'
fi
if grep -nE '(GOCACHE|GOMODCACHE)=/(private/)?tmp/' "$SCRIPT" >/dev/null; then
  fail 'go-linux.sh points a Go cache at /tmp'
fi

# The workspace is mounted at the working directory and the requested command
# survives argument quoting.
has_arg "$argv" "$ROOT_DIR:/src" || fail 'repository root is not mounted at /src'
has_arg_pair "$argv" '-w' '/src' || fail 'working directory is not /src'
has_arg "$argv" 'go' || fail 'caller executable was not forwarded'
has_arg "$argv" 'test' || fail 'caller subcommand was not forwarded'
has_arg "$argv" './core/...' || fail 'caller argument was not forwarded'

# The image is pinned to the exact Go version declared by go.work. Dropping the
# patch component would silently move builds when the floating image tag moves.
go_version="$(awk '$1 == "go" {print $2; exit}' "$ROOT_DIR/go.work")"
has_arg "$argv" "golang:$go_version" ||
  fail "image is not pinned to golang:$go_version from go.work"

# Refusing an empty command beats running an image with no arguments.
if run_dry >/dev/null 2>&1; then
  fail 'go-linux.sh accepted an empty command'
fi

# Parse both forms of the go.work use directive, preserve quoted spaces, remove
# inline comments, and map nested parent paths to the location that /src sees.
fixture_root="$tmp/workspaces/tree/panel"
fixture_single="$tmp/workspaces/tree/single agent"
fixture_nested="$tmp/workspaces/nested/team agent"
mkdir -p "$fixture_root/scripts" "$fixture_root/core" \
  "$fixture_single" "$fixture_nested"
cp "$SCRIPT" "$fixture_root/scripts/go-linux.sh"
printf '%s\n' \
  'go 1.27.0' \
  'use "../single agent" // single-line directive' \
  'use (' \
  '    "../../nested/team agent" // nested external path' \
  '    ./core // already covered by the root mount' \
  ')' >"$fixture_root/go.work"
fixture_argv="$(GO_LINUX_DRY_RUN=1 GO_LINUX_HOST_MODCACHE= \
  XDG_CACHE_HOME="$tmp/cache-home" \
  "$fixture_root/scripts/go-linux.sh" go test ./... 2>/dev/null)" ||
  fail 'fixture dry run exited non-zero'
has_arg "$fixture_argv" "$fixture_single:/single agent" ||
  fail 'single-line use path with spaces was not mounted'
has_arg "$fixture_argv" "$fixture_nested:/nested/team agent" ||
  fail 'nested parent use path was mounted at the wrong container path'
if has_arg "$fixture_argv" "$fixture_root/core:/src/core"; then
  fail 'in-repository use path was mounted a second time'
fi

# Dry-run CI does not clone external workspaces, so it must still print the
# mount it would use. Real execution must fail before starting the runtime.
missing_root="$tmp/missing/tree/panel"
mkdir -p "$missing_root/scripts"
cp "$SCRIPT" "$missing_root/scripts/go-linux.sh"
printf '%s\n' 'go 1.27.0' 'use ../absent' >"$missing_root/go.work"
missing_argv="$(GO_LINUX_DRY_RUN=1 GO_LINUX_HOST_MODCACHE= \
  XDG_CACHE_HOME="$tmp/cache-home" \
  "$missing_root/scripts/go-linux.sh" go test ./... 2>/dev/null)" ||
  fail 'dry run requires external workspaces to exist'
has_arg "$missing_argv" "$tmp/missing/tree/absent:/absent" ||
  fail 'dry run omitted a missing external workspace mount'
if GO_LINUX_RUNTIME=true GO_LINUX_HOST_MODCACHE= \
  XDG_CACHE_HOME="$tmp/cache-home" \
  "$missing_root/scripts/go-linux.sh" go test ./... >/dev/null 2>&1; then
  fail 'real run silently skipped a missing external workspace'
fi

# Mount destinations that overlap the wrapper's own mounts must fail even on a
# dry run.
conflict_root="$tmp/conflict/one/two/panel"
conflict_source="$tmp/conflict/one/gocache"
mkdir -p "$conflict_root/scripts" "$conflict_source"
cp "$SCRIPT" "$conflict_root/scripts/go-linux.sh"
printf '%s\n' 'go 1.27.0' 'use ../../gocache' >"$conflict_root/go.work"
if GO_LINUX_DRY_RUN=1 GO_LINUX_HOST_MODCACHE= \
  XDG_CACHE_HOME="$tmp/cache-home" \
  "$conflict_root/scripts/go-linux.sh" go test ./... >/dev/null 2>&1; then
  fail 'workspace mount was allowed to overlap the build cache mount'
fi

# The fallback remains functional when no Go executable is on PATH, matching
# the scripts-test image used by CI.
no_go_bin="$tmp/no-go-bin"
mkdir -p "$no_go_bin"
for tool in bash dirname awk; do
  ln -s "$(command -v "$tool")" "$no_go_bin/$tool"
done
if ! (unset GO_LINUX_HOST_MODCACHE
  PATH="$no_go_bin" GO_LINUX_DRY_RUN=1 XDG_CACHE_HOME="$tmp/cache-home" \
    "$SCRIPT" go test ./... >/dev/null); then
  fail 'dry run requires Go on PATH'
fi

if ((failures > 0)); then
  exit 1
fi

printf 'go-linux tests passed\n'
