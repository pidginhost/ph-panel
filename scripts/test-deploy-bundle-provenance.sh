#!/usr/bin/env bash
# Run the bundle builder with build-tool fixtures, but real staging and tar,
# to check that metadata describes the artifacts inside the archive.
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fail() { echo "deploy-bundle-provenance: $*" >&2; exit 1; }
mkdir -p "$tmp/panel/scripts" "$tmp/bin" "$tmp/external-agent" "$tmp/phpanel-server-agent"
cp "$ROOT_DIR/scripts/build-deploy-bundle.sh" "$ROOT_DIR/scripts/write-build-info.sh" "$tmp/panel/scripts/"
git init -q "$tmp/panel"
git -C "$tmp/panel" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m init
git init -q "$tmp/phpanel-server-agent"
git -C "$tmp/phpanel-server-agent" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m unrelated
for dir in core/admin core/account apps/file-manager/frontend apps/db-manager/frontend apps/dns-manager/frontend apps/webmail/frontend; do
  mkdir -p "$tmp/panel/$dir/dist"
  printf 'frontend\n' >"$tmp/panel/$dir/dist/index.html"
done
mkdir -p "$tmp/panel/core/migrations" "$tmp/panel/deploy/bare-vm" "$tmp/panel/deploy/panel-https"
: >"$tmp/panel/core/migrations/000001_init.up.sql"
for path in bare-vm/install.sh bare-vm/install-apps.sh bare-vm/upgrade.sh bare-vm/README.md panel-https/install.sh panel-https/README.md; do
  printf 'fixture\n' >"$tmp/panel/deploy/$path"
done
cat >"$tmp/bin/go" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [[ "$1" == version && "$2" == -m ]]; then cat "$3"; exit; fi
[[ "$1" == build ]] || exit 2
build_args=("$@")
while (($#)); do
  if [[ "$1" == -o ]]; then
    mkdir -p "$(dirname "$2")"
    printf '%s\n' "${build_args[@]}" >"$2"
    exit
  fi
  shift
done
exit 2
SH
printf '#!/usr/bin/env sh\nexit 0\n' >"$tmp/bin/pnpm"
chmod +x "$tmp/bin/"*
export PATH="$tmp/bin:$PATH"
agent_sha=1111111111111111111111111111111111111111
for name in phpanel-agent phpanel-agent-tool phpanel-cgexec; do
  printf '\tbuild\tvcs.revision=%s\n\tbuild\tvcs.modified=false\n' "$agent_sha" >"$tmp/external-agent/$name-linux-amd64"
done
build() {
  env -u AGENT_TOOL_BINARY -u AGENT_CGEXEC_BINARY VERSION=v1.2.3 AGENT_BINARY="$1" \
    bash "$tmp/panel/scripts/build-deploy-bundle.sh" >"$tmp/output" 2>&1
}
build "$tmp/external-agent/phpanel-agent-linux-amd64" || fail "external agent build failed"
mkdir "$tmp/unpacked"
tar -xzf "$tmp/panel/dist/phpanel-deploy.tar.gz" -C "$tmp/unpacked"
grep -Fq -- "-X 'github.com/pidginhost/ph-panel/apps/webmail/internal/http.Version=v1.2.3'" \
  "$tmp/unpacked/phpanel-deploy/apps/webmail/webmail" || fail "webmail release version was not stamped"
cmp "$tmp/panel/dist/BUILD-INFO" "$tmp/unpacked/phpanel-deploy/BUILD-INFO" || fail "external and embedded metadata differ"
grep -qx "AGENT_COMMIT=$agent_sha" "$tmp/panel/dist/BUILD-INFO" || fail "metadata used the sibling checkout instead of the external binary"
for name in phpanel-agent phpanel-agent-tool phpanel-cgexec; do
  cmp "$tmp/external-agent/$name-linux-amd64" "$tmp/unpacked/phpanel-deploy/agent/$name-linux-amd64" || fail "agent artifact differs"
done

build "$tmp/missing" || fail "agent-free build failed"
grep -qx 'AGENT_COMMIT=none' "$tmp/panel/dist/BUILD-INFO" || fail "omitted agent was attributed to the sibling checkout"
if tar -tzf "$tmp/panel/dist/phpanel-deploy.tar.gz" | grep -q '^phpanel-deploy/agent/'; then
  fail "agent-free bundle contains agent artifacts"
fi
echo "deploy bundle provenance ok"
