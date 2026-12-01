#!/usr/bin/env bash
# Every child pipeline that pulls a pre-baked CI image must pin the same
# CI_IMAGES_TAG that ci/images/.gitlab-ci.yml publishes. A child that pins an
# older tag, or none, only works while the parent trigger forwards its own
# value, and runs the old image whenever it does not.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

tag_in() {
  sed -n 's/^  CI_IMAGES_TAG: "\(.*\)"$/\1/p' "$1"
}

want="$(tag_in "$ROOT_DIR/ci/images/.gitlab-ci.yml")"
if [[ -z "$want" ]]; then
  echo "could not read CI_IMAGES_TAG from ci/images/.gitlab-ci.yml" >&2
  exit 1
fi

failures=0
for ci_file in "$ROOT_DIR"/core/.gitlab-ci.yml "$ROOT_DIR"/apps/*/.gitlab-ci.yml; do
  grep -q 'CI_IMAGES_TAG}' "$ci_file" || continue
  got="$(tag_in "$ci_file")"
  if [[ "$got" != "$want" ]]; then
    printf '%s pins CI_IMAGES_TAG "%s"; ci/images publishes "%s"\n' \
      "${ci_file#"$ROOT_DIR"/}" "$got" "$want" >&2
    failures=$((failures + 1))
  fi
done

if ((failures > 0)); then
  exit 1
fi

printf 'ci images tag tests passed\n'
