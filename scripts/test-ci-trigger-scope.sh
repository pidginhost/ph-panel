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

# Image builds keep their own rules: automatic and blocking on a merge
# request, since they publish only to the merge request's registry path.
# main rebuilds an image when its own files change, never for a root CI edit.
images_ci="$ROOT_DIR/ci/images/.gitlab-ci.yml"
if grep -qE '^(\.image-build-rules|build-ci-image-[a-z-]+):' "$ci_file"; then
  echo "the root pipeline must not override the image build rules" >&2
  fail=1
fi
for image in go node alpine-tools docker; do
  key="build-ci-image-$image:"
  producer="$(section "$key" "$images_ci")"
  image_name="$(sed -n 's/^    IMAGE_NAME: "\([^"]*\)"$/\1/p' <<<"$producer")"
  rules_block="$(sed -n '/^  rules:$/,$p' <<<"$producer")"
  # shellcheck disable=SC2016 # Compare literal CI variables.
  expected='  rules:
    - if: $CI_COMMIT_BRANCH == "main"
      changes:
        - ci/images/'"$image_name"'/**/*
        - ci/images/.gitlab-ci.yml
        - ci/images/build-image.sh
    - if: $CI_PIPELINE_SOURCE == "merge_request_event"
      changes:
        - ci/images/**/*'
  if [[ -z "$image_name" || "$rules_block" != "$expected" ]]; then
    echo "$key must build automatically for any ci/images change on a merge request and for its own files on main" >&2
    fail=1
  fi
done
template="$(section .build-ci-image: "$images_ci")"
for line in '  environment: {name: ci-images, action: prepare}' '    - sh ci/images/build-image.sh'; do
  if ! grep -qxF -- "$line" <<<"$template"; then
    echo ".build-ci-image must have: $line" >&2
    fail=1
  fi
done
# The merge request pipeline pulls from the path build-image.sh pushes to.
workflow="$(section workflow:)"
# shellcheck disable=SC2016 # Compare literal CI variables.
mr_rule='    - if: $CI_PIPELINE_SOURCE == "merge_request_event"
      changes:
        - ci/images/**/*
      variables:
        CI_IMAGES_REGISTRY: "${CI_REGISTRY_IMAGE}/ci-images/mr-${CI_MERGE_REQUEST_IID}"'
# shellcheck disable=SC2016 # Match the literal shell assignment.
if [[ "$workflow" != *"$mr_rule"* ]] ||
  ! grep -qF 'image="$CI_REGISTRY_IMAGE/ci-images/mr-$CI_MERGE_REQUEST_IID/$IMAGE_NAME"' "$ROOT_DIR/ci/images/build-image.sh"; then
  echo "a merge request that changes ci/images must pull its images from the path it pushed them to" >&2
  fail=1
fi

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
