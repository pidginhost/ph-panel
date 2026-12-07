#!/usr/bin/env bash

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
STATUS=0

check_cmd() {
  local cmd="$1"
  local label="$2"
  local optional="${3:-false}"

  if command -v "$cmd" >/dev/null 2>&1; then
    printf "[ok] %s: %s\n" "$label" "$(command -v "$cmd")"
  else
    if [[ "$optional" == "true" ]]; then
      printf "[warn] %s: missing\n" "$label"
    else
      printf "[err] %s: missing\n" "$label"
      STATUS=1
    fi
  fi
}

print_version() {
  local cmd="$1"
  local label="$2"
  shift 2

  if command -v "$cmd" >/dev/null 2>&1; then
    printf "      %s: %s\n" "$label" "$("$@" 2>/dev/null | head -n 1)"
  fi
}

printf "PH Panel repo doctor\n"
printf "Repository: %s\n\n" "$ROOT_DIR"

check_cmd go "Go"
check_cmd node "Node.js"
check_cmd pnpm "pnpm"
check_cmd docker "Docker"
check_cmd wails3 "Wails CLI" true
check_cmd golangci-lint "golangci-lint" true

print_version go "version" go version
print_version node "version" node --version
print_version pnpm "version" pnpm --version
print_version docker "version" docker --version
print_version wails3 "version" wails3 version
print_version golangci-lint "version" golangci-lint version

printf "\nModule check\n"
for dir in core pkg/agentclient pkg/metrics pkg/updater apps/db-manager apps/dns-manager apps/file-manager apps/webmail; do
  if [[ -f "$ROOT_DIR/$dir/go.mod" ]]; then
    printf "[ok] go.mod present: %s\n" "$dir"
  else
    printf "[err] missing go.mod: %s\n" "$dir"
    STATUS=1
  fi
done

if [[ -f "$ROOT_DIR/core/.env.example" ]]; then
  printf "[ok] core env template present\n"
fi

if [[ -f "$ROOT_DIR/docker-compose.dev.yml" ]]; then
  printf "[ok] local infra compose file present\n"
fi

printf "\n"
if [[ "$STATUS" -eq 0 ]]; then
  printf "Doctor check passed.\n"
else
  printf "Doctor check found missing required tooling.\n"
fi

exit "$STATUS"
