#!/usr/bin/env bash
set -euo pipefail

PHPANELCTL_BIN="${PHPANELCTL_BIN:-phpanelctl}"
NODE_TOKENS_RAW="${PHPANEL_BOOTSTRAP_NODE_TOKENS:-}"
LEGACY_BOOTSTRAP_TOKEN="${PHPANEL_BOOTSTRAP_TOKEN:-}"
LEGACY_NODE_IDS_RAW="${PHPANEL_BOOTSTRAP_NODE_IDS:-${PHPANEL_BOOTSTRAP_NODE_ID:-}}"

usage() {
  cat <<USAGE
usage: PHPANEL_BOOTSTRAP_NODE_TOKENS="node-a=token-a node-b=token-b" $0

Bootstraps and verifies mTLS for at least two validation agent nodes.

Required environment:
  PHPANEL_BOOTSTRAP_NODE_TOKENS whitespace- or comma-separated node-id=token pairs

Optional:
  PHPANEL_BOOTSTRAP_NODE_IDS   legacy whitespace- or comma-separated node ids
  PHPANEL_BOOTSTRAP_TOKEN      legacy plaintext token applied to every node
  PHPANEL_BOOTSTRAP_NODE_ID    legacy single-node input; rejected for release smoke
  PHPANELCTL_BIN               default: phpanelctl
USAGE
}

die() {
  echo "bootstrap-mtls smoke: $*" >&2
  exit 1
}

is_uuid() {
  [[ "$1" =~ ^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$ ]]
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi

bootstrap_and_verify() {
  local node_id="$1"
  local token="$2"
  is_uuid "$node_id" || die "invalid node id: $node_id"
  "$PHPANELCTL_BIN" bootstrap "$node_id" --token "$token"
  "$PHPANELCTL_BIN" verify-agent-mtls "$node_id"
}

if [[ -n "$NODE_TOKENS_RAW" ]]; then
  NODE_TOKENS_RAW="${NODE_TOKENS_RAW//,/ }"
  read -r -a node_token_pairs <<<"$NODE_TOKENS_RAW"
  if [[ "${#node_token_pairs[@]}" -lt 2 ]]; then
    die "bootstrap + mTLS release smoke requires at least two node/token pairs"
  fi

  for pair in "${node_token_pairs[@]}"; do
    if [[ "$pair" != *=* ]]; then
      die "invalid node token pair: $pair"
    fi
    node_id="${pair%%=*}"
    token="${pair#*=}"
    if [[ -z "$node_id" || -z "$token" ]]; then
      die "invalid node token pair: $pair"
    fi
    bootstrap_and_verify "$node_id" "$token"
  done

  printf 'bootstrap-mtls: verified %d nodes\n' "${#node_token_pairs[@]}"
  exit 0
fi

if [[ -z "$LEGACY_BOOTSTRAP_TOKEN" && -z "$LEGACY_NODE_IDS_RAW" ]]; then
  die "PHPANEL_BOOTSTRAP_NODE_TOKENS is required"
fi
if [[ -z "$LEGACY_BOOTSTRAP_TOKEN" ]]; then
  die "PHPANEL_BOOTSTRAP_TOKEN is required"
fi
if [[ -z "$LEGACY_NODE_IDS_RAW" ]]; then
  die "PHPANEL_BOOTSTRAP_NODE_IDS is required"
fi

LEGACY_NODE_IDS_RAW="${LEGACY_NODE_IDS_RAW//,/ }"
read -r -a node_ids <<<"$LEGACY_NODE_IDS_RAW"
if [[ "${#node_ids[@]}" -lt 2 ]]; then
  die "bootstrap + mTLS release smoke requires at least two node ids"
fi
for node_id in "${node_ids[@]}"; do
  bootstrap_and_verify "$node_id" "$LEGACY_BOOTSTRAP_TOKEN"
done

printf 'bootstrap-mtls: verified %d nodes\n' "${#node_ids[@]}"
