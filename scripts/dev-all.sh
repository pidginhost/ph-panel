#!/usr/bin/env bash
# Start all PH Panel services for local development.
#
# Port map:
#   core          — account :7979   admin :7980   admin-fe :5173   account-fe :5178
#   file-manager  — backend :8081   frontend :5174
#   db-manager    — backend :8082   frontend :5175
#   dns-manager   — backend :8083   frontend :5176
#   webmail       — backend :8084   frontend :5177
#
# Prerequisites:
#   - docker compose up (postgres + redis for core)
#   - pnpm install
#   - go mod download in each app
#
# Go live-reload: install air (`go install github.com/air-verse/air@latest`)
# and backends will auto-restart on .go file changes. Without air, backends
# run via `go run` (manual restart on changes).

set -euo pipefail

# Local dev runs the core panel without a real JWT_SECRET; opt into dev mode
# so it boots with the built-in dev secret instead of failing closed.
export PHPANEL_DEV_MODE=1
# App launch tokens point the apps back to the account panel origin.
export PHPANEL_ACCOUNT_PUBLIC_URL="${PHPANEL_ACCOUNT_PUBLIC_URL:-http://localhost:7979}"

ROOT="$(cd "$(dirname "$0")/.." && pwd)"

# -- colors ---------------------------------------------------------------
RED='\033[0;31m'    GREEN='\033[0;32m'  YELLOW='\033[0;33m'
BLUE='\033[0;34m'   MAGENTA='\033[0;35m' CYAN='\033[0;36m'
BOLD='\033[1m'      DIM='\033[2m'        NC='\033[0m'

# -- cleanup ---------------------------------------------------------------
PIDS=()

cleanup() {
    printf "\n${BOLD}Stopping all services...${NC}\n"
    for pid in "${PIDS[@]}"; do
        kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null || true
    done
    printf "${BOLD}Done.${NC}\n"
}

trap cleanup EXIT INT TERM

# -- helpers ---------------------------------------------------------------
prefix() {
    local color="$1" label="$2"
    sed -u "s/^/$(printf "${color}[%-14s]${NC} " "$label")/"
}

has_cmd() { command -v "$1" &>/dev/null; }

USE_AIR=false
if has_cmd air; then
    USE_AIR=true
fi

run_backend() {
    local name="$1" dir="$2" color="$3" entry="$4"
    if $USE_AIR; then
        (cd "$ROOT/$dir" && air \
            --build.cmd "go build -o ./tmp/main $entry" \
            --build.bin "./tmp/main" \
            --build.include_ext "go" \
            --build.exclude_dir "frontend,tmp,build,bin" \
            --misc.clean_on_exit true \
            2>&1) | prefix "$color" "$name-be" &
    else
        (cd "$ROOT/$dir" && go run $entry 2>&1) | prefix "$color" "$name-be" &
    fi
    PIDS+=($!)
}

run_frontend() {
    local name="$1" dir="$2" color="$3"
    (cd "$ROOT/$dir/frontend" && pnpm dev 2>&1) | prefix "$color" "$name-fe" &
    PIDS+=($!)
}

# -- preflight -------------------------------------------------------------
printf "${DIM}Installing dependencies...${NC}\n"
(cd "$ROOT" && pnpm install)

printf "${DIM}Downloading Go modules...${NC}\n"
for mod in core pkg/agentclient pkg/metrics apps/db-manager apps/dns-manager apps/file-manager apps/webmail; do
    (cd "$ROOT/$mod" && go mod download) &
done
wait

if ! docker ps --format '{{.Names}}' | grep -q phpanel-postgres; then
    printf "${YELLOW}Starting docker-compose services (postgres, redis)...${NC}\n"
    docker compose -f "$ROOT/docker-compose.dev.yml" up -d --wait
fi

# -- banner ----------------------------------------------------------------
printf "${BOLD}Starting all PH Panel services${NC}\n"
if $USE_AIR; then
    printf "${GREEN}air detected — Go backends will live-reload on changes${NC}\n"
else
    printf "${DIM}tip: install air for Go live-reload: go install github.com/air-verse/air@latest${NC}\n"
fi
printf "\n"
printf "  ${CYAN}%-14s${NC}  account :%s   admin :%s   admin-fe :%s   account-fe :%s\n" "core" "7979" "7980" "5173" "5178"
printf "  ${GREEN}%-14s${NC}  backend :%s   frontend :%s\n" "file-manager"  "8081" "5174"
printf "  ${YELLOW}%-14s${NC}  backend :%s   frontend :%s\n" "db-manager"    "8082" "5175"
printf "  ${MAGENTA}%-14s${NC}  backend :%s   frontend :%s\n" "dns-manager"   "8083" "5176"
printf "  ${BLUE}%-14s${NC}  backend :%s   frontend :%s\n" "webmail"        "8084" "5177"
printf "\n"

# -- start services --------------------------------------------------------

# Core (backend serves both admin :7980 and account :7979)
run_backend  "core"         "core"                "$CYAN"    "./cmd/phpanel"
# Core frontends are standalone Vite projects (not under /frontend subdir)
(cd "$ROOT/core/admin" && pnpm dev 2>&1) | prefix "$CYAN" "core-admin-fe" &
PIDS+=($!)
(cd "$ROOT/core/account" && pnpm dev 2>&1) | prefix "$CYAN" "core-acct-fe" &
PIDS+=($!)

# File Manager
run_backend  "file-mgr"     "apps/file-manager"   "$GREEN"   "./cmd/server"
run_frontend "file-mgr"     "apps/file-manager"   "$GREEN"

# DB Manager
run_backend  "db-mgr"       "apps/db-manager"     "$YELLOW"  "./cmd/server"
run_frontend "db-mgr"       "apps/db-manager"     "$YELLOW"

# DNS Manager
run_backend  "dns-mgr"      "apps/dns-manager"    "$MAGENTA" "./cmd/server"
run_frontend "dns-mgr"      "apps/dns-manager"    "$MAGENTA"

# Webmail
run_backend  "webmail"       "apps/webmail"        "$BLUE"    "./cmd/server"
run_frontend "webmail"       "apps/webmail"        "$BLUE"

printf "${BOLD}All services started. Press Ctrl+C to stop.${NC}\n\n"

# Wait for any child to exit
wait
