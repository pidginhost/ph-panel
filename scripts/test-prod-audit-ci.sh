#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ci_file="$ROOT_DIR/.gitlab-ci.yml"
job="$(awk '/^audit:prod:$/,/^# pages /' "$ci_file")"

audit_version="$(sed -n 's/.*npx --yes pnpm@\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\) audit.*/\1/p' <<<"$job")"
audit_major="${audit_version%%.*}"
if [[ -z "$audit_version" || "$audit_major" -lt 11 ]]; then
  echo "audit:prod must use pnpm 11+ for the supported bulk advisory endpoint" >&2
  exit 1
fi

grep -q 'image: node:26-alpine' <<<"$job"

if grep -q 'corepack' <<<"$job"; then
  echo "audit:prod must select its own pnpm version independently of Corepack" >&2
  exit 1
fi

if grep -q 'pnpm install' <<<"$job"; then
  echo "audit:prod should audit the lockfile without installing dependencies" >&2
  exit 1
fi

if grep -q 'changes:' <<<"$job"; then
  echo "audit:prod must run on every merge request and main pipeline" >&2
  exit 1
fi

# A transient registry timeout can block the deploy bundle.
if ! grep -q 'retry:' <<<"$job"; then
  echo "audit:prod must declare retry: a registry timeout can block the deploy bundle" >&2
  exit 1
fi
if ! grep -q 'script_failure' <<<"$job"; then
  echo "audit:prod retry must cover script_failure -- that is how a registry timeout surfaces" >&2
  exit 1
fi

grep -q -- '- \*skip-feature-pushes' <<<"$job"
grep -q -- '- when: on_success' <<<"$job"
grep -q 'npx --yes pnpm@.* audit --prod --audit-level moderate' <<<"$job"

# npx selects the initial CLI only. Without this option pnpm replaces itself
# with package.json's install version before it runs the audit.
if ! grep -Eq '^[[:space:]]+- npx --yes pnpm@[^ ]+ audit .*--pm-on-fail=ignore([[:space:]]|$)' <<<"$job"; then
  echo "audit:prod must keep its pinned CLI instead of switching to the workspace pnpm version" >&2
  exit 1
fi

printf 'production dependency audit CI tests passed\n'
