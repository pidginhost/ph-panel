#!/usr/bin/env bash
# Pin the supported single-line EnvironmentFile syntax at the shared
# installer boundary, including data that shell sourcing would execute.
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=deploy/bare-vm/install-apps.sh
. "$ROOT_DIR/deploy/bare-vm/install-apps.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

cat >"$tmp/input" <<'ENV'
 # comment
 ; comment
EMPTY=
  SPACES =  interior  spaces
SINGLE=' $HOME `false` \ untouched '
DOUBLE="quote\" slash\\ dollar\$ tick\` literal\q"
UNQUOTED=one\ two\\three\"four
MIDQUOTE=one"two'three
EXPANSION=$(false)
ENV
printf 'TRAILING=keep\\ \n' >>"$tmp/input"
{
cat <<'ENV'
EMPTY=
SPACES=interior  spaces
ENV
printf 'SINGLE= %s \n' "\$HOME \`false\` \\ untouched"
cat <<'ENV'
DOUBLE=quote" slash\ dollar$ tick` literal\q
UNQUOTED=one two\three"four
MIDQUOTE=one"two'three
EXPANSION=$(false)
ENV
printf 'TRAILING=keep \n'
} >"$tmp/expected"
read_panel_env "$tmp/input" >"$tmp/actual"
cmp -s "$tmp/actual" "$tmp/expected" || { echo "literal env parsing changed values" >&2; exit 1; }
printf 'NO_NEWLINE="last value"' >"$tmp/no-newline"
[[ "$(read_panel_value NO_NEWLINE "$tmp/no-newline")" = 'last value' ]]
printf 'CRLF=value\r\n' >"$tmp/crlf"
[[ "$(read_panel_value CRLF "$tmp/crlf")" = value ]]
printf 'SPACES=override\nSPACES=\n' >"$tmp/override"
[[ -z "$(read_panel_value SPACES "$tmp/input" "$tmp/override")" ]]

for invalid in 'not an assignment' 'export KEY=value' '1KEY=value' 'KEY="unfinished' "KEY='unfinished" "KEY=continued\\"; do
    printf '%s\n' "$invalid" >"$tmp/invalid"
    if read_panel_env "$tmp/invalid" >"$tmp/out" 2>"$tmp/err"; then
        echo "invalid env syntax was accepted" >&2
        exit 1
    fi
    grep -q 'expected a single-line environment assignment' "$tmp/err"
done

# Copying decoded shared credentials must preserve characters with
# special meaning to systemd, including leading quotes and whitespace.
while IFS= read -r entry; do
    key="${entry%%=*}"
    value="${entry#*=}"
    printf '%s=%s\n' "$key" "$(encode_panel_value "$value")" >"$tmp/encoded"
    [[ "$(read_panel_value "$key" "$tmp/encoded")" = "$value" ]]
done <"$tmp/expected"

echo "panel environment tests passed"
