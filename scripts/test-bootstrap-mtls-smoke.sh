#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

node_a="00000000-0000-0000-0000-000000000101"
node_b="00000000-0000-0000-0000-000000000102"
log_file="$tmp/commands.log"
: >"$log_file"

cat >"$tmp/fake-phpanelctl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'phpanelctl'
for arg in "$@"; do
  printf ' %s' "$arg"
done
printf '\n'
SH

chmod +x "$tmp/fake-phpanelctl"

PHPANELCTL_BIN="$tmp/fake-phpanelctl" \
PHPANEL_BOOTSTRAP_NODE_TOKENS="$node_a=token-a,$node_b=token-b" \
  "$ROOT_DIR/scripts/smoke-test-bootstrap-mtls.sh" >"$log_file"

grep -qx "phpanelctl bootstrap $node_a --token token-a" "$log_file"
grep -qx "phpanelctl verify-agent-mtls $node_a" "$log_file"
grep -qx "phpanelctl bootstrap $node_b --token token-b" "$log_file"
grep -qx "phpanelctl verify-agent-mtls $node_b" "$log_file"
grep -qx "bootstrap-mtls: verified 2 nodes" "$log_file"

if PHPANELCTL_BIN="$tmp/fake-phpanelctl" \
  PHPANEL_BOOTSTRAP_NODE_TOKENS="$node_a=token-a" \
  "$ROOT_DIR/scripts/smoke-test-bootstrap-mtls.sh" >"$tmp/one.out" 2>"$tmp/one.err"; then
  echo "expected one-node bootstrap smoke to fail" >&2
  exit 1
fi
grep -q "requires at least two node/token pairs" "$tmp/one.err"

if PHPANELCTL_BIN="$tmp/fake-phpanelctl" \
  PHPANEL_BOOTSTRAP_NODE_TOKENS="$node_a=token-a not-a-pair" \
  "$ROOT_DIR/scripts/smoke-test-bootstrap-mtls.sh" >"$tmp/malformed.out" 2>"$tmp/malformed.err"; then
  echo "expected malformed node-token input to fail" >&2
  exit 1
fi
grep -q "invalid node token pair: not-a-pair" "$tmp/malformed.err"

printf 'bootstrap mTLS smoke tests passed\n'
