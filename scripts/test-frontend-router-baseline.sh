#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ROUTER_VERSION="8.5.2"
REACT_MINIMUM="19.2.7"

version_at_least() {
  local actual="$1"
  local minimum="$2"
  local actual_major actual_minor actual_patch
  local minimum_major minimum_minor minimum_patch

  IFS=. read -r actual_major actual_minor actual_patch <<<"${actual%%-*}"
  IFS=. read -r minimum_major minimum_minor minimum_patch <<<"${minimum%%-*}"

  if ((10#$actual_major != 10#$minimum_major)); then
    ((10#$actual_major > 10#$minimum_major))
    return
  fi
  if ((10#$actual_minor != 10#$minimum_minor)); then
    ((10#$actual_minor > 10#$minimum_minor))
    return
  fi
  ((10#$actual_patch >= 10#$minimum_patch))
}

router_manifests=(
  "apps/webmail/frontend/package.json"
  "core/account/package.json"
  "core/admin/package.json"
  "core/shared/package.json"
)

failures=0
for relative_manifest in "${router_manifests[@]}"; do
  manifest="$ROOT_DIR/$relative_manifest"
  router="$(jq -r '.dependencies["react-router"] // empty' "$manifest")"
  if [[ "$router" != "$ROUTER_VERSION" ]]; then
    printf '%s must pin react-router exactly at %s; found %s\n' \
      "$relative_manifest" "$ROUTER_VERSION" "${router:-missing}" >&2
    failures=$((failures + 1))
  fi

  for dependency in react react-dom; do
    actual="$(jq -r --arg dependency "$dependency" '.dependencies[$dependency] // empty' "$manifest")"
    if [[ ! "$actual" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
      printf '%s must pin %s to an exact version; found %s\n' \
        "$relative_manifest" "$dependency" "${actual:-missing}" >&2
      failures=$((failures + 1))
      continue
    fi
    if ! version_at_least "$actual" "$REACT_MINIMUM"; then
      printf '%s pins %s at %s; react-router %s requires at least %s\n' \
        "$relative_manifest" "$dependency" "$actual" "$ROUTER_VERSION" "$REACT_MINIMUM" >&2
      failures=$((failures + 1))
    fi
  done
done

template_manifest="$ROOT_DIR/apps/_template/frontend/package.json"
if [[ "$(jq -r '.dependencies["react-router"] // empty' "$template_manifest")" != "" ]]; then
  printf 'apps/_template/frontend/package.json declares unused react-router\n' >&2
  failures=$((failures + 1))
fi

webmail_router="$ROOT_DIR/apps/webmail/frontend/src/app/router.tsx"
if ! grep -Fq 'import { RouterProvider } from "react-router/dom";' "$webmail_router"; then
  printf 'webmail must import the DOM RouterProvider from react-router/dom\n' >&2
  failures=$((failures + 1))
fi

lockfile="$ROOT_DIR/pnpm-lock.yaml"
# 8.5 added optional @types peers, which pnpm lists before react-dom.
router_resolutions="$(grep -E "${ROUTER_VERSION//./\\.}\((@types/[^ ]*)?react-dom@" "$lockfile" || true)"
if [[ -z "$router_resolutions" ]]; then
  printf 'pnpm-lock.yaml has no resolved react-router %s peer snapshots\n' "$ROUTER_VERSION" >&2
  failures=$((failures + 1))
else
  while IFS= read -r resolution; do
    react_resolutions="$(grep -oE '\(react@[0-9]+\.[0-9]+\.[0-9]+' <<<"$resolution" | sed 's/^(//' | sort -u)"
    if [[ -z "$react_resolutions" ]]; then
      printf 'pnpm-lock.yaml has a react-router %s resolution without a React peer\n' \
        "$ROUTER_VERSION" >&2
      failures=$((failures + 1))
      continue
    fi
    while IFS= read -r react_resolution; do
      actual="${react_resolution#react@}"
      if ! version_at_least "$actual" "$REACT_MINIMUM"; then
        printf 'pnpm-lock.yaml resolves react-router %s with unsupported React %s\n' \
          "$ROUTER_VERSION" "$actual" >&2
        failures=$((failures + 1))
      fi
    done <<<"$react_resolutions"
  done <<<"$router_resolutions"
fi

if ((failures > 0)); then
  exit 1
fi

printf 'Frontend router dependency baseline tests passed\n'
