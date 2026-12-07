#!/usr/bin/env bash

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

require_cmd() {
  local cmd="$1"
  local message="$2"

  if ! command -v "$cmd" >/dev/null 2>&1; then
    printf "%s\n" "$message" >&2
    exit 1
  fi
}

printf "Bootstrapping PH Panel repository\n"

require_cmd go "Missing required tool: go"
require_cmd node "Missing required tool: node"
require_cmd pnpm "Missing required tool: pnpm"

if ! command -v docker >/dev/null 2>&1; then
  printf "Warning: docker is missing. Local Postgres/Redis services will need another source.\n"
fi

if ! command -v wails3 >/dev/null 2>&1; then
  printf "Warning: wails3 is missing. Desktop commands will not work until it is installed.\n"
fi

printf "\nInstalling pnpm workspace dependencies...\n"
(cd "$ROOT_DIR" && pnpm install)

printf "\nDownloading Go module dependencies...\n"
for dir in core pkg/agentclient pkg/metrics pkg/updater apps/db-manager apps/dns-manager apps/file-manager apps/webmail; do
  printf "  - %s\n" "$dir"
  (cd "$ROOT_DIR/$dir" && go mod download)
done

printf "\nBootstrap complete.\n"
printf "Next steps:\n"
printf "  1. docker compose -f docker-compose.dev.yml up -d\n"
printf "  2. cp core/.env.example core/.env  # if you want a local env file\n"
printf "  3. make dev-core\n"
