#!/usr/bin/env bash
# Shell checks read files across the repository. Run them on every
# admitted pipeline while keeping component checks scoped to their inputs.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ci_file="$ROOT_DIR/.gitlab-ci.yml"
fail=0

section() {
  awk -v key="$1" '$0 == key {found=1; next} found && /^[^ #]/ {exit}
    found && !/^[[:space:]]*(#|$)/ {print}' "${2:-$ci_file}"
}

rules="$(section scripts-test: | awk '/^  [^ ]/ {rules = ($0 == "  rules:"); next} rules')"
# shellcheck disable=SC2016 # Compare the literal CI variable.
if [[ "$rules" != '    - *skip-feature-pushes
    - if: $CI_COMMIT_BRANCH == "main"
    - when: on_success' ]]; then
  echo "scripts-test must run automatically on merge requests, main and release tags" >&2
  fail=1
fi

for name in core db-manager dns-manager file-manager webmail; do
  trigger="$(section "$name:")"
  if [[ "$(awk '$1 == "needs:" { print }' <<<"$trigger")" != '  needs: *trigger-needs' ]]; then
    echo "$name must use the shared trigger prerequisites" >&2
    fail=1
  fi
  paths="$(sed -nE "s/^[[:space:]]+- ['\"]?([^'\" ]+)['\"]?$/\1/p" <<<"$trigger")"
  for path in 'docs/**/*' 'README.md' 'CODEOWNERS' '.gitlab/issue_templates/**/*' 'docker-compose.dev.yml' 'deploy/**/*'; do
    if grep -qxF -- "$path" <<<"$paths"; then
      echo "the $name trigger includes the unnecessary path filter $path" >&2
      fail=1
    fi
  done
done

# Each optional edge is required whenever its job exists in this pipeline.
expected_needs="$(
  for name in build-ci-image-go build-ci-image-node build-ci-image-alpine-tools build-ci-image-docker release:notes; do
    printf '  - job: %s\n    optional: true\n' "$name"
  done
)"
if [[ "$(section '.trigger-needs: &trigger-needs')" != "$expected_needs" ]]; then
  echo 'component triggers must wait for all selected images and tag release notes' >&2
  fail=1
fi

# The root overrides the included image rules to make selected manual builds
# blocking. Keep their main and MR path selection in sync with the producer.
image_rules="$(section '.image-build-rules: &image-build-rules')"
for image in go node alpine-tools docker; do
  key="build-ci-image-$image:"
  if ! grep -qxF '  rules: *image-build-rules' <<<"$(section "$key")"; then
    echo "build-ci-image-$image must use the blocking image build rules" >&2
    fail=1
  fi
  producer="$(section "$key" "$ROOT_DIR/ci/images/.gitlab-ci.yml")"
  image_name="$(sed -n 's/^    IMAGE_NAME: "\([^"]*\)"$/\1/p' <<<"$producer")"
  expected="$(sed -n '/^  rules:$/,$p' <<<"$producer" | sed '1d;s/^  //;s/allow_failure: true$/allow_failure: false/')"
  if [[ -z "$image_name" || "${image_rules//\$IMAGE_NAME/$image_name}" != "$expected" ]]; then
    echo "$key must retain its build paths and require a successful build" >&2
    fail=1
  fi
done

# Without a needs override the bundle waits for both earlier stages.
bundle="$(section deploy-bundle:)"
if grep -Eq '^[[:space:]]+needs:' <<<"$bundle" ||
   ! grep -qxF '  stage: bundle' <<<"$bundle" ||
   ! awk '$0 == "  - check" {check = NR} $0 == "  - trigger" {trigger = NR}
          $0 == "  - bundle" {bundle = NR} END {exit !(check && trigger && check < bundle && trigger < bundle)}' <<<"$(section stages:)"; then
  echo 'deploy-bundle must wait for every check and component trigger' >&2
  fail=1
fi

[ "$fail" -eq 0 ] || exit 1
printf 'ci trigger scope tests passed\n'
