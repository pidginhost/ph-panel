#!/usr/bin/env bash
# The deploy bundle is the only thing that lands on a fresh panel host,
# so every install script the operator is told to run next must be inside
# it. deploy/bare-vm/install.sh points at deploy/panel-https/install.sh
# when it finishes; if the bundle does not carry that file the documented
# sequence dead-ends on "command not found".
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BUNDLE_SCRIPT="$ROOT_DIR/scripts/build-deploy-bundle.sh"

fail() {
  echo "deploy-bundle-staging: $*" >&2
  exit 1
}

[ -f "$BUNDLE_SCRIPT" ] || fail "scripts/build-deploy-bundle.sh is missing"

command_has_arg() {
  local command="$1" target="$2"
  awk -v command="$command" -v target="$target" '
    /^[[:space:]]*#/ { next }
    $0 ~ "^[[:space:]]*" command "[[:space:]]" { in_command = 1 }
    in_command {
      for (i = 1; i <= NF; i++) {
        if ($i == target || $i == "\"" target "\"") found = 1
      }
      if ($0 !~ /\\[[:space:]]*$/) in_command = 0
    }
    END { exit !found }
  ' "$BUNDLE_SCRIPT"
}

# Collect every deploy/<dir>/<script>.sh the installers name in their
# help text or next-steps output, or that the bare-vm README tells the
# operator to run from the bundle.
referenced="$(grep -hoE 'deploy/[a-zA-Z0-9_-]+/[a-zA-Z0-9_-]+\.sh' \
  "$ROOT_DIR/deploy/bare-vm/install.sh" \
  "$ROOT_DIR/deploy/bare-vm/install-apps.sh" \
  "$ROOT_DIR/deploy/bare-vm/README.md" \
  | sort -u)"

[ -n "$referenced" ] || fail "no deploy script references found — this test is not checking anything"

checked=0
for path in $referenced; do
  [ -f "$ROOT_DIR/$path" ] || \
    fail "$path is referenced by an installer but is missing from the repository"
  checked=$((checked + 1))

  command_has_arg cp "$path" || \
    fail "$path is referenced by an installer but build-deploy-bundle.sh never copies it into the bundle"

  # Copying is not enough — the destination directory has to be created
  # too, or `cp` fails the build.
  dir="${path%/*}"
  command_has_arg mkdir "\$BUNDLE_ROOT/$dir" || \
    fail "build-deploy-bundle.sh copies $path but never creates \$BUNDLE_ROOT/$dir"
done

[ "$checked" -gt 0 ] || fail "no referenced deploy scripts were verified"

# macOS bsdtar stores extended attributes (com.apple.provenance) as pax
# headers, and GNU tar on the panel host warns about each one on extract.
grep -Eq '^[^#]*[[:space:]]tar[[:space:]]+--no-xattrs[[:space:]]' "$BUNDLE_SCRIPT" || \
  fail "build-deploy-bundle.sh must create the tarball with --no-xattrs"

echo "deploy bundle staging ok ($checked scripts)"
