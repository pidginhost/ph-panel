#!/usr/bin/env bash
# shellcheck disable=SC2016 # Compare literal GitLab variables in rule expressions.
# A main bundle can include changes from a previous, cancelled pipeline.
# Every main pipeline must run the blocking checks regardless of its diff.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ci_file="$ROOT_DIR/.gitlab-ci.yml"

# Keep nested rule attributes and their order. GitLab uses the first match.
section() {
  awk -v key="$1" '
    { sub(/[[:space:]]+#.*/, ""); sub(/[[:space:]]+$/, "") }
    $0 == key { found = 1; next }
    found && /^[^ #]/ { exit }
    found && !/^[[:space:]]*(#|$)/ { print }
  ' "$ci_file"
}

# Read to the end: exiting early would SIGPIPE the writer and, under
# pipefail, fail the caller's command substitution without a message.
field() {
  awk -v key="  $1:" 'done {next} $0 == key {found=1; next} found && /^  [^ ]/ {done=1; next} found'
}

main_rule='    - if: $CI_COMMIT_BRANCH == "main"'
# A merge request that changes ci/images only redirects its image pulls.
workflow="$main_rule
      auto_cancel:
        on_new_commit: none
    - if: \$CI_PIPELINE_SOURCE == \"merge_request_event\"
      changes:
        - ci/images/**/*
      variables:
        CI_IMAGES_REGISTRY: \"\${CI_REGISTRY_IMAGE}/ci-images\"
        CI_IMAGES_TAG: \"mr-\${CI_MERGE_REQUEST_IID}-\${CI_COMMIT_SHA}\"
    - when: always"
if [[ "$(section workflow: | field rules)" != "$workflow" ]]; then
  echo 'workflow must disable auto-cancel for main before allowing other pipelines' >&2
  exit 1
fi

skip_rule='  if: $CI_PIPELINE_SOURCE != "merge_request_event" && $CI_COMMIT_BRANCH != "main" && $CI_COMMIT_TAG !~ /^v/
  when: never'
if [[ "$(section '.skip-feature-pushes: &skip-feature-pushes')" != "$skip_rule" ]]; then
  echo 'the shared skip rule must admit main, merge requests and release tags' >&2
  exit 1
fi

# A new list item ends the main rule. Any intervening attribute could make
# the check conditional, optional or manual.
prefix="    - *skip-feature-pushes
$main_rule"
components=(core db-manager dns-manager file-manager webmail)
for job in scripts-test pkg-check appsdk-check mirror:test "${components[@]}"; do
  block="$(section "$job:")"
  job_rules="$(field rules <<<"$block")"
  expected=$prefix
  if [[ "$job" == mirror:test ]]; then
    expected+=$'\n      exists: [ci/github-mirror/mirror_test.sh]'
  fi
  if [[ "$job_rules" != "$expected"$'\n    - '* ]]; then
    echo "$job must run on main before filtering by changed paths" >&2
    exit 1
  fi

  if ! awk '/^  when:/ && !/^  when: (on_success|always)$/ {exit 1}
          /^  allow_failure:/ && $0 != "  allow_failure: false" {exit 1}' <<<"$block"; then
    echo "$job must be an automatic, blocking job" >&2
    exit 1
  fi
done

# The bundle stage must wait for the component checks to finish.
for job in "${components[@]}"; do
  trigger="$(section "$job:" | field trigger)"
  if ! grep -Eq '^    strategy: (depend|mirror)$' <<<"$trigger"; then
    echo "$job must wait for the child pipeline result" >&2
    exit 1
  fi
done

printf 'ci main-validates tests passed\n'
