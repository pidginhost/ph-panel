#!/usr/bin/env bash
# BUILD-INFO distinguishes deployments and states the schema version the
# panel must reach, without executing input when read by a shell.
set -euo pipefail

# These tests also run inside a pipeline; local-build cases must not inherit it.
unset CI_PIPELINE_ID CI_JOB_ID CI_COMMIT_TAG

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$ROOT_DIR/scripts/write-build-info.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fail() {
  echo "deploy-bundle-build-info: $*" >&2
  exit 1
}

new_repo() {
  git init --quiet "$1"
  git -C "$1" -c user.name=t -c user.email=t@example.invalid \
    commit --quiet --allow-empty -m init
  git -C "$1" rev-parse HEAD
}

panel_sha="$(new_repo "$tmp/panel")"
agent_sha=1111111111111111111111111111111111111111
mkdir -p "$tmp/agent" "$tmp/bin"
# Model the build settings printed by go version -m, without needing a Go
# toolchain in the scripts-test image.
cat >"$tmp/bin/go" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1" == version && "$2" == -m ]] || exit 2
cat "$3"
SH
chmod +x "$tmp/bin/go"
export PATH="$tmp/bin:$PATH"
for name in phpanel-agent phpanel-agent-tool phpanel-cgexec; do
  printf '\tbuild\tvcs.revision=%s\n\tbuild\tvcs.modified=false\n' "$agent_sha" >"$tmp/agent/$name-linux-amd64"
done
migrations="$tmp/migrations"
mkdir -p "$migrations"
: >"$migrations/000001_init.up.sql"
: >"$migrations/000179_webmail_login_revocation.up.sql"
: >"$migrations/000179_webmail_login_revocation.down.sql"
: >"$migrations/000180_next.down.sql"
: >"$migrations/webmail_drop_preflight.sql"

out="$tmp/BUILD-INFO"
VERSION=0.0.0+gitabc1234 CI_PIPELINE_ID=4242 CI_JOB_ID=5151 \
  bash "$SCRIPT" "$out" "$tmp/panel" "$tmp/agent" "$migrations" || fail "write-build-info failed"

keys="$(cut -d= -f1 "$out" | sort | tr '\n' ' ')"
[ "$keys" = "AGENT_COMMIT BUILD_ID PACKAGE_VERSION PANEL_COMMIT PIPELINE_ID SCHEMA_VERSION VERSION " ] || \
  fail "unexpected keys: $keys"
(
  # shellcheck disable=SC1090
  . "$out"
  [ "$PANEL_COMMIT" = "$panel_sha" ] || exit 11
  [ "$AGENT_COMMIT" = "$agent_sha" ] || exit 12
  [ "$BUILD_ID" = "${panel_sha:0:12}-${agent_sha:0:12}" ] || exit 13
  [ "$VERSION" = "0.0.0+gitabc1234" ] || exit 14
  # Only up migrations count, and the numeric prefix loses its zeros.
  [ "$SCHEMA_VERSION" = "179" ] || exit 15
  [ "$PIPELINE_ID" = "4242" ] || exit 16
  [ "$PACKAGE_VERSION" = "build-5151" ] || exit 17
) || fail "BUILD-INFO values are wrong (check $?)"

# A local build without agent binaries still produces a usable file.
VERSION=dev bash "$SCRIPT" "$tmp/no-agent" "$tmp/panel" "$tmp/missing" "$migrations" || \
  fail "write-build-info failed without agent binaries"
grep -qx 'AGENT_COMMIT=none' "$tmp/no-agent" || fail "missing agent is not recorded as none"
grep -qx "BUILD_ID=${panel_sha:0:12}-none" "$tmp/no-agent" || fail "BUILD_ID without an agent is wrong"
grep -qx 'PIPELINE_ID=local' "$tmp/no-agent" || fail "a build outside CI is not marked local"

VERSION='~' bash "$SCRIPT" "$tmp/tilde" "$tmp/panel" "$tmp/missing" "$migrations"
# This metadata file is generated above.
# shellcheck source=/dev/null
( . "$tmp/tilde"; [ "$VERSION" = '~' ] ) || fail "VERSION changes when sourced"

VERSION=v1.0.0 CI_COMMIT_TAG=v1.0.0 CI_JOB_ID=5151 \
  bash "$SCRIPT" "$tmp/tag" "$tmp/panel" "$tmp/agent" "$migrations"
grep -qx 'PACKAGE_VERSION=v1.0.0' "$tmp/tag" || fail "release package version is wrong"

# Provenance must describe the staged binaries, including external binaries,
# rather than the HEAD of an unrelated or newer sibling checkout.
cp "$tmp/agent/phpanel-cgexec-linux-amd64" "$tmp/original"
printf '\tbuild\tvcs.revision=%040d\n\tbuild\tvcs.modified=false\n' 2 >"$tmp/agent/phpanel-cgexec-linux-amd64"
if VERSION=dev bash "$SCRIPT" "$tmp/mixed" "$tmp/panel" "$tmp/agent" "$migrations" 2>/dev/null; then
  fail "mixed agent revisions were accepted"
fi
printf '\tbuild\tvcs.revision=%s\n\tbuild\tvcs.modified=true\n' "$agent_sha" >"$tmp/agent/phpanel-cgexec-linux-amd64"
if VERSION=dev bash "$SCRIPT" "$tmp/dirty" "$tmp/panel" "$tmp/agent" "$migrations" 2>/dev/null; then
  fail "an uncommitted agent build was accepted"
fi
: >"$tmp/agent/phpanel-cgexec-linux-amd64"
if VERSION=dev bash "$SCRIPT" "$tmp/unknown" "$tmp/panel" "$tmp/agent" "$migrations" 2>/dev/null; then
  fail "an agent without build settings was accepted"
fi
mv "$tmp/original" "$tmp/agent/phpanel-cgexec-linux-amd64"

# The file is sourced as shell on the host, so nothing unsafe may get in.
if VERSION='1.0;touch pwned' bash "$SCRIPT" "$tmp/bad" "$tmp/panel" "$tmp/agent" "$migrations" 2>/dev/null; then
  fail "an unsafe VERSION was accepted"
fi
if VERSION=dev bash "$SCRIPT" "$tmp/empty" "$tmp/panel" "$tmp/agent" "$tmp/no-migrations" 2>"$tmp/error"; then
  fail "a missing migrations dir was accepted"
fi
grep -q 'no migrations dir' "$tmp/error" || fail "missing migrations check failed for an unrelated reason"
mkdir "$tmp/empty-migrations"
if VERSION=dev bash "$SCRIPT" "$tmp/empty" "$tmp/panel" "$tmp/agent" "$tmp/empty-migrations" 2>"$tmp/error"; then
  fail "an empty migrations dir was accepted"
fi
grep -q 'no up migrations' "$tmp/error" || fail "empty migrations check failed for an unrelated reason"

grep -qE '^[^#]*scripts/write-build-info\.sh' "$ROOT_DIR/scripts/build-deploy-bundle.sh" || \
  fail "build-deploy-bundle.sh does not write BUILD-INFO"

echo "deploy bundle build info ok"
