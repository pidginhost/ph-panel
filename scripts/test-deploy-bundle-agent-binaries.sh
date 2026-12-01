#!/usr/bin/env bash
# The panel serves every binary the agent package ships and refuses to
# render the node install script while one is missing. Tenant cron fails
# on a node without phpanel-cgexec. So the deploy bundle must stage all
# three binaries, bare-vm/install.sh must point the panel at each one, and
# the panel must read each path from the environment.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BUNDLE_SCRIPT="$ROOT_DIR/scripts/build-deploy-bundle.sh"
INSTALL_SCRIPT="$ROOT_DIR/deploy/bare-vm/install.sh"
PANEL_MAIN="$ROOT_DIR/core/cmd/phpanel/main.go"

fail() {
  echo "deploy-bundle-agent-binaries: $*" >&2
  exit 1
}

# Run the env-line step of install.sh against a staged bundle layout.
snippet="$(awk '/^AGENT_BIN_LINE=""$/ { on = 1 } on { print } on && /^(fi|done)$/ { exit }' "$INSTALL_SCRIPT")"
[ -n "$snippet" ] || fail "install.sh has no AGENT_BIN_LINE step"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/agent"
for name in phpanel-agent phpanel-agent-tool phpanel-cgexec; do
  : >"$tmp/agent/$name-linux-amd64"
done
env_lines="$(INSTALL_DIR="$tmp" bash -c "set -euo pipefail
$snippet
printf '%s\\n' \"\$AGENT_BIN_LINE\"")"

checked=0
for spec in AGENT_BINARY_PATH:phpanel-agent \
            AGENT_TOOL_BINARY_PATH:phpanel-agent-tool \
            AGENT_CGEXEC_BINARY_PATH:phpanel-cgexec; do
  var="${spec%%:*}"
  name="${spec#*:}"
  grep -qF "\"\$BUNDLE_ROOT/agent/$name-linux-amd64\"" "$BUNDLE_SCRIPT" ||
    fail "build-deploy-bundle.sh never stages agent/$name-linux-amd64"
  printf '%s\n' "$env_lines" | grep -qxF "$var=$tmp/agent/$name-linux-amd64" ||
    fail "install.sh never writes $var for a staged $name"
  grep -qF "os.Getenv(\"$var\")" "$PANEL_MAIN" ||
    fail "the panel never reads $var"
  checked=$((checked + 1))
done

echo "deploy bundle agent binaries ok ($checked binaries)"
