#!/usr/bin/env bash
# shellcheck disable=SC2016 # Compare literal GitLab variables with the job definitions.
# Each selected child pipeline must block its merge request on frontend types.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

field() {
  awk -v key="  $1:" '$0 == key { found=1; next } /^  [^ ]/ { found=0 } found'
}

check_job() {
  local file=$1 name=$2 block rules script command
  local parent_rule='    - if: $CI_PIPELINE_SOURCE == "parent_pipeline"'
  shift 2
  block=$(awk -v key="$name:" '
    { sub(/[[:space:]]+#.*/, ""); sub(/[[:space:]]+$/, "") }
    /^#/ { next }
    $0 == key { found=1; next }
    found && /^[^ ]/ { exit }
    found && NF { print }
  ' "$file")

  # The root pipeline already selected the component by changed paths. The
  # first child rule must admit it without conditions or optional execution.
  rules=$(field rules <<<"$block")
  if [[ "$rules" != "$parent_rule" && "$rules" != "$parent_rule"$'\n    - '* ]]; then
    echo "$file $name must run in the selected child pipeline" >&2
    return 1
  fi
  if ! awk '/^  allow_failure:/ && $0 != "  allow_failure: false" { exit 1 }
            /^  when:/ && $0 !~ /^  when: (always|on_success)$/ { exit 1 }' <<<"$block"; then
    echo "$file $name must block the parent pipeline" >&2
    return 1
  fi

  script=$(field script <<<"$block")
  for command in "$@"; do
    if ! grep -Fxq -- "    - $command" <<<"$script"; then
      echo "$file $name is missing script command: $command" >&2
      return 1
    fi
  done
}

check_job core/.gitlab-ci.yml lint-frontend \
  '(cd core/admin && pnpm exec tsc -b)' \
  '(cd core/account && pnpm exec tsc -b)' \
  '(cd ui && pnpm lint)'

for app in dns-manager webmail; do
  check_job "apps/$app/.gitlab-ci.yml" lint-frontend \
    'cd apps/${APP_NAME}/frontend && pnpm lint && pnpm exec tsc -b'
done

for app in db-manager file-manager; do
  check_job "apps/$app/.gitlab-ci.yml" build-frontend \
    'cd apps/${APP_NAME}/frontend && pnpm build'
  if ! jq -e '.scripts.build == "tsc -b && vite build"' "apps/$app/frontend/package.json" >/dev/null; then
    echo "$app build must type-check before bundling" >&2
    exit 1
  fi
done

printf 'ci frontend typecheck tests passed\n'
