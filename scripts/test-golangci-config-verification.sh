#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

components=(
  .
  core
  apps/_template
  apps/db-manager
  apps/dns-manager
  apps/file-manager
  apps/webmail
)

failures=0
for component in "${components[@]}"; do
  output="$(awk '
    /^lint[[:space:]]*:/ { in_lint = 1; next }
    in_lint && /^[^[:space:]#][^:]*:/ { exit }
    in_lint && /^\t/ { print }
  ' "$ROOT_DIR/$component/Makefile")"
  verify_line="$(awk '/(GOLANGCI_LINT|golangci-lint).*config verify/ { print NR; exit }' <<<"$output")"
  run_line="$(awk '/(GOLANGCI_LINT|golangci-lint).*run / { print NR; exit }' <<<"$output")"

  if [[ -z "$verify_line" ]]; then
    printf '%s: lint does not verify the golangci-lint config\n' "$component" >&2
    failures=$((failures + 1))
    continue
  fi
  if [[ -z "$run_line" ]]; then
    printf '%s: lint does not run golangci-lint\n' "$component" >&2
    failures=$((failures + 1))
    continue
  fi
  if ((verify_line >= run_line)); then
    printf '%s: lint verifies the config after golangci-lint runs\n' "$component" >&2
    failures=$((failures + 1))
  fi
done

if ((failures > 0)); then
  exit 1
fi

printf 'golangci-lint config verification tests passed\n'
