#!/usr/bin/env bash
# Images and CI jobs install pnpm themselves (Node 25+ has no corepack), so
# each install must name the version package.json pins.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"
failures=0
fail() { printf 'FAIL: %s\n' "$*" >&2; failures=$((failures + 1)); }

pin="$(sed -n 's/.*"packageManager": *"pnpm@\([^"]*\)".*/\1/p' package.json)"
[[ -n "$pin" ]] || { echo "package.json has no pnpm packageManager pin" >&2; exit 1; }

image_pin="$(sed -n 's/^ENV PNPM_VERSION=\(.*\)$/\1/p' ci/images/ci-node/Dockerfile)"
[[ "$image_pin" == "$pin" ]] || fail "ci-node installs pnpm $image_pin, package.json pins $pin"

for file in deploy/Dockerfile apps/*/deploy/Dockerfile apps/*/.gitlab-ci.yml core/.gitlab-ci.yml .gitlab-ci.yml; do
  if grep -q 'corepack' "$file"; then
    fail "$file uses corepack, which Node 25+ no longer ships"
  fi
  installs="$(grep -o 'npm install -g pnpm@[^ ]*' "$file" | sed 's/.*pnpm@//' || true)"
  for version in $installs; do
    [[ "$version" == "$pin" ]] || fail "$file installs pnpm $version, package.json pins $pin"
  done
  if grep -q 'pnpm install' "$file" && [[ "$file" == *Dockerfile ]] && [[ -z "$installs" ]]; then
    fail "$file runs pnpm install without installing pnpm $pin"
  fi
done

if ((failures > 0)); then exit 1; fi
echo "pnpm pin tests passed"
