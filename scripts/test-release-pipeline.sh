#!/usr/bin/env bash
# A v* tag runs every check, needs its CHANGELOG section, builds the deploy
# bundle against the agent's matching tag and publishes a GitLab release.
# Only a release tag moves the core image's stable tag.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
root="$ROOT_DIR/.gitlab-ci.yml"
core="$ROOT_DIR/core/.gitlab-ci.yml"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failures=0

check() { # <description> <file> <fixed string>
  if ! grep -qF -- "$3" "$2"; then
    printf 'FAIL: %s (lacks: %s)\n' "$1" "$3" >&2
    failures=$((failures + 1))
  fi
}

# job <file> <name>: the job's lines, from its key to the next top-level key.
job() {
  awk -v key="$2:" '$0 == key { on = 1; print; next } on && /^[^ #]/ { exit } on' "$1"
}

check "tags pass the shared skip rule" "$root" '$CI_COMMIT_BRANCH != "main" && $CI_COMMIT_TAG !~ /^v/'

job "$root" release:notes > "$tmp/notes"
check "release:notes gates the build" "$tmp/notes" 'stage: check'
check "release:notes reads the tag section" "$tmp/notes" 'scripts/release-notes.sh "$CI_COMMIT_TAG" CHANGELOG.md'

job "$root" deploy-bundle > "$tmp/bundle"
check "deploy-bundle runs on tags" "$tmp/bundle" '- if: $CI_COMMIT_TAG =~ /^v/'
check "deploy-bundle uses the agent checkout helper" "$tmp/bundle" './scripts/clone-agent.sh ../phpanel-server-agent'
check "deploy-bundle runs the tested publisher" "$tmp/bundle" './scripts/publish-deploy-bundle.sh'
check "deploy-bundle pins the agent to its newest green main commit" "$tmp/bundle" './scripts/latest-green-agent.sh "$CI_API_V4_URL" "$AGENT_PROJECT_ID"'
check "deploy-bundle serializes publication" "$tmp/bundle" 'resource_group: deploy-bundle'
check "deploy-bundle publishes BUILD-INFO" "$tmp/bundle" 'BUILD-INFO'

job "$root" release > "$tmp/release"
check "release runs on tags" "$tmp/release" '- if: $CI_COMMIT_TAG =~ /^v/'
check "release uses the notes" "$tmp/release" 'description: release-notes.md'
check "release links the bundle" "$tmp/release" '${PACKAGE_REGISTRY_URL}/${CI_COMMIT_TAG}/phpanel-deploy.tar.gz'

job "$core" build > "$tmp/core-build"
check "core image builds on tags" "$tmp/core-build" '- if: $CI_COMMIT_TAG =~ /^v/'
check "core image is tagged with the release" "$tmp/core-build" 'IMAGE_TAG="${CI_COMMIT_TAG:-${CI_COMMIT_SHA}}"'
check "only a release moves stable" "$tmp/core-build" 'case "${CI_COMMIT_TAG:-}" in'

if ((failures > 0)); then
  exit 1
fi
printf 'release pipeline tests passed\n'
