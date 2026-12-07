#!/usr/bin/env bash
# Prints the core packages one integration-backend shard tests, reading the
# full `go list ./...` output on stdin. The shards split the slowest
# packages (internal/api/account, internal/api) from the rest; together they
# cover every package exactly once.
#
# Usage: go list ./... | core-test-shard.sh <account|api|rest>
set -euo pipefail

case "${1:-}" in
  account|api|rest) ;;
  *)
    echo "usage: go list ./... | core-test-shard.sh <account|api|rest>" >&2
    exit 2
    ;;
esac

awk -v shard="$1" -v api="github.com/pidginhost/ph-panel/core/internal/api" '
  {
    group = "rest"
    if ($0 == api) group = "api"
    if ($0 == api "/account" || index($0, api "/account/") == 1) group = "account"
    if (group == shard) print
  }
'
