#!/usr/bin/env bash
# shellcheck disable=SC2016 # Compare literal GitLab variables in rule expressions.
# The GitHub mirror runs last: on a release tag once every other job has
# passed, and on main only on request, without blocking the pipeline. Two
# runs never push at once, and the test job uses the tools the mirror uses.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ci_file="$ROOT_DIR/.gitlab-ci.yml"
fail=0

section() {
  awk -v key="$1" '$0 == key {found=1; next} found && /^[^ #]/ {exit}
    found && !/^[[:space:]]*(#|$)/ {print}' "$ci_file"
}

last_stage="$(awk '/^stages:/ {s=1; next} s && /^  - / {last=$2} s && /^[^ ]/ {exit} END {print last}' "$ci_file")"
if [[ "$last_stage" != github ]]; then
  echo "github must be the last stage, found $last_stage" >&2
  fail=1
fi

job="$(section deploy:github:)"
test_job="$(section mirror:test:)"
rules='  rules:
    - if: $CI_COMMIT_REF_PROTECTED != "true"
      when: never
    - if: $CI_COMMIT_TAG =~ /^v/
      exists: [ci/github-mirror/mirror.sh]
    - if: $CI_COMMIT_BRANCH == "main"
      exists: [ci/github-mirror/mirror.sh]
      when: manual
      allow_failure: true'
if [[ "$job" != *"$rules" ]]; then
  echo "deploy:github must run on release tags and manually, non-blocking, on main" >&2
  fail=1
fi
# It uses no artifacts; expired ones would fail a later manual run.
# GITHUB_TOKEN is scoped to the github environment.
for line in '  stage: github' '  resource_group: github-mirror' '  dependencies: []' \
  '  before_script: *mirror_tools' '  environment: {name: github, action: prepare}'; do
  if ! grep -qxF "$line" <<<"$job"; then
    echo "deploy:github must have: $line" >&2
    fail=1
  fi
done
if ! grep -qF 'sh ci/github-mirror/mirror.sh ' <<<"$job"; then
  echo "deploy:github must run ci/github-mirror/mirror.sh" >&2
  fail=1
fi
if ! grep -qxF '  before_script: *mirror_tools' <<<"$test_job" ||
  ! grep -qF 'sh ci/github-mirror/mirror_test.sh' <<<"$test_job"; then
  echo "mirror:test must run mirror_test.sh with the mirror's tools" >&2
  fail=1
fi
if ! grep -qF 'sh ci/github-mirror/release_test.sh' <<<"$test_job"; then
  echo "mirror:test must run release_test.sh" >&2
  fail=1
fi

# The GitHub release follows the mirror push of its tag, on protected tags only.
release_job="$(section release:github:)"
release_rules='  rules:
    - if: $CI_COMMIT_REF_PROTECTED != "true"
      when: never
    - if: $CI_COMMIT_TAG =~ /^v/
      exists: [ci/github-mirror/release.sh]'
if [[ "$release_job" != *"$release_rules" ]]; then
  echo "release:github must run on protected release tags only" >&2
  fail=1
fi
for line in '  stage: github' '  needs: ["deploy:github", deploy-bundle]' '  resource_group: github-mirror' \
  '  environment: {name: github, action: prepare}' \
  '    - (cd dist && sha256sum -c phpanel-deploy.tar.gz.sha256)'; do
  if ! grep -qxF "$line" <<<"$release_job"; then
    echo "release:github must have: $line" >&2
    fail=1
  fi
done
publish='    - sh ci/github-mirror/release.sh pidginhost/ph-panel "$CI_COMMIT_TAG" "PH Panel $CI_COMMIT_TAG"'
if ! grep -qxF "$publish release-notes.md dist/phpanel-deploy.tar.gz dist/phpanel-deploy.tar.gz.sha256" <<<"$release_job"; then
  echo "release:github must publish only the bundle and checksum to pidginhost/ph-panel" >&2
  fail=1
fi

if [[ "$test_job" != *'    - if: $CI_COMMIT_BRANCH == "main"
      exists: [ci/github-mirror/mirror_test.sh]
    - changes:'*'      exists: [ci/github-mirror/mirror_test.sh]' ]]; then
  echo "mirror:test must skip checkouts without the mirror tests" >&2
  fail=1
fi

if [[ "$fail" != 0 ]]; then
  exit 1
fi

# Recovery is opt-in within the existing manual publisher.
recovery_guard='      if [ "$CI_COMMIT_REF_PROTECTED" = true ] && [ "${CI_COMMIT_BRANCH:-}" = main ] && [ "${CI_COMMIT_BEFORE_SHA:-}" = f373eb06f97815cb54f39416e4033a8619d11c5e ] && [ "${RECOVER_PANEL_170:-}" = 1 ]; then'
if [[ "$(grep -cxF "$recovery_guard" <<<"$job")" != 2 ]] ||
   ! grep -qF 'sha256sum -c phpanel-deploy.tar.gz.sha256' <<<"$job" ||
   ! grep -qF 'sh ci/github-mirror/release.sh pidginhost/ph-panel v1.7.0 ' <<<"$job"; then
  echo '1.7.0 recovery must use protected main, pinned assets and the standard publisher' >&2
  exit 1
fi

printf 'ci github-mirror tests passed\n'
