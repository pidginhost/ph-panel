#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VALIDATOR="${SCRIPT_DIR}/test-nosec-annotations.sh"
FIXTURE_DIR="$(mktemp -d)"
trap 'rm -rf -- "$FIXTURE_DIR"' EXIT

mkdir -p "$FIXTURE_DIR/valid/.cache" "$FIXTURE_DIR/valid/vendor"
printf '%s\n' 'package fixture' 'func valid() {} // #nosec G304 G122 -- paths are fixture constants' >"$FIXTURE_DIR/valid/fixture.go"
printf '%s\n' 'func validComma() {} // #nosec G304,G122 -- paths are fixture constants' >>"$FIXTURE_DIR/valid/fixture.go"
printf '%s\n' 'package fixture' '// #nosec' >"$FIXTURE_DIR/valid/.cache/generated.go"
printf '%s\n' 'package fixture' '// #nosec' >"$FIXTURE_DIR/valid/vendor/dependency.go"
"$VALIDATOR" "$FIXTURE_DIR/valid" >/dev/null

for invalid in \
  '// #nosec -- missing rule' \
  '// #nosec G12 -- malformed rule' \
  '// #nosec G304 --' \
  $'// #nosec G304 -- \t'; do
  case_dir="$(mktemp -d "$FIXTURE_DIR/invalid.XXXXXX")"
  printf '%s\n' 'package fixture' "$invalid" >"$case_dir/fixture.go"
  if "$VALIDATOR" "$case_dir" >/dev/null 2>&1; then
    printf 'validator accepted malformed annotation: %s\n' "$invalid" >&2
    exit 1
  fi
done

printf 'gosec annotation validator tests passed\n'
