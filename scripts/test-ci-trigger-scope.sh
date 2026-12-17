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
  for name in build-ci-image-go build-ci-image-node build-ci-image-alpine-tools build-ci-image-docker \
    build-mr-image-go build-mr-image-node build-mr-image-alpine-tools build-mr-image-docker release:notes; do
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
if grep -qE '^(\.image-build-rules|build-(ci|mr)-image-[a-z-]+):' "$ci_file"; then
  echo "the root pipeline must not override the image build rules" >&2
  fail=1
fi
builder="$(section .image-builder: "$images_ci")"
if ! grep -qxF '    - sh ci/images/build-image.sh' <<<"$builder" ||
   grep -Eq '^  (extends|environment|allow_failure|when):' <<<"$builder"; then
  echo "the shared builder must run build-image.sh automatically without a scoped environment" >&2
  fail=1
fi
# shellcheck disable=SC2016 # Compare literal CI variables.
if [[ "$(section .build-ci-image: "$images_ci")" != '  extends: .image-builder
  resource_group: ci-images-$IMAGE_NAME
  environment: {name: ci-images, action: prepare}' ]]; then
  echo "only main should serialize publication and receive the ci-images environment" >&2
  fail=1
fi
# shellcheck disable=SC2016 # Compare literal CI variables.
if [[ "$(section .build-mr-image: "$images_ci")" != '  extends: .image-builder
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_event"
      changes:
        - ci/images/**/*' ]]; then
  echo "MR builds must run automatically for all ci/images changes without a scoped environment" >&2
  fail=1
fi
for image in go node alpine-tools docker; do
  # shellcheck disable=SC2016 # Compare literal CI variables.
  expected='  extends: .build-ci-image
  variables:
    IMAGE_NAME: "ci-'"$image"'"
  rules:
    - if: $CI_COMMIT_BRANCH == "main" && $CI_PIPELINE_SOURCE != "merge_request_event"
      changes:
        - ci/images/ci-'"$image"'/**/*
        - ci/images/.gitlab-ci.yml
        - ci/images/build-image.sh'
  if [[ "$(section "build-ci-image-$image:" "$images_ci")" != "$expected" ]]; then
    echo "$image must publish only on main for changes to its build inputs" >&2
    fail=1
  fi
  if [[ "$(section "build-mr-image-$image:" "$images_ci")" != '  extends: .build-mr-image
  variables:
    IMAGE_NAME: "ci-'"$image"'"' ]]; then
    echo "$image must use the MR builder" >&2
    fail=1
  fi
done

# Environment-scoped credentials must stay with their publishers. Check
# new jobs too, including those that inherit the main publisher template.
scoped_jobs="$(awk '
  /^[^ #]/ { job = $1 }
  /^  environment:/ || /^  extends: .*\.build-ci-image/ { print job, $0 }
' "$ci_file" "$images_ci" "$ROOT_DIR"/core/.gitlab-ci.yml "$ROOT_DIR"/apps/*/.gitlab-ci.yml)"
if [[ "$scoped_jobs" != 'deploy:github:   environment: {name: github, action: prepare}
release:github:   environment: {name: github, action: prepare}
.build-ci-image:   environment: {name: ci-images, action: prepare}
build-ci-image-go:   extends: .build-ci-image
build-ci-image-node:   extends: .build-ci-image
build-ci-image-alpine-tools:   extends: .build-ci-image
build-ci-image-docker:   extends: .build-ci-image' ]]; then
  echo "unexpected CI environment or publisher" >&2
  fail=1
fi

# The merge request pipeline pulls from the path build-image.sh pushes to.
workflow="$(section workflow:)"
# shellcheck disable=SC2016 # Compare literal CI variables.
mr_rule='    - if: $CI_PIPELINE_SOURCE == "merge_request_event"
      changes:
        - ci/images/**/*
      variables:
        CI_IMAGES_REGISTRY: "${CI_REGISTRY_IMAGE}/ci-images"
        CI_IMAGES_TAG: "mr-${CI_MERGE_REQUEST_IID}-${CI_COMMIT_SHA}"'
# shellcheck disable=SC2016 # Match the literal shell assignment.
if [[ "$workflow" != *"$mr_rule"* ]] ||
  ! grep -qF 'image="$CI_REGISTRY_IMAGE/ci-images/$IMAGE_NAME"' "$ROOT_DIR/ci/images/build-image.sh"; then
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
