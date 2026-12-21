#!/usr/bin/env bash
# integration-backend runs in shards; every core package must land in
# exactly one, or a package silently stops being tested.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$ROOT_DIR/scripts/core-test-shard.sh"
p=github.com/pidginhost/ph-panel/core
list="$p
$p/internal/api
$p/internal/api/account
$p/internal/api/account/sub
$p/internal/api/accountx
$p/internal/api/admin
$p/internal/service
${p//./x}/internal/api"

all=""
for shard in account api rest; do
  out="$(printf '%s\n' "$list" | "$SCRIPT" "$shard")"
  [ -n "$out" ] || { echo "core-test-shard: $shard is empty" >&2; exit 1; }
  all+="$out"$'\n'
done
if [ "$(printf '%s' "$all" | sort)" != "$(printf '%s\n' "$list" | sort)" ]; then
  echo "core-test-shard: shards do not cover every package exactly once:" >&2
  printf '%s' "$all" | sort | uniq -c >&2
  exit 1
fi
[ "$(printf '%s\n' "$list" | "$SCRIPT" api)" = "$p/internal/api" ] || { echo "core-test-shard: api shard is not the root api package" >&2; exit 1; }
[ "$(printf '%s\n' "$list" | "$SCRIPT" account)" = "$p/internal/api/account
$p/internal/api/account/sub" ] || { echo "core-test-shard: incorrect account packages" >&2; exit 1; }
if printf '%s\n' "$list" | "$SCRIPT" bogus >/dev/null 2>&1; then
  echo "core-test-shard: an unknown shard must fail" >&2
  exit 1
fi

job="$(awk '/^integration-backend:$/{f=1; next} f && /^[^ #]/{exit} f' "$ROOT_DIR/core/.gitlab-ci.yml")"
for want in 'SHARD: [account, api, rest]' 'core-test-shard.sh "$SHARD"' \
  "gcflags='golang.org/x/crypto/blowfish=-race=false'" \
  'go test -race -gcflags="$gcflags" -c -o /dev/null "$@"' \
  'go test -race -gcflags="$gcflags" -count=1 -p 1 -timeout 20m "$@"'; do
  grep -qF -- "$want" <<<"$job" || { echo "core-test-shard: integration-backend does not use: $want" >&2; exit 1; }
done

printf 'core test shard tests passed\n'
